package report

import (
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// 标记的落点类型，写入 data-pos。
const (
	posSlot = "slot" // 所在分钟有 K 线：该根的槽位中心
	posGap  = "gap"  // 落在缺口区间内：色带中心
	posEdge = "edge" // 不早于区间终点且没有尾段色带：最后一个槽位的右边缘
)

// Chart 是一张 SVG 图。坐标都是整数像素；三张图共用同一个横轴映射，上下对齐。
type Chart struct {
	Kind         string // price、equity、drawdown，同时是钩子 id 的后缀
	Title        string
	Width        int
	Height       int
	PlotX        int
	PlotY        int
	PlotW        int
	PlotH        int
	PlotRight    int         // 绘图区右边缘
	LabelX       int         // 纵轴标签的右端
	XTicks       []XTick     // 横轴时间标签，取该根 K 线的真实开盘时刻
	Bands        []Band      // 缺口色带
	BandLabels   []BandLabel // 按间距抽稀后的色带标签
	Grids        []Grid      // 纵轴刻度线与标签
	Baseline     Line        // 初始现金虚线；ShowBaseline 为 false 时不画
	ShowBaseline bool
	Candles      []Candle     // 根数不超过 2000 时画蜡烛
	Lines        []Seg        // 折线段，在中段缺口处断开
	Steps        []Seg        // 峰值阶梯线
	Dots         []Dot        // 单点段的点标记
	Markers      []Marker     // 信号点、成交点、最大回撤点
	Columns      []Column     // 透明的悬浮列：逐根的估值信息，或锚点过多时每列的标记汇总
	Legend       []LegendItem // 图例：图中每种颜色的含义
	Untitled     []Marker     // 没有悬浮说明的标记（逐列汇总时的信号点与成交点），画在悬浮列之下
	Sampled      bool
	Kept         int // 抽样后保留的根数；未抽样时等于根数
}

// XTick 是横轴的一个时间标签。
type XTick struct {
	X     int
	Y     int
	Label string
}

// Band 是一条缺口色带。
type Band struct {
	X     int
	Y     int
	W     int
	H     int
	Title string
}

// BandLabel 是一条色带上方的短标签。
type BandLabel struct {
	X     int
	Y     int
	Label string
}

// Line 是一条线段。
type Line struct {
	X1, Y1, X2, Y2 int
	Class          string
}

// Seg 是一段折线，Points 是「x,y x,y …」。
type Seg struct {
	Points string
	Class  string
}

// Dot 是一个点标记。
type Dot struct {
	X     int
	Y     int
	R     int
	Class string
}

// Candle 是一根蜡烛：实体与上下影线，整根是一个悬浮单元。
type Candle struct {
	X      int
	Y      int
	W      int
	H      int
	WickX  int
	WickY1 int
	WickY2 int
	Up     bool
	Bar    int64 // K 线开盘毫秒
	Title  string
}

// Marker 是一个带悬浮信息的标记：信号点、成交点或最大回撤点。
type Marker struct {
	X      int
	Y      int
	R      int
	W      int // 细刻度的宽
	H      int // 细刻度高
	Thin   bool
	Class  string
	Kind   string // signal、fill、maxdd
	Source string
	ID     string
	Side   string
	Pos    string
	T      string // 信号的可用时刻或成交的模拟时刻，毫秒
	Title  string
	Count  int          // 同一落点合并了几条信号；只有一条时为 0
	price  domain.Fixed // 成交点的成交价，纵坐标在纵轴建好后由它算出

	slot int // 落在槽位时的下标，锚点汇总用
	band int // 落在色带时的下标
}

// LegendItem 是图例的一项：色块的 CSS 类与含义。
type LegendItem struct {
	Class string
	Label string
}

// Column 是一根透明的悬浮列，覆盖它所代表的那一槽。
type Column struct {
	X     int
	Y     int
	W     int
	H     int
	Bar   int64 // 对应 K 线的开盘毫秒；色带列没有 K 线时为 0
	Title string
}

// buildCharts 画三张图并给出图注。
func buildCharts(in Input) (charts []Chart, notes []string) {
	bars, res := in.Bars, in.Result
	n := len(bars)
	unit, base := in.Meta.QuoteUnit, in.Meta.BaseUnit
	segOf := make([]int, n)
	for si, sg := range segmentsOf(bars) {
		for i := sg.start; i < sg.end; i++ {
			segOf[i] = si
		}
	}
	slotOf := make(map[int64]int, n)
	for i, b := range bars {
		slotOf[b.OpenTimeMS] = i
	}
	ser := series{close: make([]domain.Fixed, n), equity: make([]domain.Fixed, n), drawdown: make([]domain.Fixed, n)}
	for i := range bars {
		ser.close[i], ser.equity[i], ser.drawdown[i] = bars[i].Close, res.Equity[i].Equity, res.Equity[i].Drawdown
	}

	// 纵轴先于横轴建立：范围按全部 K 线与全部成交价计算，不按保留的点；
	// 左边距按最宽的纵轴标签留出，大额运行的标签才不会被裁掉。三张图共用同一个横轴映射。
	pLo, pHi := bars[0].Low, bars[0].High
	for _, b := range bars {
		if b.Low < pLo {
			pLo = b.Low
		}
		if b.High > pHi {
			pHi = b.High
		}
	}
	for _, f := range res.Fills {
		if f.Price < pLo {
			pLo = f.Price
		}
		if f.Price > pHi {
			pHi = f.Price
		}
	}
	priceTop, valueTop := titleBand+bandLabelBand+signalBand, titleBand+bandLabelBand+6
	pa := newAxis(pLo, pHi, priceTop, pricePlotH)
	// 净值纵轴包含初始现金；回撤从 0 起。
	eLo, eHi := res.Summary.InitialCash, res.Summary.InitialCash
	for _, v := range ser.equity {
		if v < eLo {
			eLo = v
		}
		if v > eHi {
			eHi = v
		}
	}
	var dHi domain.Fixed
	for _, v := range ser.drawdown {
		if v > dHi {
			dHi = v
		}
	}
	ea := newAxis(eLo, eHi, valueTop, equityPlotH)
	da := newAxis(0, dHi, valueTop, ddPlotH)
	xm := newXMap(in.Gaps, bars, leftMarginFor(pa, ea, da))

	// 锚点：带信号点或成交点的根，以及最高价、最低价、最大回撤、净值新高所在的根。
	anchor := make([]bool, n)
	var signals, fills []Marker
	var outside, dups int
	seen := map[string]bool{} // 出现过的上图信号结果，图例只列这些
	maxDD, ddAt := res.Equity[0].Drawdown, 0
	hiAt, loAt := 0, 0
	for _, sg := range res.Signals {
		// 区间外与重复的信号不上图，只在图注里计数。
		switch sg.Result {
		case domain.ResultOutsideWindow:
			outside++
			continue
		case domain.ResultDuplicate:
			dups++
			continue
		}
		if !drawableResult(sg.Result) {
			continue
		}
		x, pos, slot, band := locate(xm, slotOf, in.Gaps, sg.AvailableAtMS, in.Meta.ToMS)
		if slot >= 0 {
			anchor[slot] = true
		}
		signals = append(signals, Marker{Kind: "signal", X: x, R: markerR, Class: "sig-" + sg.Result,
			Source: sg.Source, ID: sg.ID, Pos: pos, T: strconv.FormatInt(sg.AvailableAtMS, 10),
			Title: signalTitle(sg, base), slot: slot, band: band})
		seen[sg.Result] = true
	}
	for _, f := range res.Fills {
		i, ok := slotOf[f.ModeledFillTimeMS]
		if !ok {
			continue
		}
		anchor[i] = true
		fills = append(fills, Marker{Kind: "fill", X: xm.center(i), R: markerR + 1, Class: "fill-" + f.Side,
			Source: f.Source, ID: f.SignalID, Side: f.Side, Pos: posSlot,
			T: strconv.FormatInt(f.ModeledFillTimeMS, 10), Title: fillTitle(f, base, unit), slot: i, price: f.Price})
	}
	peaks := peaksOf(res)
	// 净值创出新高（峰值上升）的根。
	for i, p := range peaks {
		if i > 0 && p == peaks[i-1] {
			continue
		}
		if i == 0 && p == res.Summary.InitialCash {
			continue
		}
		anchor[i] = true
	}
	for i := range bars {
		if res.Equity[i].Drawdown > maxDD {
			maxDD, ddAt = res.Equity[i].Drawdown, i
		}
		if bars[i].High > bars[hiAt].High {
			hiAt = i
		}
		if bars[i].Low < bars[loAt].Low {
			loAt = i
		}
	}
	anchor[hiAt], anchor[loAt], anchor[ddAt] = true, true, true
	anchors := make([]int, 0, len(signals)+len(fills))
	for i := range anchor {
		if anchor[i] {
			anchors = append(anchors, i)
		}
	}
	kept := Sample(bars, ser, anchors)
	sampled := n > sampleThreshold

	withDate := in.Meta.ToMS-in.Meta.FromMS > 24*60*60*1000
	priceTitle := "价格（" + unit + "）"
	if sampled {
		priceTitle = "收盘价（" + unit + "）"
	}
	price := newChart("price", priceTitle, xm, bars, in.Gaps, priceTop, pricePlotH, withDate)
	equity := newChart("equity", "净值（"+unit+"）", xm, bars, in.Gaps, valueTop, equityPlotH, withDate)
	drawdown := newChart("drawdown", "回撤（比例）", xm, bars, in.Gaps, valueTop, ddPlotH, withDate)
	for _, c := range []*Chart{&price, &equity, &drawdown} {
		c.Sampled, c.Kept = sampled, len(kept)
	}

	price.Grids, equity.Grids, drawdown.Grids = pa.grids, ea.grids, da.grids
	for _, c := range []*Chart{&price, &equity, &drawdown} {
		for g := range c.Grids {
			c.Grids[g].LabelY = c.Grids[g].Y + 4
		}
	}
	py, ey, dy := fixedY(pa), fixedY(ea), fixedY(da)

	// 价格图。
	if sampled {
		price.Lines, price.Dots = polyline(xm, segOf, kept, func(i int) int { return py(ser.close[i]) }, "close")
	} else {
		for i, b := range bars {
			price.Candles = append(price.Candles, candle(xm, i, b, py, base))
		}
	}
	for k := range fills {
		fills[k].Y = py(fills[k].price)
	}
	// 信号点放在价格上方的信号带里；成交点画在成交价上，后画，盖在蜡烛之上。
	// 信号过多时改用细刻度带，每个刻度仍是可悬浮的元素。
	thin := len(signals) > manySignals
	for k := range signals {
		signals[k].Y = price.PlotY - signalBand/2
		signals[k].Thin = thin
		if thin {
			// 细刻度以信号带的中心线为轴：X、Y 是矩形的左上角，中心仍在槽位中心。
			signals[k].W, signals[k].H = 2, thinTickH
			signals[k].X--
			signals[k].Y -= thinTickH / 2
		}
	}
	// 同一落点的多条信号合并成一个点：逐列汇总按合并前的信号计，计数才准；图上只画合并后的。
	mergedSignals := mergeSignals(signals)
	price.Markers = append(append([]Marker{}, mergedSignals...), fills...)
	price.Legend = priceLegend(sampled, seen, sidesOf(res.Fills))

	// 槽位够宽时每个保留点都画上点标记；否则只有单点段画成点。
	dotted := !sampled && xm.slotW >= dotSlot
	dotsFor := func(lines []Seg, single []Dot, class string, y func(int) int) ([]Seg, []Dot) {
		if !dotted {
			return lines, single
		}
		dots := make([]Dot, 0, len(kept))
		for _, i := range kept {
			dots = append(dots, Dot{X: xm.center(i), Y: y(i), R: dotR, Class: class})
		}
		return lines, dots
	}

	// 净值图：净值折线、初始现金虚线与峰值阶梯线。
	equity.Lines, equity.Dots = polyline(xm, segOf, kept, func(i int) int { return ey(ser.equity[i]) }, "equity")
	var stepDots []Dot
	equity.Steps, stepDots = stepLine(xm, segOf, kept, func(i int) int { return ey(peaks[i]) }, "step")
	init := ey(res.Summary.InitialCash)
	equity.Baseline = Line{X1: equity.PlotX, Y1: init, X2: equity.PlotX + equity.PlotW, Y2: init, Class: "baseline"}
	equity.ShowBaseline = true
	equity.Lines, equity.Dots = dotsFor(equity.Lines, equity.Dots, "d-equity", func(i int) int { return ey(ser.equity[i]) })
	// 单点段的峰值点只在与净值点重合时省略；缺口后回落时峰值高于净值，那个点要画出来。
	for _, d := range stepDots {
		same := false
		for _, e := range equity.Dots {
			same = same || (e.X == d.X && e.Y == d.Y)
		}
		if !same {
			equity.Dots = append(equity.Dots, d)
		}
	}

	// 回撤图：回撤折线与最大回撤点。
	drawdown.Lines, drawdown.Dots = polyline(xm, segOf, kept, func(i int) int { return dy(ser.drawdown[i]) }, "drawdown")
	drawdown.Lines, drawdown.Dots = dotsFor(drawdown.Lines, drawdown.Dots, "d-drawdown", func(i int) int { return dy(ser.drawdown[i]) })
	if maxDD > 0 {
		drawdown.Markers = []Marker{{
			Kind: "maxdd", X: xm.center(ddAt), Y: dy(maxDD), R: markerR + 1, Class: "maxdd", Pos: posSlot,
			T:     strconv.FormatInt(bars[ddAt].OpenTimeMS, 10),
			Title: fmt.Sprintf("最大回撤 %s（%s）\n%s", maxDD, Percent(maxDD), utcSecond(bars[ddAt].OpenTimeMS)),
		}}
	}

	// 锚点过多时逐个悬浮没有意义：标记不再各带说明，改为每一列一个汇总。
	if len(anchors) > manyAnchors {
		price.Columns = summarize(xm, bars, in.Gaps, signals, fills, price.PlotY-signalBand, price.PlotH+signalBand)
		// 标记不再各带说明（说明文字也不再输出，免得报告无谓变大），整组画在悬浮列之下：
		// 留在最上层会挡住该列的汇总悬浮。
		for k := range price.Markers {
			price.Markers[k].Title = ""
		}
		price.Untitled, price.Markers = price.Markers, nil
	}
	if len(kept) <= manyAnchors {
		// 保留点不多时逐根悬浮：净值与回撤的每一列给出该根的估值。与价格图的汇总悬浮互不影响。
		for _, i := range kept {
			p := res.Equity[i]
			when := utcSecond(bars[i].OpenTimeMS)
			equity.Columns = append(equity.Columns, Column{X: xm.start[i], Y: equity.PlotY, W: xm.slotW, H: equity.PlotH,
				Bar: bars[i].OpenTimeMS,
				Title: fmt.Sprintf("K 线开盘 %s\n净值 %s %s\n峰值 %s %s\n回撤 %s（%s）\n现金 %s %s\n持仓 %s %s",
					when, p.Equity, unit, peaks[i], unit, p.Drawdown, Percent(p.Drawdown), p.Cash, unit, p.Position, base)})
			drawdown.Columns = append(drawdown.Columns, Column{X: xm.start[i], Y: drawdown.PlotY, W: xm.slotW, H: drawdown.PlotH,
				Bar:   bars[i].OpenTimeMS,
				Title: fmt.Sprintf("K 线开盘 %s\n回撤 %s（%s）\n净值 %s %s", when, p.Drawdown, Percent(p.Drawdown), p.Equity, unit)})
		}
	}

	equity.Legend = []LegendItem{
		{Class: "equity", Label: "净值"},
		{Class: "baseline", Label: "初始现金 " + res.Summary.InitialCash.String() + " " + unit},
		{Class: "step", Label: "峰值（净值与初始现金的滚动最大值）"},
	}
	drawdown.Legend = []LegendItem{{Class: "drawdown", Label: "回撤"}}
	if maxDD > 0 {
		drawdown.Legend = append(drawdown.Legend, LegendItem{Class: "maxdd", Label: "最大回撤"})
	}

	charts = []Chart{price, equity, drawdown}
	merged := 0
	for _, m := range mergedSignals {
		merged += m.Count
	}
	notes = chartNotes(in, n, kept, sampled, outside, dups, thin, len(anchors) > manyAnchors, merged)
	return charts, notes
}

// signalPriority 是同一落点有多条信号时的着色优先级，排在前面的优先：先让人看到被拒与被忽略的信号，
// 再看到进入订单的信号。图例也按这个顺序列出。
var signalPriority = []string{
	domain.ResultRejected, domain.ResultIgnored, domain.ResultGapSkipped, domain.ResultAccepted, domain.ResultUnchanged,
}

// mergeSignals 把落在同一点上的信号合并成一个标记：颜色取优先级最高的结果，悬浮说明按顺序列出每一条。
// 输入按可用时刻升序，同一落点的信号相邻。
func mergeSignals(signals []Marker) []Marker {
	out := make([]Marker, 0, len(signals))
	for i := 0; i < len(signals); {
		j := i + 1
		for j < len(signals) && signals[j].X == signals[i].X && signals[j].Pos == signals[i].Pos {
			j++
		}
		if j == i+1 {
			out = append(out, signals[i])
			i = j
			continue
		}
		best := i
		for k := i + 1; k < j; k++ {
			if signalRank(signals[k].Class) < signalRank(signals[best].Class) {
				best = k
			}
		}
		m := signals[i]
		m.Class, m.Source, m.ID, m.Count = signals[best].Class, "", "", j-i
		var b strings.Builder
		for k := i; k < j; k++ {
			if k > i {
				b.WriteString("\n")
			}
			b.WriteString(signals[k].Title)
		}
		m.Title = b.String()
		out = append(out, m)
		i = j
	}
	return out
}

// signalRank 给出类名对应的结果在优先级表里的位置；不在表里的排在最后。
func signalRank(class string) int {
	code := strings.TrimPrefix(class, "sig-")
	for i, r := range signalPriority {
		if r == code {
			return i
		}
	}
	return len(signalPriority)
}

// sidesOf 给出出现过的成交方向。
func sidesOf(fills []domain.Fill) map[string]bool {
	sides := map[string]bool{}
	for _, f := range fills {
		sides[f.Side] = true
	}
	return sides
}

// priceLegend 列出价格图里出现的每种颜色：蜡烛或收盘价折线、缺口色带、出现过的每种信号结果、出现过的成交方向。
func priceLegend(sampled bool, present, sides map[string]bool) []LegendItem {
	var items []LegendItem
	if sampled {
		items = append(items, LegendItem{Class: "close", Label: "收盘价折线（抽样后保留的点）"})
	} else {
		items = append(items, LegendItem{Class: "up", Label: "阳线（收盘不低于开盘）"},
			LegendItem{Class: "down", Label: "阴线（收盘低于开盘）"})
	}
	items = append(items, LegendItem{Class: "band", Label: "缺口色带（缺失的 K 线）"})
	for _, r := range signalPriority {
		if present[r] {
			items = append(items, LegendItem{Class: "sig-" + r, Label: Explain(signalResultText, r) + "的信号点（价格上方）"})
		}
	}
	for _, side := range []string{domain.SideBuy, domain.SideSell} {
		if sides[side] {
			items = append(items, LegendItem{Class: "fill-" + side, Label: Explain(sideText, side) + "成交点（画在成交价上）"})
		}
	}
	return items
}

// peaksOf 求净值与初始现金的滚动最大值，与引擎算回撤时的峰值同一口径：
// 引擎在净值不低于峰值时才抬高峰值，这里逐根取「之前的峰值与当前净值」的较大者。
// 报告用它画峰值阶梯线；回撤列必须能由它逐行重算出来。
func peaksOf(res engine.Result) []domain.Fixed {
	peaks := make([]domain.Fixed, len(res.Equity))
	peak := res.Summary.InitialCash
	for i, p := range res.Equity {
		if p.Equity > peak {
			peak = p.Equity
		}
		peaks[i] = peak
	}
	return peaks
}

// chartNotes 给出图注：横轴口径、落点口径、估值口径，以及只在特定情形出现的说明。
func chartNotes(in Input, n int, kept []int, sampled bool, outside, dups int, thin, aggregated bool, merged int) []string {
	notes := []string{
		"横轴按 K 线顺序等距排布，刻度是 K 线开盘的 UTC 时刻，缺口以色带表示，不按时间比例；色带标出缺失的根数，悬浮显示起止的 UTC 时刻。",
		"信号点按可用时刻、成交点按模拟成交时刻、净值与回撤点按该根 K 线的开盘时刻，各自落在所在槽位的中心；可用时刻落在缺口内的信号画在色带中心。",
		"净值不含平仓费用；回撤只按收盘估值、从初始现金起算、跨缺口不重置；成交价含滑点。",
		fmt.Sprintf("净值图中虚线是初始现金 %s %s，阶梯线是峰值（净值与初始现金的滚动最大值）。",
			in.Result.Summary.InitialCash, in.Meta.QuoteUnit),
	}
	if sampled {
		notes = append(notes, fmt.Sprintf("已抽样：显示 %d / 共 %d 根，桶宽 %d 根，明细见 CSV。根数超过 %d 时价格图改画收盘价折线。",
			len(kept), n, BucketWidth(n), sampleThreshold))
	}
	if outside+dups > 0 {
		notes = append(notes, fmt.Sprintf("另有 %d 条区间外、%d 条重复信号未画出。", outside, dups))
	}
	if thin {
		notes = append(notes, fmt.Sprintf("信号点超过 %d 个，改用细刻度带，每个刻度仍可悬浮。", manySignals))
	}
	if aggregated {
		notes = append(notes, fmt.Sprintf("带标记的根超过 %d 个，悬浮改为每一列的汇总；明细见信号表、订单表与 CSV。", manyAnchors))
	}
	if merged > 0 {
		how := "悬浮列出这一落点的全部信号"
		if aggregated {
			how = "逐列汇总按合并前的条数计"
		}
		notes = append(notes, fmt.Sprintf("有 %d 条信号与其他信号画在同一个落点上（同一分钟，或同一段缺口）；点的颜色按%s的先后取第一条，%s。",
			merged, strings.Join([]string{Explain(signalResultText, domain.ResultRejected), Explain(signalResultText, domain.ResultIgnored),
				Explain(signalResultText, domain.ResultGapSkipped), Explain(signalResultText, domain.ResultAccepted),
				Explain(signalResultText, domain.ResultUnchanged)}, "、"), how))
	}
	return notes
}

// drawableResult 报告信号是否上图：accepted、unchanged、ignored、rejected、gap_skipped。
func drawableResult(result string) bool {
	switch result {
	case domain.ResultAccepted, domain.ResultUnchanged, domain.ResultIgnored, domain.ResultRejected, domain.ResultGapSkipped:
		return true
	}
	return false
}

// locate 给一个时刻定落点，判定顺序固定：所在分钟有 K 线时落在该根的槽位中心；
// 落在某条缺口区间内（区间终点算在尾段缺口里）时落在色带中心；没有尾段色带而时刻不早于区间终点时，
// 贴在最后一个槽位的右边缘。
// 返回的 slot 或 band 是对应槽位或色带的下标，没有时为 -1。
func locate(xm xMap, slotOf map[int64]int, gaps []dataset.Gap, t, winTo int64) (x int, pos string, slot, band int) {
	if t >= 0 {
		if i, ok := slotOf[t-t%domain.BarMs]; ok {
			return xm.center(i), posSlot, i, -1
		}
	}
	for b, g := range gaps {
		// 区间终点属于尾段缺口：设计书 5.1 的尾段是 (末根收盘, to]，引擎把可用时刻不晚于 to 的剩余信号记 gap_skipped。
		if g.Contains(t) || (g.EndMS == winTo && t == winTo) {
			return xm.bandCenter(b), posGap, -1, b
		}
	}
	return xm.rightEdge(), posEdge, -1, -1
}

// newChart 建一张图的边框、色带与横轴标签。top 是绘图区上沿。
func newChart(kind, title string, xm xMap, bars []domain.Candle, gaps []dataset.Gap, top, plotH int, withDate bool) Chart {
	c := Chart{
		Kind: kind, Title: title,
		Width: xm.width(), Height: top + plotH + axisBand,
		PlotX: xm.plotX, PlotY: top, PlotW: xm.plotW, PlotH: plotH,
		PlotRight: xm.plotX + xm.plotW, LabelX: xm.plotX - 6,
	}
	for b, g := range gaps {
		c.Bands = append(c.Bands, Band{X: xm.bandX[b], Y: top, W: bandWidth, H: plotH,
			Title: fmt.Sprintf("缺口：%s 至 %s，缺 %d 根", utcSecond(g.StartMS), utcSecond(g.EndMS), g.Minutes())})
	}
	// 色带标签按间距抽稀，相邻标签不重叠。
	last := -bandLabelGap
	for b, g := range gaps {
		x := xm.bandX[b] + bandWidth/2
		if x-last >= bandLabelGap {
			c.BandLabels = append(c.BandLabels, BandLabel{X: x, Y: titleBand + 11, Label: fmt.Sprintf("缺 %d 根", g.Minutes())})
			last = x
		}
	}
	c.XTicks = xTicks(xm, bars, top+plotH+18, withDate)
	return c
}

// xTicks 取横轴时间标签：每隔几根取一个，相邻标签至少相隔一个标签宽度
// （只写时分用 labelGap，带月日用 datedLabelGap）；标签是该根 K 线的真实开盘时刻，不按像素位置推算。
// 末根尽量保留，挤不下时替换掉前一个。
func xTicks(xm xMap, bars []domain.Candle, y int, withDate bool) []XTick {
	n := len(bars)
	gap := labelGap
	if withDate {
		gap = datedLabelGap
	}
	step := (gap + xm.slotW - 1) / xm.slotW
	if step < 1 {
		step = 1
	}
	var out []XTick
	last := -gap
	for i := 0; i < n; i += step {
		x := xm.center(i)
		if x-last >= gap {
			out = append(out, XTick{X: x, Y: y, Label: axisLabel(bars[i].OpenTimeMS, withDate)})
			last = x
		}
	}
	if len(out) > 0 {
		x := xm.center(n - 1)
		if x != out[len(out)-1].X {
			// 末根与上一个标签挤在一起、去掉上一个后放得下：用末根的标签换掉它。两边都放不下时保留上一个。
			if x-out[len(out)-1].X < gap && len(out) >= 2 && x-out[len(out)-2].X >= gap {
				out = out[:len(out)-1]
			}
			if x-out[len(out)-1].X >= gap {
				out = append(out, XTick{X: x, Y: y, Label: axisLabel(bars[n-1].OpenTimeMS, withDate)})
			}
		}
	}
	return out
}

// fixedY 把纵轴包装成按定点值取像素的函数。
func fixedY(a axis) func(domain.Fixed) int {
	return func(v domain.Fixed) int { return a.y(big.NewInt(int64(v))) }
}

// candle 画一根蜡烛：实体至少 1 像素高，影线从最高价到最低价。
func candle(xm xMap, i int, b domain.Candle, y func(domain.Fixed) int, base string) Candle {
	yO, yC := y(b.Open), y(b.Close)
	top, bot := yO, yC
	if bot < top {
		top, bot = bot, top
	}
	if bot == top {
		bot++
	}
	w := xm.slotW - candleGap
	if w < 1 {
		w = 1
	}
	return Candle{
		X: xm.start[i] + (xm.slotW-w)/2, Y: top, W: w, H: bot - top,
		WickX: xm.center(i), WickY1: y(b.High), WickY2: y(b.Low), Up: b.Close >= b.Open, Bar: b.OpenTimeMS,
		Title: fmt.Sprintf("K 线开盘 %s\n开 %s 高 %s 低 %s 收 %s\n量 %s %s",
			utcSecond(b.OpenTimeMS), b.Open, b.High, b.Low, b.Close, b.Volume, base),
	}
}

// polyline 把保留的下标连成折线：相邻两个保留点不在同一连续段（中间隔着中段缺口）时断开；
// 只有一个点的段画成点标记。
func polyline(xm xMap, segOf []int, kept []int, y func(int) int, class string) (lines []Seg, dots []Dot) {
	var pts []string
	lx, ly := 0, 0
	flush := func() {
		switch {
		case len(pts) == 1:
			dots = append(dots, Dot{X: lx, Y: ly, R: dotR, Class: "d-" + class})
		case len(pts) > 1:
			lines = append(lines, Seg{Points: strings.Join(pts, " "), Class: class})
		}
		pts = nil
	}
	prev := -1
	for _, i := range kept {
		if segOf[i] != prev {
			flush()
		}
		lx, ly = xm.center(i), y(i)
		pts = append(pts, strconv.Itoa(lx)+","+strconv.Itoa(ly))
		prev = segOf[i]
	}
	flush()
	return lines, dots
}

// stepLine 把保留的下标连成阶梯线：先水平走到新的一列，再垂直到新的值；
// 在缺口处的断开规则与折线相同。
func stepLine(xm xMap, segOf []int, kept []int, y func(int) int, class string) (lines []Seg, dots []Dot) {
	var pts []string
	lx, ly := 0, 0
	have := false
	flush := func() {
		switch {
		case len(pts) == 1:
			dots = append(dots, Dot{X: lx, Y: ly, R: dotR, Class: "d-" + class})
		case len(pts) > 1:
			lines = append(lines, Seg{Points: strings.Join(pts, " "), Class: class})
		}
		pts, have = nil, false
	}
	prev := -1
	for _, i := range kept {
		x, yy := xm.center(i), y(i)
		if segOf[i] != prev {
			flush()
		}
		if have {
			pts = append(pts, fmt.Sprintf("%d,%d", x, ly), fmt.Sprintf("%d,%d", x, yy))
		} else {
			pts = append(pts, fmt.Sprintf("%d,%d", x, yy))
		}
		lx, ly, have, prev = x, yy, true, segOf[i]
	}
	flush()
	return lines, dots
}

// summarize 把标记按所在列汇总：落在槽位的并入该槽位，落在色带的并入该色带，贴边的并入最后一个槽位。
// 每列给出这一根的时刻与信号、成交的个数。
func summarize(xm xMap, bars []domain.Candle, gaps []dataset.Gap, signals, fills []Marker, top, height int) []Column {
	type col struct {
		x, w   int
		bar    int64
		start  string
		sig    int
		fills  int
		result [7]int
		buy    int
	}
	cols := map[int]*col{}
	slotCol := func(i int) *col {
		if c := cols[i]; c != nil {
			return c
		}
		c := &col{x: xm.start[i], w: xm.slotW, bar: bars[i].OpenTimeMS}
		cols[i] = c
		return c
	}
	for _, m := range signals {
		switch m.Pos {
		case posSlot:
			c := slotCol(m.slot)
			c.sig++
			c.result[resultIndex(m.Class)]++
		case posGap:
			// 色带列用负下标，与槽位列区分。
			if c := cols[-1-m.band]; c == nil {
				g := gaps[m.band]
				c = &col{x: xm.bandX[m.band], w: bandWidth, start: utcSecond(g.StartMS) + " 至 " + utcSecond(g.EndMS)}
				cols[-1-m.band] = c
			}
			cols[-1-m.band].sig++
			cols[-1-m.band].result[resultIndex(m.Class)]++
		default:
			slotCol(len(bars)-1).sig++
		}
	}
	for _, m := range fills {
		c := slotCol(m.slot)
		c.fills++
		if m.Side == domain.SideBuy {
			c.buy++
		}
	}
	keys := make([]int, 0, len(cols))
	for k := range cols {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool { return cols[keys[a]].x < cols[keys[b]].x })
	out := make([]Column, 0, len(keys))
	for _, k := range keys {
		c := cols[k]
		var b strings.Builder
		if c.bar != 0 {
			b.WriteString(utcSecond(c.bar))
		} else {
			b.WriteString("缺口 " + c.start)
		}
		if c.sig > 0 {
			fmt.Fprintf(&b, "\n信号 %d 个", c.sig)
			for r, cnt := range c.result {
				if cnt > 0 {
					fmt.Fprintf(&b, "，%s %d", Explain(signalResultText, signalResults[r]), cnt)
				}
			}
		}
		if c.fills > 0 {
			fmt.Fprintf(&b, "\n成交 %d 个（%s %d，%s %d）", c.fills, Explain(sideText, domain.SideBuy), c.buy,
				Explain(sideText, domain.SideSell), c.fills-c.buy)
		}
		out = append(out, Column{X: c.x, Y: top, W: c.w, H: height, Bar: c.bar, Title: b.String()})
	}
	return out
}

// signalResults 是信号结果的固定顺序；resultIndex 把 CSS 类名里的结果码映射到它。
var signalResults = []string{
	domain.ResultAccepted, domain.ResultUnchanged, domain.ResultDuplicate, domain.ResultRejected,
	domain.ResultIgnored, domain.ResultOutsideWindow, domain.ResultGapSkipped,
}

func resultIndex(class string) int {
	code := strings.TrimPrefix(class, "sig-")
	for i, r := range signalResults {
		if r == code {
			return i
		}
	}
	return len(signalResults) - 1
}

// signalTitle 是信号点的悬浮说明。
func signalTitle(s domain.Signal, base string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "信号 %s/%s\n目标 %s %s\n%s", s.Source, s.ID, s.Target, base, Explain(signalResultText, s.Result))
	if s.Reason != "" {
		fmt.Fprintf(&b, "\n原因 %s", Explain(signalReasonText, s.Reason))
	}
	fmt.Fprintf(&b, "\n事件 %s\n可用 %s", utcSecond(s.EventTimeMS), utcSecond(s.AvailableAtMS))
	return b.String()
}

// fillTitle 是成交点的悬浮说明：模拟时刻与记录时刻都给出。
func fillTitle(f domain.Fill, base, unit string) string {
	return fmt.Sprintf("成交 %s/%s %s\n数量 %s %s\n价格 %s %s\n名义额 %s %s\n手续费 %s %s\n模拟 %s\n记录 %s",
		f.Source, f.SignalID, Explain(sideText, f.Side), f.Qty, base, f.Price, unit, f.Notional, unit, f.Fee, unit,
		utcSecond(f.ModeledFillTimeMS), utcSecond(f.RecordedAtMS))
}
