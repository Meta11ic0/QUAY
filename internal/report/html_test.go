package report

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

const (
	xhtmlNS = "http://www.w3.org/1999/xhtml"
	svgNS   = "http://www.w3.org/2000/svg"
)

// element 是分词得到的一个开始标签：元素名与属性表。
type element struct {
	name  string
	attrs map[string]string
	line  int
}

// tokenize 用 encoding/xml 把整页解析成开始标签序列；良构性不过时直接报错。
func tokenize(t *testing.T, html []byte) []element {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(html))
	dec.Strict = true
	var out []element
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("report.html 不是良构的 XML: %v\n%s", err, snippet(html, err))
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		e := element{name: start.Name.Local, attrs: map[string]string{}}
		for _, a := range start.Attr {
			if a.Name.Space != "" && a.Name.Space != "xmlns" {
				t.Errorf(" <%s> 带命名空间属性 %s:%s", e.name, a.Name.Space, a.Name.Local)
			}
			if _, dup := e.attrs[a.Name.Local]; dup {
				t.Errorf("<%s> 有重复属性 %s", e.name, a.Name.Local)
			}
			e.attrs[a.Name.Local] = a.Value
		}
		out = append(out, e)
	}
	return out
}

func snippet(html []byte, err error) string {
	at := 0
	if se, ok := err.(*xml.SyntaxError); ok {
		at = se.Line
	}
	lines := strings.Split(string(html), "\n")
	if at > 0 && at <= len(lines) {
		return lines[at-1]
	}
	return string(html[:200])
}

// find 取第一个符合谓词的元素。
func find(els []element, pred func(element) bool) element {
	for _, e := range els {
		if pred(e) {
			return e
		}
	}
	return element{}
}

func hasID(id string) func(element) bool {
	return func(e element) bool { return e.attrs["id"] == id }
}

// 黄金运行与 SMA 运行的 report.html：XHTML 良构、离线、没有任何空属性或模板残留。
func TestRenderWellFormedAndOffline(t *testing.T) {
	for _, sma := range []bool{false, true} {
		in := goldenInput(t, sma)
		html, err := in.HTML()
		if err != nil {
			t.Fatal(err)
		}
		head := html
		if len(head) > 1024 {
			head = head[:1024]
		}
		if !bytes.Contains(head, []byte(`<meta charset="utf-8" />`)) {
			t.Errorf("meta charset 应在前 1024 字节: %s", head[:300])
		}
		els := tokenize(t, html)
		if els[0].name != "html" || els[0].attrs["xmlns"] != xhtmlNS {
			t.Errorf("根元素应是带 xmlns 的 html: %+v", els[0])
		}
		// 元素按约定的版面顺序出现。
		var order []string
		for _, e := range els {
			switch e.name {
			case "h1", "h2", "table", "svg", "ul", "details":
				order = append(order, e.name+":"+e.attrs["id"]+":"+e.attrs["class"])
			}
		}
		// 两条黄金路径都没有未进入订单的信号，那一节只有一句说明，没有表格。
		wantOrder := []string{"h1::", "h2::", "table:summary:", "h2::", "svg:chart-price:", "svg:chart-equity:",
			"svg:chart-drawdown:", "ul::notes", "h2::", "table:orders:", "h2::", "h2::", "table:quality:", "h2::", "ul::notes"}
		if strings.Join(order, "|") != strings.Join(wantOrder, "|") {
			t.Errorf("元素顺序不符:\n got %v\nwant %v", order, wantOrder)
		}
		svgs := 0
		for _, e := range els {
			if e.name == "svg" {
				svgs++
				if e.attrs["xmlns"] != svgNS || e.attrs["viewBox"] == "" || e.attrs["width"] == "" || e.attrs["height"] == "" {
					t.Errorf("<svg> 应带 xmlns、viewBox、width、height: %+v", e)
				}
			}
		}
		if svgs != 3 {
			t.Errorf("应有三张图: %d", svgs)
		}
		// 离线性：元素名与属性名走白名单。
		for _, e := range els {
			if !allowedElements[e.name] {
				t.Errorf("出现白名单外的元素 <%s>", e.name)
			}
			for a := range e.attrs {
				if !allowedAttrs[a] && !strings.HasPrefix(a, "data-") {
					t.Errorf("<%s> 出现白名单外的属性 %s", e.name, a)
				}
			}
		}
		assertLexical(t, html)
	}
}

var allowedElements = map[string]bool{
	"html": true, "head": true, "meta": true, "title": true, "style": true, "body": true,
	"h1": true, "h2": true, "h3": true, "p": true, "span": true, "ul": true, "li": true, "div": true,
	"details": true, "summary": true, "table": true, "caption": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true,
	"svg": true, "g": true, "line": true, "rect": true, "circle": true, "polyline": true, "text": true,
}

var allowedAttrs = map[string]bool{
	"xmlns": true, "lang": true, "charset": true, "name": true, "content": true, "id": true, "class": true, "scope": true,
	"viewBox": true, "width": true, "height": true, "x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "points": true, "text-anchor": true,
}

// assertLexical 是对所有运行生效的词法断言：没有脚本、外链、事件属性、空属性值与模板残留。
func assertLexical(t *testing.T, html []byte) {
	t.Helper()
	s := string(html)
	for _, bad := range []string{"\r", "<no value>", "<script", "<link", "<img", "<iframe", "javascript:", "url(", "@import",
		"&nbsp;", "NaN", "Inf"} {
		if strings.Contains(s, bad) {
			t.Errorf("report.html 不应含 %q", bad)
		}
	}
	// 事件属性与空属性只可能出现在标签里；文本内容已转义，其中的 onerror= 之类只是文字。
	for _, tag := range regexp.MustCompile(`<[a-zA-Z][^>]*>`).FindAllString(s, -1) {
		if m := regexp.MustCompile(`\son[a-z]+\s*=`).FindString(tag); m != "" {
			t.Errorf("不应有事件属性: %q", m)
		}
		if m := regexp.MustCompile(`[\w:-]+=""`).FindString(tag); m != "" {
			t.Errorf("不应有空属性值: %q", m)
		}
	}
	for _, m := range regexp.MustCompile(`https?://[^"\s<>]*`).FindAllString(s, -1) {
		if m != xhtmlNS && m != svgNS {
			t.Errorf("除 xmlns 外不应出现网址: %q", m)
		}
	}
	if !strings.HasSuffix(s, "</html>\n") {
		t.Errorf("应以 </html> 加换行结束")
	}
}

// 注入探针：市场名与标的里放进标记与引号，输出里不能出现 script 元素，且仍良构。
func TestRenderInjectionProbe(t *testing.T) {
	in := goldenInput(t, false)
	in.Meta.Market = `"><script>alert(1)</script>`
	in.Meta.Instrument = `a&b<img src=x onerror=1>`
	in.Meta.BaseUnit = `"BTC'`
	html, err := in.HTML()
	if err != nil {
		t.Fatal(err)
	}
	els := tokenize(t, html)
	if strings.Contains(string(html), "<script") || strings.Contains(string(html), "<img") {
		t.Errorf("数据里的标记不得变成元素")
	}
	for _, e := range els {
		if e.name == "script" || e.name == "img" {
			t.Errorf("出现注入的元素 <%s>", e.name)
		}
	}
	assertLexical(t, html)
	if !strings.Contains(string(html), "&lt;script&gt;") {
		t.Errorf("探针应被转义后原样显示")
	}
}

func TestRenderVoyageFeedUnits(t *testing.T) {
	meta := goldenMeta()
	meta.Source, meta.Market, meta.Instrument = dataset.SourceVoyageREST, "one-piece-dev", "D14001F4649BOP"
	meta.BaseUnit, meta.QuoteUnit, meta.GapPolicy = "SHARE", "SIM", dataset.GapPolicySparse
	settings := strings.NewReplacer(
		`"long_target_base": "0.01000000"`, `"long_target_base": "1.00000000"`,
		`"max_position_base": "0.01000000"`, `"max_position_base": "1.00000000"`,
		`"0.00000001"`, `"1.00000000"`,
	).Replace(smaSettings)
	in := runInput(t, settings, meta, goldenBars(t), nil)
	if len(in.Result.Fills) != 1 {
		t.Fatalf("应有一笔模拟成交，得到 %d 笔", len(in.Result.Fills))
	}
	files, _, err := in.Files()
	if err != nil {
		t.Fatal(err)
	}
	contents := make(map[string]string, len(files))
	for _, file := range files {
		contents[file.Name] = string(file.Data)
	}
	html := contents["report.html"]
	for _, want := range []string{
		"市场 one-piece-dev", "价格（模拟币）", "净值（模拟币）", "初始现金 1000.00000000 模拟币",
		"数量（股）", "成交价（模拟币）", "数量 1.00000000 股", "数量 股，金额 模拟币",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("报告缺少 %q", want)
		}
	}
	for _, code := range []string{"SHARE", "SIM", "BTC", "USDT"} {
		if strings.Contains(html, code) {
			t.Errorf("报告应使用中文单位，出现了 %q", code)
		}
	}
	for _, want := range []string{`"base_unit": "SHARE"`, `"quote_unit": "SIM"`} {
		if !strings.Contains(contents["run.json"], want) {
			t.Errorf("run.json 未保留 %s", want)
		}
	}
	if strings.Contains(contents["fills.csv"], "股") || strings.Contains(contents["fills.csv"], "模拟币") {
		t.Error("账本不得混入报告单位文本")
	}
}

// 退化运行：单根数据集、零成交、SHARE/SIM 单位、平盘价格。不出现 NaN、Inf 或空属性。
func TestRenderDegenerateRuns(t *testing.T) {
	bars := barsAt([]int{0}, fx("7"))
	meta := metaFor(goldenStart, goldenStart+60000)
	meta.BaseUnit, meta.QuoteUnit = "SHARE", "SIM"
	in := runInput(t, smaSettings, meta, bars, nil)
	html, err := in.HTML()
	if err != nil {
		t.Fatalf("单根数据集应能渲染: %v", err)
	}
	tokenize(t, html)
	assertLexical(t, html)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	// 单根数据集：折线退化为点标记，仍画出初始现金虚线。
	if len(v.Charts[1].Dots) != 1 || len(v.Charts[1].Lines) != 0 {
		t.Errorf("单根的净值应画成点: %d %d", len(v.Charts[1].Dots), len(v.Charts[1].Lines))
	}
	if !strings.Contains(string(html), "SHARE") || !strings.Contains(string(html), "SIM") {
		t.Errorf("单位应来自数据集")
	}
	// 零成交、价格恒定的较长运行：范围为 0 时只有一条刻度。
	in = runInput(t, smaSettings, metaFor(goldenStart, goldenStart+40*60000), flatBars(40, goldenStart, fx("7")), nil)
	v, err = BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Charts[0].Grids) != 1 || v.Charts[2].Grids[0].Label != "0.00" {
		t.Errorf("平盘与零回撤的纵轴应各只有一条刻度: %+v %+v", v.Charts[0].Grids, v.Charts[2].Grids)
	}
	if v.Numbers[4].Value != "0" || v.Anomalies != nil {
		t.Errorf("零成交是合法结果，不应算异常: %+v %v", v.Numbers[4], v.Anomalies)
	}
}

// 被缺口隔开的单根：保留点画成点标记，折线段数另行处理。
func TestRenderIsolatedBar(t *testing.T) {
	meta := metaFor(goldenStart, goldenStart+5*60000)
	meta.GapPolicy = "sparse"
	meta.RowCount, meta.MissingCount = 2, 3
	bars := barsAt([]int{0, 4}, fx("100"))
	in := runInput(t, smaSettings, meta, bars, nil)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	// 价格图不抽样时画两根蜡烛；净值与回撤的每个单点段各画成一个点，没有折线。
	if len(v.Charts[0].Candles) != 2 {
		t.Errorf("价格图应画两根蜡烛: %d", len(v.Charts[0].Candles))
	}
	for i, c := range v.Charts[1:] {
		if len(c.Lines) != 0 || len(c.Dots) != 2 {
			t.Errorf("第 %d 张图：两段单点应各画成点: %d %d", i+1, len(c.Lines), len(c.Dots))
		}
	}
	if len(v.Charts[0].Bands) != 1 || v.Charts[0].Bands[0].Title == "" {
		t.Errorf("中段缺口应画出色带并带悬浮说明: %+v", v.Charts[0].Bands)
	}
}

// 抽样模式下的渲染：超过 2000 根时价格图改收盘价折线，三张图仍有图元且良构。
func TestRenderSampled(t *testing.T) {
	n := 2501
	meta := metaFor(goldenStart, goldenStart+int64(n)*60000)
	in := runInput(t, smaSettings, meta, sawBars(n, goldenStart, fx("100"), fx("1")), nil)
	html, err := in.HTML()
	if err != nil {
		t.Fatal(err)
	}
	tokenize(t, html)
	assertLexical(t, html)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Charts[0].Candles) != 0 || len(v.Charts[0].Lines) == 0 {
		t.Errorf("抽样模式下应画收盘价折线而不是蜡烛")
	}
	if !v.Charts[0].Sampled || !strings.Contains(string(html), "已抽样：显示") {
		t.Errorf("图注应写明已抽样")
	}
}

// 把 time.Local 换成非 UTC 时区后输出不变：报告里没有依赖本地时区的格式化。
func TestRenderIndependentOfLocalTimeZone(t *testing.T) {
	in := goldenInput(t, false)
	a, err := in.HTML()
	if err != nil {
		t.Fatal(err)
	}
	saved := time.Local
	time.Local = time.FixedZone("Nowhere", 14*3600+1800)
	defer func() { time.Local = saved }()
	b, err := in.HTML()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("替换 time.Local 后输出变了")
	}
}

// 视图模型只含字符串、整数、布尔与切片：递归检查字段类型，没有浮点、map、指针与接口。
func TestViewHasNoFloatOrMap(t *testing.T) {
	checkPlain(t, reflect.TypeOf(View{}), map[reflect.Type]bool{})
}

func checkPlain(t *testing.T, typ reflect.Type, seen map[reflect.Type]bool) {
	t.Helper()
	if seen[typ] {
		return
	}
	seen[typ] = true
	switch typ.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.String:
		return
	case reflect.Slice, reflect.Array:
		checkPlain(t, typ.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			checkPlain(t, typ.Field(i).Type, seen)
		}
	default:
		t.Errorf("视图模型含不允许的类型 %s (%s)", typ, typ.Kind())
	}
}

// 枚举释义覆盖 internal/domain 与 dataset 的全部枚举常量：每个值在报告里都有中文释义。
// 用 AST 遍历常量声明，新增枚举值而忘记释义时这里会失败。
func TestEveryEnumIsExplained(t *testing.T) {
	consts := stringConsts(t, "../../internal/domain/ledger.go")
	for name, value := range consts {
		var ok bool
		switch {
		case strings.HasPrefix(name, "Result"):
			ok = signalResultText[value] != ""
		case strings.HasPrefix(name, "Order"):
			ok = orderStatusText[value] != ""
		case strings.HasPrefix(name, "Side"):
			ok = sideText[value] != ""
		case strings.HasPrefix(name, "Reason"):
			ok = signalReasonText[value] != "" || orderReasonText[value] != ""
		default:
			continue
		}
		if !ok {
			t.Errorf("枚举 %s=%q 没有释义", name, value)
		}
	}
	ds := stringConsts(t, "../../internal/dataset/metadata.go")
	for name, value := range ds {
		var ok bool
		switch {
		case strings.HasPrefix(name, "Source"):
			ok = sourceText[value] != ""
		case strings.HasPrefix(name, "TimeMode"):
			ok = timeModeText[value] != ""
		case strings.HasPrefix(name, "GapPolicy"):
			ok = gapPolicyText[value] != ""
		default:
			continue
		}
		if !ok {
			t.Errorf("枚举 %s=%q 没有释义", name, value)
		}
	}
	// 报告自己的 status 三个取值。
	for _, s := range []string{StatusCompleted, StatusFailed, StatusInterrupted} {
		if statusText[s] == "" {
			t.Errorf("状态 %q 没有释义", s)
		}
	}
	// 四类枚举都确实被遍历到：每一类至少有一个常量。
	for _, prefix := range []string{"Result", "Order", "Side", "Reason"} {
		n := 0
		for name := range consts {
			if strings.HasPrefix(name, prefix) {
				n++
			}
		}
		if n == 0 {
			t.Errorf("没有遍历到前缀为 %s 的枚举常量", prefix)
		}
	}
}

// stringConsts 解析一个源文件，返回全部字符串常量的「名字 → 值」。
func stringConsts(t *testing.T, path string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						out[name.Name] = strings.Trim(lit.Value, `"`)
					}
				}
			}
		}
	}
	return out
}

// 订单表与信号表：每张订单至多并上一笔成交；没有成交的订单明细列是占位符；单位进表头。
func TestOrderAndSignalTables(t *testing.T) {
	in := goldenInput(t, false)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Orders.Rows) != 2 || v.Orders.Count != 2 || v.Orders.Long {
		t.Fatalf("订单表应有两行: %+v", v.Orders)
	}
	if got := v.Orders.Headers[3]; got != "目标仓位（BTC）" {
		t.Errorf("表头应带单位: %s", got)
	}
	buy := v.Orders.Rows[0]
	want := []string{"fixture", "buy-1", "买入（buy）", "1.00000000", "1.00000000", "已成交（filled）", "—", "0",
		"111.10000000", "111.10000000", "1.11100000", "2025-01-01T00:02:00Z", "2025-01-01T00:03:00Z", "887.78900000", "1.00000000"}
	if strings.Join(buy, "|") != strings.Join(want, "|") {
		t.Errorf("买入订单行不符:\n got %v\nwant %v", buy, want)
	}
	if v.Signals.Count != 0 || v.Signals.Empty == "" {
		t.Errorf("黄金外部信号运行没有未进入订单的信号: %+v", v.Signals)
	}
	// 被拒、被忽略与未变化的信号进信号表。
	meta := metaFor(goldenStart, goldenStart+5*60000)
	signals := []domain.Signal{
		{Source: "fixture", ID: "neg", EventTimeMS: minMS(0), AvailableAtMS: minMS(0), Target: fx("-1")},
		{Source: "fixture", ID: "big", EventTimeMS: minMS(0), AvailableAtMS: minMS(0) + 1, Target: fx("2")},
		{Source: "fixture", ID: "accepted", EventTimeMS: minMS(1), AvailableAtMS: minMS(1), Target: fx("1")},
		{Source: "fixture", ID: "same", EventTimeMS: minMS(1), AvailableAtMS: minMS(1) + 1, Target: fx("1")},
		{Source: "fixture", ID: "other", EventTimeMS: minMS(1), AvailableAtMS: minMS(1) + 2, Target: fx("0.5")},
	}
	in = runInput(t, signalsSettings, meta, goldenBars(t), signals)
	v, err = BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if v.Orders.Count != 1 || v.Signals.Count != 4 {
		t.Fatalf("应有一张订单与四条未进入订单的信号: %d %d", v.Orders.Count, v.Signals.Count)
	}
	var got []string
	for _, r := range v.Signals.Rows {
		got = append(got, r[1]+"="+r[5]+"/"+r[6])
	}
	wantRows := []string{
		"neg=rejected/target_negative", "big=rejected/target_limit", "same=unchanged/target_equals_pending",
		"other=ignored/pending_locked"}
	for i, w := range wantRows {
		id, rest, _ := strings.Cut(w, "=")
		result, reason, _ := strings.Cut(rest, "/")
		if got[i] != id+"="+Explain(signalResultText, result)+"/"+Explain(signalReasonText, reason) {
			t.Errorf("第 %d 行应为 %s: %s", i, w, got[i])
		}
	}
	if v.Anomalies == nil || !strings.Contains(strings.Join(v.Anomalies, " "), "被拒（rejected） 2 条") {
		t.Errorf("异常提示行列出被拒信号: %v", v.Anomalies)
	}
	// 被拒订单的明细列是占位符，原因有释义。
	in2 := goldenInput(t, true)
	v2, err := BuildView(in2)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Orders.Rows[0][6] != "—" || v2.Orders.Rows[0][8] != "120.06000000" {
		t.Errorf("成交订单的原因应为占位符、成交价取账本: %v", v2.Orders.Rows[0])
	}
}

// 行数超过阈值时折叠，并给出总行数；明细仍在报告里。
func TestLongTablesFold(t *testing.T) {
	meta := metaFor(goldenStart, goldenStart+3*60000)
	var signals []domain.Signal
	for i := 0; i <= collapseRows; i++ {
		signals = append(signals, domain.Signal{Source: "fixture", ID: fmt.Sprintf("s%d", i), EventTimeMS: minMS(0),
			AvailableAtMS: minMS(0), Target: fx("-1")})
	}
	in := runInput(t, signalsSettings, meta, goldenBars(t)[:3], signals)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Signals.Long || v.Signals.Count != collapseRows+1 {
		t.Errorf("超过 %d 行应折叠: %+v", collapseRows, v.Signals)
	}
	html, err := Render(v)
	if err != nil {
		t.Fatal(err)
	}
	els := tokenize(t, html)
	if find(els, func(e element) bool { return e.name == "details" }).name == "" {
		t.Errorf("长表应折叠在 details 里")
	}
	if !strings.Contains(string(html), "共 51 行，已折叠") {
		t.Errorf("应注明总行数")
	}
	// 订单表同样折叠：用拼出的结果放 51 张已成交订单。
	bars := barsAt(seq(0, 60), fx("100"))
	m := metaFor(goldenStart, goldenStart+60*60000)
	var orders []domain.Order
	for i := 0; i <= collapseRows; i++ {
		orders = append(orders, domain.Order{Source: "fixture", SignalID: fmt.Sprintf("o%d", i), Target: fx("1"),
			Side: domain.SideBuy, Qty: fx("1"), Status: domain.OrderFilled})
	}
	v, err = BuildView(craftedInput(bars, m, nil, orders, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Orders.Long || v.Orders.Count != collapseRows+1 {
		t.Errorf("订单表超过阈值应折叠: %+v", v.Orders)
	}
	if find(tokenize(t, mustRender(t, v)), func(e element) bool { return e.name == "details" }).name == "" {
		t.Errorf("订单长表应折叠在 details 里")
	}
}

func mustRender(t *testing.T, v View) []byte {
	t.Helper()
	html, err := Render(v)
	if err != nil {
		t.Fatal(err)
	}
	return html
}
