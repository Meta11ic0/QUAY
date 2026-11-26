package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// schema 允许顶层 a、b、s，其中 s 下只允许 a；未列出的路径（如数组内对象）不检查键名。
var schema = Schema{"": {"a", "b", "s"}, "s": {"a"}}

func TestWalkStrictAccepts(t *testing.T) {
	for _, raw := range []string{
		`{}`,
		`{"a":1,"b":"x","s":{"a":1}}`, // 不同层同名键不算重复
		`{"a":[{"x":1},{"x":2}]}`,     // 数组内对象分属不同对象
		"{\r\n\"a\": 1\r\n}\r\n",      // JSON 空白允许 CRLF
		`  {"a":1}  ` + "\n",
		`{"a":12345678901234567890}`, // UseNumber 不丢精度
	} {
		if err := WalkStrict([]byte(raw), schema.Accept); err != nil {
			t.Errorf("WalkStrict(%q) 意外报错: %v", raw, err)
		}
	}
}

func TestWalkStrictRejects(t *testing.T) {
	cases := []struct{ desc, raw, path, msg string }{
		{"顶层重复键", `{"a":1,"a":2}`, "a", "重复的键"},
		{"嵌套重复键", `{"s":{"a":1,"a":2}}`, "s.a", "重复的键"},
		{"转义键等价", `{"a":1,"\u0061":2}`, "a", "重复的键"},
		{"数组内对象重复键", `{"a":[{"x":1,"x":2}]}`, "a[].x", "重复的键"},
		{"顶层 null", `null`, "", "不允许 null"},
		{"字段 null", `{"a":null}`, "a", "不允许 null"},
		{"嵌套 null", `{"s":{"a":null}}`, "s.a", "不允许 null"},
		{"数组内 null", `{"a":[null]}`, "a[]", "不允许 null"},
		{"未知字段", `{"c":1}`, "c", "未知字段 c"},
		{"键名大小写变体", `{"A":1}`, "A", "未知字段 A"},
		{"嵌套层的未知字段", `{"s":{"b":1}}`, "s.b", "未知字段 b"},
		{"尾随垃圾", `{"a":1} garbage`, "", "尾随多余的 JSON 内容"},
		{"尾随第二个对象", `{"a":1} {"a":2}`, "", "尾随多余的 JSON 内容"},
		{"空输入", ``, "", "不是合法的 JSON"},
		{"仅空白", `   `, "", "不是合法的 JSON"},
		{"截断", `{"a":1`, "", "意外结束"},
		{"在键之后截断", `{"a":`, "a", "意外结束"},
	}
	for _, c := range cases {
		err := WalkStrict([]byte(c.raw), schema.Accept)
		var je *JSONError
		if !errors.As(err, &je) {
			t.Errorf("%s: 应报 *JSONError，得到 %T %v", c.desc, err, err)
			continue
		}
		if je.Path != c.path || !strings.Contains(je.Message, c.msg) {
			t.Errorf("%s: got path=%q msg=%q, want path=%q msg~%q", c.desc, je.Path, je.Message, c.path, c.msg)
		}
	}
}

func TestFieldsAndDecode(t *testing.T) {
	raw := []byte(`{"a":10,"b":"x","c":10.5,"d":"10","e":1e1,"f":[1,2]}`)
	if err := WalkStrict(raw, nil); err != nil {
		t.Fatal(err)
	}
	f, err := Fields(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 6 || string(f["a"]) != "10" {
		t.Fatalf("Fields 结果异常: %v", f)
	}
	if _, err := Fields([]byte(`[1,2]`)); err == nil {
		t.Error("非对象应被 Fields 拒绝")
	}
	if v, err := DecodeInt(f["a"]); err != nil || v != 10 {
		t.Errorf("DecodeInt(10) = %d, %v", v, err)
	}
	// 带小数、带指数、带引号的数字字符串、布尔都不是整数。
	for _, k := range []string{"c", "d", "e", "b"} {
		if _, err := DecodeInt(f[k]); err == nil {
			t.Errorf("DecodeInt(%s) 应报错", k)
		}
	}
	if _, err := DecodeInt(json.RawMessage(`true`)); err == nil {
		t.Error("DecodeInt(true) 应报错")
	}
	if v, err := DecodeString(f["b"]); err != nil || v != "x" {
		t.Errorf("DecodeString = %q, %v", v, err)
	}
	if _, err := DecodeString(f["a"]); err == nil {
		t.Error("DecodeString(数字) 应报错")
	}
	if got := Missing(f, "a", "z", "b", "y"); len(got) != 2 || got[0] != "z" || got[1] != "y" {
		t.Errorf("Missing = %v", got)
	}
}

func TestFaultExitCodes(t *testing.T) {
	cases := []struct {
		kind FaultKind
		code int
	}{
		{FaultUsage, 2}, {FaultInput, 2}, {FaultUpstream, 3}, {FaultIO, 4}, {FaultInternal, 4},
	}
	for _, c := range cases {
		err := NewFault(c.kind, "r", "loc", "msg %d", 1)
		if ExitCodeOf(err) != c.code || err.Error() != "msg 1" {
			t.Errorf("Kind %d: code %d, msg %q", c.kind, ExitCodeOf(err), err.Error())
		}
		if IsUsage(err) != (c.kind == FaultUsage) {
			t.Errorf("IsUsage 对 Kind %d 判断错误", c.kind)
		}
	}
	// 未实现 ExitCoder 的错误一律按 4。
	if ExitCodeOf(errors.New("x")) != 4 {
		t.Error("未知错误类型的退出码应为 4")
	}
}
