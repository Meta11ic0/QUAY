package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 期望由测试独立列出，与 domain 的清单互相覆盖。
func TestFailureReasonsClosed(t *testing.T) {
	want := []string{
		"fixed_point_overflow", "engine_invariant",
		"upstream_network", "upstream_timeout", "upstream_body_truncated", "upstream_rate_limited",
		"upstream_http", "upstream_business", "upstream_bad_response", "upstream_rows_over_limit",
		"upstream_page_stalled", "upstream_empty_page", "upstream_body_too_large", "upstream_budget_exceeded",
		"data_bad_row", "data_conflict", "data_gap", "data_window",
		"out_write", "user_interrupted",
	}
	got := make([]string, 0, len(FailureReasonText))
	for code, text := range FailureReasonText {
		if strings.TrimSpace(text) == "" {
			t.Errorf("原因码 %s 没有释义", code)
		}
		got = append(got, code)
	}
	sort.Strings(want)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("封闭清单不符:\n got %v\nwant %v", got, want)
	}
	for _, code := range want {
		if !IsFailureReason(code) {
			t.Errorf("清单内的 %q 不应被拒", code)
		}
	}
	// out_exists 等三个码发生时还没有我们的输出目录，写不了 failure.json：留在清单外（S3 的 Q4 不变）。
	for _, code := range []string{"", "out_exists", "out_parent_missing", "out_mkdir", "arithmetic", "engine_failed",
		"bad_response_row", "upstream_limit", "data_error", "internal_error"} {
		if IsFailureReason(code) {
			t.Errorf("清单外的 %q 不应被接受", code)
		}
	}
}

// fault.go 里每个 Reason 开头的字符串常量都在释义表里，释义表里也没有常量之外的键。
// 直接读源码找常量，不靠人工维护的对照：新增一个码而忘了释义，这里会报出来。
func TestEveryFailureReasonConstIsExplained(t *testing.T) {
	src, err := os.ReadFile("fault.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	pf, err := parser.ParseFile(fset, "fault.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{}
	ast.Inspect(pf, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if !strings.HasPrefix(name.Name, "Reason") || i >= len(vs.Values) {
				continue
			}
			bl, ok := vs.Values[i].(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				continue
			}
			v, err := strconv.Unquote(bl.Value)
			if err != nil {
				t.Fatalf("解析 %s 的值: %v", name.Name, err)
			}
			consts[name.Name] = v
		}
		return true
	})
	if len(consts) != len(FailureReasonText) {
		t.Fatalf("Reason 常量应和释义数量一致，得到 %d 个常量和 %d 个释义", len(consts), len(FailureReasonText))
	}
	seen := map[string]bool{}
	for name, value := range consts {
		seen[value] = true
		if FailureReasonText[value] == "" {
			t.Errorf("常量 %s=%q 没有释义", name, value)
		}
	}
	for code := range FailureReasonText {
		if !seen[code] {
			t.Errorf("释义表里的 %q 没有对应的常量", code)
		}
	}
}

// 上游类退出 3；三类错误的退出码互不相同。
func TestFaultUpstreamExitCode(t *testing.T) {
	for reason, kind := range map[string]FaultKind{
		ReasonUpstreamNetwork: FaultUpstream, ReasonDataBadRow: FaultInput, ReasonOutWrite: FaultIO,
		ReasonEngineInvariant: FaultInternal,
	} {
		err := NewFault(kind, reason, "loc", "x")
		raw, jerr := FailureJSON(err, "fetch", "okx-rest", ExitCodeOf(err))
		if jerr != nil || !strings.Contains(string(raw), `"reason": "`+reason+`"`) {
			t.Errorf("%s 应能写进 failure.json: %v\n%s", reason, jerr, raw)
		}
	}
	if got := (NewFault(FaultUpstream, ReasonUpstreamHTTP, "", "x")).ExitCode(); got != 3 {
		t.Errorf("上游类应退出 3，得到 %d", got)
	}
}

// 出口级的兜底：过长的消息与位置被截断，合法的短消息原样写出。
func TestFailureJSONClipsAtExit(t *testing.T) {
	long := NewFault(FaultInternal, ReasonEngineInvariant, strings.Repeat("位", 1000), "%s", strings.Repeat("字", 1000))
	raw, err := FailureJSON(long, "backtest", "fixture", 4)
	if err != nil {
		t.Fatal(err)
	}
	var doc FailureDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Message) > MaxMessageBytes || len(doc.Location) > MaxFragmentBytes {
		t.Errorf("出口应截断: message %d 字节, location %d 字节", len(doc.Message), len(doc.Location))
	}
	if !strings.HasSuffix(doc.Message, ellipsis) || !strings.HasSuffix(doc.Location, ellipsis) {
		t.Errorf("截断处应以省略号结尾: …%s …%s", doc.Message[len(doc.Message)-6:], doc.Location[len(doc.Location)-6:])
	}
}

// 一次读进看门狗：在上界内等 f 完成，超时则让用例失败而不是挂死。
func finishesWithin(t *testing.T, limit time.Duration, what string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s 在 %v 内没有结束", what, limit)
		return nil
	}
}

// 测试输入按公开契约生成，变异实现中的常量不能改变夹具大小。
const contractJSONDepth = 32

// nest 生成 depth 层容器的嵌套，最里面是 inner。
func nest(depth int, open, close, inner string) string {
	return strings.Repeat(open, depth) + inner + strings.Repeat(close, depth)
}

// 深度上限按容器的层数计：顶层值是第 1 层，进入第 33 个容器就拒，不等它里面的值。
func TestWalkStrictDepthCap(t *testing.T) {
	shapes := []struct {
		name, open, close, inner string
	}{
		{"数组", "[", "]", "1"},
		{"对象", `{"a":`, "}", "1"},
		{"最里层为空的数组", "[", "]", ""},
	}
	for _, s := range shapes {
		ok := nest(contractJSONDepth, s.open, s.close, s.inner)
		if err := WalkStrict([]byte(ok), nil); err != nil {
			t.Errorf("%s：32 层应通过: %v", s.name, err)
		}
		for _, inner := range []string{s.inner, "", "1"} {
			err := WalkStrict([]byte(nest(contractJSONDepth+1, s.open, s.close, inner)), nil)
			var je *JSONError
			if !errors.As(err, &je) || je.Kind != JSONTooDeep || je.Message != "嵌套超过 32 层" {
				t.Errorf("%s：33 层（最里层 %q）应报嵌套过深，得到 %v", s.name, inner, err)
			}
		}
	}
	// 混合嵌套：数组与对象交替，32 层通过，33 层被拒。
	mixed := func(depth int) string {
		var b strings.Builder
		for i := 0; i < depth; i++ {
			if i%2 == 0 {
				b.WriteString("[")
			} else {
				b.WriteString(`{"a":`)
			}
		}
		b.WriteString("1")
		for i := depth - 1; i >= 0; i-- {
			if i%2 == 0 {
				b.WriteString("]")
			} else {
				b.WriteString("}")
			}
		}
		return b.String()
	}
	if err := WalkStrict([]byte(mixed(contractJSONDepth)), nil); err != nil {
		t.Errorf("混合 32 层应通过: %v", err)
	}
	if err := WalkStrict([]byte(mixed(contractJSONDepth+1)), nil); !isKind(err, JSONTooDeep) {
		t.Errorf("混合 33 层应报嵌套过深: %v", err)
	}
	// 浅的合法输入照常通过；顶层的标量深度为 0。
	for _, s := range []string{`1`, `[]`, `[[[]]]`, `{"a":[1,{"b":2}]}`} {
		if err := WalkStrict([]byte(s), nil); err != nil {
			t.Errorf("%s 应通过: %v", s, err)
		}
	}
	// null 在任何深度都被拒，与深度上限无关。
	if err := WalkStrict([]byte(`{"a":[1,{"b":null}]}`), nil); !isKind(err, JSONNull) {
		t.Errorf("浅处的 null 仍应被拒: %v", err)
	}
}

// 耗时上界只针对括号输入：先确认 33 层被拒，再喂 8 MiB 的「[」，必须在 1 秒内被拒。
// 这是硬性顺序——上限被去掉时，直接喂 8 MiB 会一直分配到内存耗尽，看门狗拦不住已经在跑的纯函数。
// 用截止时间判定，不先量耗时再比较；输入的构造放在计时之外。
func TestWalkStrictBracketInputBounded(t *testing.T) {
	if err := WalkStrict(bytes.Repeat([]byte("["), contractJSONDepth+1), nil); !isKind(err, JSONTooDeep) {
		t.Fatalf("前置条件不成立：33 层应被拒，得到 %v", err)
	}
	raw := bytes.Repeat([]byte("["), 8<<20)
	err := finishesWithin(t, time.Second, "8 MiB 的括号输入", func() error { return WalkStrict(raw, nil) })
	if !isKind(err, JSONTooDeep) {
		t.Errorf("8 MiB 的括号输入应报嵌套过深: %v", err)
	}
}

// 上限管不到的几种放大形态：单个超长的键、每层都很长的键、顶层极多的键、极多的小对象、极多的九字符串行。
// 它们的深度都不超过 32，开销是线性的。这里只断言能结束、分类正确，上界 10 秒（-race 下也留有余量）。
func TestWalkStrictWideInputsTerminate(t *testing.T) {
	const mib = 1 << 20
	longKey := strings.Repeat("k", 2*mib)
	cases := []struct {
		name string
		raw  func() []byte
	}{
		{"顶层一个 2 MiB 的键", func() []byte { return []byte(`{"` + longKey + `":0}`) }},
		{"31 层短键之下一个 2 MiB 的键", func() []byte {
			return []byte(strings.Repeat(`{"a":`, 31) + `{"` + longKey + `":0}` + strings.Repeat("}", 31))
		}},
		{"每层键长 65536", func() []byte {
			key := strings.Repeat("k", 65536)
			return []byte(strings.Repeat(`{"`+key+`":`, contractJSONDepth) + "0" + strings.Repeat("}", contractJSONDepth))
		}},
		{"顶层 25 万个键", func() []byte {
			var b strings.Builder
			b.WriteString("{")
			for i := 0; i < 250000; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				b.WriteString(`"k`)
				b.WriteString(strconv.Itoa(i))
				b.WriteString(`":0`)
			}
			b.WriteString("}")
			return []byte(b.String())
		}},
		{"26 万个单键小对象", func() []byte {
			var b bytes.Buffer
			b.WriteString("[")
			for i := 0; i < 260000; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				b.WriteString(`{"k":`)
				b.WriteString(strconv.Itoa(i % 10))
				b.WriteString("}")
			}
			b.WriteString("]")
			return b.Bytes()
		}},
		{"四万个九字符串的行", func() []byte {
			var b bytes.Buffer
			b.WriteString(`{"code":"0","data":[`)
			for i := 0; i < 40000; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				b.WriteString(`["1795644300000","60147.3","60175.4","60147.3","60173.1","1.39081813","83668.097843043","83668.097843043","1"]`)
			}
			b.WriteString(`]}`)
			return b.Bytes()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := c.raw()
			err := finishesWithin(t, 10*time.Second, c.name, func() error { return WalkStrict(raw, nil) })
			if err != nil {
				t.Errorf("合法输入应通过（%d 字节）: %v", len(raw), err)
			}
		})
	}
}

// 路径里的键名截到 256 字节；判定未知字段用的仍是完整的键，消息里回显完整的键。
func TestWalkStrictPathKeyClipped(t *testing.T) {
	key := strings.Repeat("k", 1000)
	err := WalkStrict([]byte(`{"`+key+`":0}`), func(_, k string) bool { return false })
	var je *JSONError
	if !errors.As(err, &je) || je.Kind != JSONUnknownField {
		t.Fatalf("应报未知字段: %v", err)
	}
	if len(je.Path) > MaxFragmentBytes || !strings.HasSuffix(je.Path, ellipsis) {
		t.Errorf("路径里的键名应截到 %d 字节并以省略号结尾，得到 %d 字节", MaxFragmentBytes, len(je.Path))
	}
	if je.Message != "未知字段 "+key {
		t.Errorf("消息应回显完整的键（长度 %d），得到长度 %d", len(key), len(je.Message))
	}
}

// 类别是机器可判定的：调用方按 Kind 分支，不去匹配消息文本。
func TestJSONErrorKinds(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		kind JSONErrorKind
	}{
		{"空内容", ``, JSONEmpty},
		{"纯空白", " \t\n ", JSONEmpty},
		{"值的中途结束", `{"code":"0","data":[["1"`, JSONTruncated},
		{"只有半边的括号", `{"code":[1,`, JSONTruncated},
		{"不是 JSON", `<html>`, JSONInvalid},
		{"带 BOM", "\ufeff{\"code\":\"0\"}", JSONInvalid},
		{"乱码", `{"code":"0"}x`, JSONTrailing},
		{"值之后还有内容", `{"code":"0"} {"code":"1"}`, JSONTrailing},
		{"顶层不是对象的值之后", `1 2`, JSONTrailing},
		{"null", `{"code":null}`, JSONNull},
		{"数组里的 null", `[null]`, JSONNull},
		{"重复键", `{"code":"0","code":"50011"}`, JSONDuplicateKey},
		{"未知字段", `{"code":"0","data":[],"msg":""}`, JSONUnknownField},
		{"嵌套过深", nest(33, "[", "]", ""), JSONTooDeep},
	}
	reject := func(_, key string) bool { return key == "code" || key == "data" }
	for _, c := range cases {
		err := WalkStrict([]byte(c.raw), reject)
		if !isKind(err, c.kind) {
			t.Errorf("%s：应为类别 %d，得到 %v", c.name, c.kind, err)
		}
	}
	for _, ok := range []string{`{"code":"0","data":[["1"]]}`, `{"code":"0"}`, `{"data":[]}`} {
		if err := WalkStrict([]byte(ok), reject); err != nil {
			t.Errorf("%s 应通过: %v", ok, err)
		}
	}
	for raw, kind := range map[string]JSONErrorKind{`[1]`: JSONNotObject, `null`: JSONNotObject} {
		if _, err := Fields([]byte(raw)); !isKind(err, kind) {
			t.Errorf("Fields(%s) 应为类别 %d: %v", raw, kind, err)
		}
	}
	if _, err := Fields([]byte(`{"a":1}`)); err != nil {
		t.Errorf("对象应通过 Fields: %v", err)
	}
}

// 没有不带类别的 JSONError 离开 domain：直接检查源码里每一个 JSONError 的复合字面量都给了 Kind。
func TestEveryJSONErrorLiteralHasKind(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		pf, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(pf, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			id, ok := cl.Type.(*ast.Ident)
			if !ok || id.Name != "JSONError" {
				return true
			}
			checked++
			for _, elt := range cl.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Kind" {
						return true
					}
				}
			}
			t.Errorf("%s: JSONError 字面量没有给 Kind", fset.Position(cl.Pos()))
			return true
		})
	}
	if checked < 12 {
		t.Fatalf("domain 里 JSONError 的构造点应不少于 12 处，只检查到 %d 处", checked)
	}
}

func isKind(err error, kind JSONErrorKind) bool {
	var je *JSONError
	return errors.As(err, &je) && je.Kind == kind
}
