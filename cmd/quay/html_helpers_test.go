package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 本文件是 report.html 结构断言的辅助函数，全部独立于 internal/report 的内部实现：
// 横轴与纵轴的坐标按共识第 16、18 条的公式在测试里重算。

// 横轴的版面常量，取自共识第 16 条。
const (
	plotBasePX = 960
	bandPX     = 24
	minSlotPX  = 4
	maxSlotPX  = 120
	leftPX     = 84
	rightPX    = 40
)

// hElem 是分词得到的一个开始标签：元素名、属性表、直接文本内容与父元素在序列里的下标。
type hElem struct {
	name   string
	attrs  map[string]string
	text   string
	parent int
}

func (e *hElem) hasClass(c string) bool {
	for _, f := range strings.Fields(e.attrs["class"]) {
		if f == c {
			return true
		}
	}
	return false
}

// parseHTML 用 encoding/xml 把整页解析成开始标签序列（良构性不过时直接报错），
// 并记录每个元素的直接文本（供 <title> 的悬浮说明使用）与父子关系。
func parseHTML(t *testing.T, html string) []*hElem {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(html))
	dec.Strict = true
	var stack []int // 尚未结束的元素在 out 里的下标
	var out []*hElem
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("report.html 不是良构的 XML: %v", err)
		}
		switch x := tok.(type) {
		case xml.StartElement:
			e := &hElem{name: x.Name.Local, attrs: map[string]string{}, parent: -1}
			for _, a := range x.Attr {
				if _, dup := e.attrs[a.Name.Local]; dup {
					t.Errorf("<%s> 有重复的属性 %s", e.name, a.Name.Local)
				}
				e.attrs[a.Name.Local] = a.Value
			}
			// 栈顶是最近开始、尚未结束的元素：它就是父元素。
			if len(stack) > 0 {
				e.parent = stack[len(stack)-1]
			}
			stack = append(stack, len(out))
			out = append(out, e)
		case xml.CharData:
			if len(stack) > 0 {
				out[stack[len(stack)-1]].text += string(x)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				t.Fatalf("多余的结束标签 </%s>", x.Name.Local)
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) != 0 {
		t.Fatalf("有 %d 个元素没有闭合", len(stack))
	}
	return out
}

func byID(els []*hElem, id string) *hElem {
	for _, e := range els {
		if e.attrs["id"] == id {
			return e
		}
	}
	return nil
}

// children 返回下标为 i 的元素的直接子元素。
func children(els []*hElem, i int) []*hElem {
	var out []*hElem
	for j := i + 1; j < len(els) && els[j].parent >= i; j++ {
		if els[j].parent == i {
			out = append(out, els[j])
		}
	}
	return out
}

// svgOf 返回 id 为 chart-<kind> 的图内部的全部元素。
func svgOf(els []*hElem, kind string) []*hElem {
	for i, e := range els {
		if e.name == "svg" && e.attrs["id"] == "chart-"+kind {
			return children(els, i)
		}
	}
	return nil
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		t.Fatalf("应为整数: %q", s)
	}
	return n
}

func parseInt64(t *testing.T, s string) int64 {
	t.Helper()
	var v int64
	if _, err := fmt.Sscanf(s, "%d", &v); err != nil {
		t.Fatalf("应为整数: %q", s)
	}
	return v
}

// xLayout 是按共识公式重算的横轴：每根 K 线一个槽位，每个缺口一条色带。
type xLayout struct {
	slot  int
	start []int // 每根 K 线槽位的左边缘
	bandX []int // 每条色带的左边缘，顺序同缺口
	gaps  [][2]int64
	plotW int
	plotX int
}

// layoutX 由 K 线开盘时刻与区间端点算横轴。缺口由相邻 K 线是否首尾相接推出，首尾空缺也算。
// left 是绘图区的左边缘：报告按最宽的纵轴标签留边，调用方从报告的边框矩形读出来传进来。
func layoutX(opens []int64, from, to int64, left int) xLayout {
	n := len(opens)
	var gaps [][2]int64
	cursor := from
	for _, o := range opens {
		if o > cursor {
			gaps = append(gaps, [2]int64{cursor, o})
		}
		cursor = o + 60000
	}
	if cursor < to {
		gaps = append(gaps, [2]int64{cursor, to})
	}
	g := len(gaps)
	slot := (plotBasePX - bandPX*g) / n
	if slot < minSlotPX {
		slot = minSlotPX
	}
	if slot > maxSlotPX {
		slot = maxSlotPX
	}
	lx := xLayout{slot: slot, start: make([]int, n), bandX: make([]int, g), gaps: gaps,
		plotW: n*slot + g*bandPX, plotX: left}
	bi := 0
	for i, o := range opens {
		for bi < g && gaps[bi][1] <= o {
			lx.bandX[bi] = left + bi*bandPX + i*slot
			bi++
		}
		lx.start[i] = left + bi*bandPX + i*slot
	}
	for ; bi < g; bi++ {
		lx.bandX[bi] = left + bi*bandPX + n*slot
	}
	return lx
}

// frameX 返回一张图绘图区的左边缘（边框矩形的 x）。三张图共用同一个值。
func frameX(t *testing.T, svg []*hElem) int {
	t.Helper()
	for _, e := range svg {
		if e.hasClass("frame") {
			return atoi(t, e.attrs["x"])
		}
	}
	t.Fatal("图里没有绘图区边框")
	return 0
}

func (l xLayout) center(i int) int { return l.start[i] + l.slot/2 }

func (l xLayout) width() int { return l.plotX + l.plotW + rightPX }

// yLayout 是从报告里读出的纵轴：首末刻度的数值与像素位置。y(v) 用精确有理数换算并四舍五入。
type yLayout struct {
	lo, hi *big.Rat
	yLo    int // 纵轴下界（数值小）的像素位置
	yHi    int
	flat   bool // 只有一条刻度（范围为 0）
}

// y 按共识的口径换算像素：下界落在绘图区底边、上界落在顶边，中间线性，四舍五入到整数。
func (a yLayout) y(v *big.Rat) int {
	if a.flat || a.hi.Cmp(a.lo) == 0 {
		return a.yLo
	}
	span := new(big.Rat).Sub(a.hi, a.lo)
	frac := new(big.Rat).Quo(new(big.Rat).Sub(v, a.lo), span)
	pixels := new(big.Rat).Mul(frac, big.NewRat(int64(a.yLo-a.yHi), 1))
	pixels.Add(pixels, big.NewRat(1, 2))
	return a.yLo - int(new(big.Int).Quo(pixels.Num(), pixels.Denom()).Int64())
}

// rat 把 8 位小数文本转成精确有理数。
func rat(t *testing.T, s string) *big.Rat {
	t.Helper()
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("解析数值 %q", s)
	}
	return v
}

// axisOf 从一张图里读出纵轴：class 为 ylab 的刻度标签在文档里从下到上排列。
// 标签的基线比刻度线低 4 像素。顺带断言 1 至 8 条且标签互不相同。
func axisOf(t *testing.T, svg []*hElem) yLayout {
	t.Helper()
	var labs []*hElem
	for _, e := range svg {
		if e.hasClass("ylab") {
			labs = append(labs, e)
		}
	}
	if len(labs) == 0 || len(labs) > 8 {
		t.Fatalf("纵轴刻度应在 1 至 8 条: %d", len(labs))
	}
	seen := map[string]bool{}
	for _, l := range labs {
		if seen[l.text] {
			t.Errorf("纵轴刻度标签重复: %s", l.text)
		}
		seen[l.text] = true
	}
	bottom, top := labs[0], labs[len(labs)-1]
	return yLayout{lo: rat(t, bottom.text), hi: rat(t, top.text),
		yLo: atoi(t, bottom.attrs["y"]) - 4, yHi: atoi(t, top.attrs["y"]) - 4, flat: len(labs) == 1}
}

// plotOf 返回一张图的绘图区：左边、上沿、宽、高，取自边框矩形。
func plotOf(t *testing.T, svg []*hElem) (x, y, w, h int) {
	t.Helper()
	for _, e := range svg {
		if e.hasClass("frame") {
			return atoi(t, e.attrs["x"]), atoi(t, e.attrs["y"]), atoi(t, e.attrs["width"]), atoi(t, e.attrs["height"])
		}
	}
	t.Fatal("图里没有绘图区边框")
	return
}

// points 解析 polyline 的 points 属性。
func points(t *testing.T, e *hElem) [][2]int {
	t.Helper()
	var out [][2]int
	for _, p := range strings.Fields(e.attrs["points"]) {
		x, y, ok := strings.Cut(p, ",")
		if !ok {
			t.Fatalf("points 里的点应为 x,y: %q", p)
		}
		out = append(out, [2]int{atoi(t, x), atoi(t, y)})
	}
	if len(out) == 0 {
		t.Fatalf("polyline 不应没有点")
	}
	return out
}

var coordRe = regexp.MustCompile(`^-?[0-9]+$`)

// checkCoordinates 是坐标的通用约束：全部是整数像素；折线上 x 随时间严格递增；没有空属性值。
func checkCoordinates(t *testing.T, els []*hElem) {
	t.Helper()
	for i, e := range els {
		for a, v := range e.attrs {
			if v == "" {
				t.Errorf("<%s> 出现空属性值 %s", e.name, a)
			}
		}
		if e.hasClass("hover") || e.name == "text" {
			continue
		}
		for _, a := range []string{"x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "r", "width", "height"} {
			if v, ok := e.attrs[a]; ok && !coordRe.MatchString(v) {
				t.Errorf("<%s> 的 %s=%q 应为整数像素", e.name, a, v)
			}
		}
		if e.name == "polyline" {
			pts := points(t, e)
			// 峰值阶梯线先水平后垂直，同一列会出现两个点：只要求不递减；其余折线严格递增。
			strict := !e.hasClass("step")
			for k := 1; k < len(pts); k++ {
				if pts[k][0] < pts[k-1][0] || (strict && pts[k][0] == pts[k-1][0]) {
					t.Errorf("第 %d 条折线上 x 应随时间递增（阶梯线不递减，其余严格递增）: %v", i, pts)
					break
				}
			}
		}
	}
}

var htmlElements = map[string]bool{
	"html": true, "head": true, "meta": true, "title": true, "style": true, "body": true,
	"h1": true, "h2": true, "h3": true, "p": true, "span": true, "ul": true, "li": true, "div": true,
	"details": true, "summary": true, "table": true, "caption": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true,
	"svg": true, "g": true, "line": true, "rect": true, "circle": true, "polyline": true, "text": true,
}

var htmlAttrs = map[string]bool{
	"xmlns": true, "lang": true, "charset": true, "name": true, "content": true, "id": true, "class": true, "scope": true,
	"viewBox": true, "width": true, "height": true, "x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "points": true, "text-anchor": true,
}

var urlRe = regexp.MustCompile(`https?://[^"\s<>]*`)

// checkOffline 是离线性：元素名与属性名走白名单，http(s):// 只允许 xmlns，禁止 url(、@import、on*=，
// 没有脚本与外链，<meta charset> 在前 1024 字节，文件以 </html> 加换行结束。
func checkOffline(t *testing.T, html string, els []*hElem) {
	t.Helper()
	if len(html) < 1024 || !strings.Contains(html[:1024], `<meta charset="utf-8" />`) {
		t.Errorf("meta charset 应在前 1024 字节")
	}
	for _, bad := range []string{"\r", "<no value>", "<script", "<link", "<img", "<iframe", "javascript:", "url(", "@import",
		"&nbsp;", "NaN", "Inf"} {
		if strings.Contains(html, bad) {
			t.Errorf("report.html 不应含 %q", bad)
		}
	}
	for _, e := range els {
		if !htmlElements[e.name] {
			t.Errorf("出现白名单外的元素 <%s>", e.name)
		}
		for a := range e.attrs {
			if (!htmlAttrs[a] && !strings.HasPrefix(a, "data-")) || strings.HasPrefix(a, "on") {
				t.Errorf("<%s> 出现白名单外的属性 %s", e.name, a)
			}
		}
		if e.name == "svg" && e.attrs["xmlns"] != "http://www.w3.org/2000/svg" {
			t.Errorf("<svg> 应带 xmlns: %q", e.attrs["xmlns"])
		}
	}
	if els[0].name != "html" || els[0].attrs["xmlns"] != "http://www.w3.org/1999/xhtml" {
		t.Errorf("根元素应是带 xmlns 的 html: %+v", els[0])
	}
	for _, m := range urlRe.FindAllString(html, -1) {
		if m != "http://www.w3.org/1999/xhtml" && m != "http://www.w3.org/2000/svg" {
			t.Errorf("除 xmlns 外不应出现网址: %q", m)
		}
	}
	if !strings.HasSuffix(html, "</html>\n") {
		t.Errorf("应以 </html> 加换行结束")
	}
}

// normalize 把标签之间的空白全部去掉，用于片段比较。
func normalize(s string) string {
	return regexp.MustCompile(`>\s+<`).ReplaceAllString(strings.TrimSpace(s), "><")
}

// tableFragment 取出 id 对应表格的全文并归一化空白。
func tableFragment(t *testing.T, html, id string) string {
	t.Helper()
	start := strings.Index(html, `<table id="`+id+`"`)
	if start < 0 {
		t.Fatalf("找不到表格 %s", id)
	}
	end := strings.Index(html[start:], "</table>")
	if end < 0 {
		t.Fatalf("表格 %s 没有结束", id)
	}
	return normalize(html[start : start+end+len("</table>")])
}

// titleText 返回下标为 i 的元素的悬浮说明：它的直接子元素 <title> 的文本。
func titleText(els []*hElem, i int) string {
	for _, c := range children(els, i) {
		if c.name == "title" {
			return c.text
		}
	}
	return ""
}

// xCenter 返回一个标记的中心横坐标：圆取 cx，细刻度矩形取水平中点。
func xCenter(t *testing.T, e *hElem) int {
	t.Helper()
	if v, ok := e.attrs["cx"]; ok {
		return atoi(t, v)
	}
	return atoi(t, e.attrs["x"]) + atoi(t, e.attrs["width"])/2
}

// yCenter 返回一个标记的中心纵坐标：圆取 cy，细刻度矩形取垂直中点。
func yCenter(t *testing.T, e *hElem) int {
	t.Helper()
	if v, ok := e.attrs["cy"]; ok {
		return atoi(t, v)
	}
	return atoi(t, e.attrs["y"]) + atoi(t, e.attrs["height"])/2
}

// minuteOf 把毫秒时刻写成相对黄金样本起点的分钟数。
func minuteOf(t *testing.T, msText string) string {
	t.Helper()
	return fmt.Sprint((parseInt64(t, msText) - 1735689600000) / 60000)
}

// drawableResults 是上图的信号结果；outside_window 与 duplicate 不上图。
var drawableResults = map[string]bool{"accepted": true, "unchanged": true, "ignored": true, "rejected": true, "gap_skipped": true}

func ratMin(t *testing.T, first *big.Rat, more ...*big.Rat) *big.Rat {
	t.Helper()
	m := first
	for _, v := range more {
		if v.Cmp(m) < 0 {
			m = v
		}
	}
	return m
}

func ratMax(t *testing.T, first *big.Rat, more ...*big.Rat) *big.Rat {
	t.Helper()
	m := first
	for _, v := range more {
		if v.Cmp(m) > 0 {
			m = v
		}
	}
	return m
}

// slotOfX 返回槽位中心横坐标等于 x 的 K 线下标，没有时为 -1。
func slotOfX(lx xLayout, x int) int {
	// 槽位中心随下标严格递增，二分查找。
	lo, hi := 0, len(lx.start)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		switch c := lx.center(mid); {
		case c == x:
			return mid
		case c < x:
			lo = mid + 1
		default:
			hi = mid - 1
		}
	}
	return -1
}

// timeLabel 是横轴时间标签的文本：窗口不超过一天时只写时分，否则带月日。
func timeLabel(ms int64, withDate bool) string {
	tt := time.UnixMilli(ms).UTC()
	if withDate {
		return tt.Format("01-02 15:04")
	}
	return tt.Format("15:04")
}

// assertAxisCovers 用数据而不是报告自身的刻度做纵轴断言：报告里的首末刻度标签须包住数据的极值，
// 极值到边界的余量小于一个步长。范围为 0 时只有一条刻度，它须等于那个恒定的值。
func assertAxisCovers(t *testing.T, what string, svg []*hElem, min, max *big.Rat) {
	t.Helper()
	var labels []*hElem
	for _, e := range svg {
		if e.hasClass("ylab") {
			labels = append(labels, e)
		}
	}
	if len(labels) == 0 {
		t.Fatalf("%s图没有纵轴刻度", what)
	}
	lo, hi := rat(t, labels[0].text), rat(t, labels[len(labels)-1].text)
	if lo.Cmp(min) > 0 || hi.Cmp(max) < 0 {
		t.Errorf("%s纵轴应覆盖数据极值 %s 至 %s，报告里是 %s 至 %s", what, min.RatString(), max.RatString(), lo.RatString(), hi.RatString())
	}
	if len(labels) == 1 {
		if min.Cmp(max) != 0 || lo.Cmp(min) != 0 {
			t.Errorf("%s图只有一条刻度 %s，它应等于恒定的数据值 %s", what, lo.RatString(), min.RatString())
		}
		return
	}
	step := new(big.Rat).Sub(rat(t, labels[1].text), lo)
	if step.Sign() <= 0 {
		t.Fatalf("%s图的刻度不递增: %+v", what, labels)
	}
	if margin := new(big.Rat).Sub(min, lo); margin.Cmp(step) >= 0 {
		t.Errorf("%s纵轴下界离数据最小值超过一个步长: 余量 %s，步长 %s", what, margin.RatString(), step.RatString())
	}
	if margin := new(big.Rat).Sub(hi, max); margin.Cmp(step) >= 0 {
		t.Errorf("%s纵轴上界离数据最大值超过一个步长: 余量 %s，步长 %s", what, margin.RatString(), step.RatString())
	}
}
