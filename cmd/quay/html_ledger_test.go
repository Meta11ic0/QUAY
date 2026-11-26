package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/report"
)

// checkSVGAgainstLedger 用输出目录里的 CSV 与数据集的 bars.csv 重算三张图的全部坐标，逐个与报告里的图元核对。
// 横轴按共识第 16 条的公式；纵轴取报告里首末刻度标签的数值，按精确有理数换算（共识第 18 条）。
// 根数不超过 2000 时逐点核对全部图元；抽样模式下只核对抽样规则保证成立的那些（顶点是保留点、首末根在、不跨缺口）。
func checkSVGAgainstLedger(t *testing.T, dir, dataDir string, els []*hElem) {
	t.Helper()
	equity := dataRows(t, dir, "equity.csv")
	n := len(equity)
	if n == 0 {
		t.Fatal("没有净值行，无法核对图")
	}
	row := func(l string) []string { return strings.Split(l, ",") }
	opens := make([]int64, n)
	for i, l := range equity {
		opens[i] = parseInt64(t, row(l)[0])
	}
	var run struct {
		Dataset struct {
			FromMS int64 `json:"from_ms"`
			ToMS   int64 `json:"to_ms"`
		} `json:"dataset"`
	}
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(dir, "run.json"))), &run); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		InitialCash string `json:"initial_cash"`
	}
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(dir, "summary.json"))), &summary); err != nil {
		t.Fatal(err)
	}
	initial := rat(t, summary.InitialCash)
	price, eq, dd := svgOf(els, "price"), svgOf(els, "equity"), svgOf(els, "drawdown")
	lx := layoutX(opens, run.Dataset.FromMS, run.Dataset.ToMS, frameX(t, price))
	sampled := n > 2000
	charts := map[string][]*hElem{"price": price, "equity": eq, "drawdown": dd}
	for _, kind := range []string{"price", "equity", "drawdown"} {
		svg := charts[kind]
		if len(svg) == 0 {
			t.Fatalf("缺少图 %s", kind)
		}
		checkCoordinates(t, svg)
		for _, e := range svg {
			for _, a := range []string{"x", "x1", "x2", "cx"} {
				if v, ok := e.attrs[a]; ok && (atoi(t, v) < 0 || atoi(t, v) > lx.width()) {
					t.Errorf("%s 图有图元超出 viewBox: <%s %s=%s>", kind, e.name, a, v)
				}
			}
		}
	}
	// 三张图共用同一套横轴：绘图区左边缘与宽度相同。
	for _, kind := range []string{"equity", "drawdown"} {
		if x, _, w, _ := plotOf(t, charts[kind]); x != lx.plotX || w != lx.plotW {
			t.Errorf("%s 图应与其他图共用横轴: x=%d w=%d", kind, x, w)
		}
	}

	// 色带：每段缺口一条，位置与宽度按公式；悬浮说明给出起止时刻。
	var bands []*hElem
	for _, e := range price {
		if e.hasClass("band") {
			bands = append(bands, e)
		}
	}
	if len(bands) != len(lx.gaps) {
		t.Errorf("应有 %d 条色带，得到 %d", len(lx.gaps), len(bands))
	}
	for k, e := range bands {
		if k >= len(lx.bandX) {
			break
		}
		if atoi(t, e.attrs["x"]) != lx.bandX[k] || atoi(t, e.attrs["width"]) != bandPX ||
			!strings.Contains(titleText(els, indexOf(els, e)), "缺口") {
			t.Errorf("第 %d 条色带不符: %v", k, e.attrs)
		}
	}

	// 折线在缺口处断开：根数不超过 2000 时折线段数等于中段缺口数加一；任何一段不跨过色带。
	midGaps := 0
	for i := 1; i < n; i++ {
		if opens[i] != opens[i-1]+60000 {
			midGaps++
		}
	}
	for _, kind := range []string{"equity", "drawdown"} {
		var lines []*hElem
		for _, e := range charts[kind] {
			if e.name == "polyline" && e.hasClass(kind) {
				lines = append(lines, e)
			}
		}
		if !sampled && len(lines) != midGaps+1 {
			t.Errorf("%s 的折线段数应为中段缺口数加一（%d），得到 %d", kind, midGaps+1, len(lines))
		}
		for _, l := range lines {
			pts := points(t, l)
			for _, b := range lx.bandX {
				left, right := false, false
				for _, p := range pts {
					left = left || p[0] < b
					right = right || p[0] >= b+bandPX
				}
				if left && right {
					t.Errorf("%s 的一段折线横跨了色带 x=%d: %v", kind, b, pts)
				}
			}
		}
	}

	pa, ea, da := axisOf(t, price), axisOf(t, eq), axisOf(t, dd)
	// 价格图有逐列汇总时，单个标记不再各带悬浮；其余情形下悬浮列与每个标记都必须带非空的说明。
	aggregatedHover := false
	for _, e := range price {
		aggregatedHover = aggregatedHover || e.hasClass("hover")
	}
	for _, svg := range [][]*hElem{price, eq, dd} {
		for _, e := range svg {
			switch {
			case e.hasClass("hover"):
				if titleText(els, indexOf(els, e)) == "" {
					t.Errorf("悬浮列应带非空的悬浮说明: %v", e.attrs)
				}
			case e.attrs["data-kind"] == "fill" && !aggregatedHover && titleText(els, indexOf(els, e)) == "":
				t.Errorf("成交点应带悬浮说明: %v", e.attrs)
			}
		}
	}
	// 独立断言用的数据：全部最低价与最高价（来自数据集的 bars.csv）、成交价、净值、回撤与初始现金。
	ohlcv := map[string][]string{}
	for _, l := range dataRows(t, dataDir, "bars.csv") {
		f := strings.Split(l, ",")
		ohlcv[f[0]] = f
	}
	minLow, maxHigh := rat(t, "0"), rat(t, "0")
	for i := range equity {
		b, ok := ohlcv[fmt.Sprint(opens[i])]
		if !ok {
			t.Fatalf("数据集里没有开盘 %d 的 K 线", opens[i])
		}
		if i == 0 || rat(t, b[6]).Cmp(minLow) < 0 {
			minLow = rat(t, b[6])
		}
		if i == 0 || rat(t, b[5]).Cmp(maxHigh) > 0 {
			maxHigh = rat(t, b[5])
		}
	}
	for _, l := range dataRows(t, dir, "fills.csv") {
		f := strings.Split(l, ",")
		if rat(t, f[4]).Cmp(minLow) < 0 {
			minLow = rat(t, f[4])
		}
		if rat(t, f[4]).Cmp(maxHigh) > 0 {
			maxHigh = rat(t, f[4])
		}
	}
	var equities, drawdowns []*big.Rat
	for _, l := range equity {
		f := strings.Split(l, ",")
		equities = append(equities, rat(t, f[5]))
		drawdowns = append(drawdowns, rat(t, f[6]))
	}
	slotByOpen := map[int64]int{}
	for i, o := range opens {
		slotByOpen[o] = i
	}
	// expectX 给出一个信号的落点：所在分钟有 K 线取槽位中心，落在缺口内取色带中心，否则贴最后一个槽位的右边缘。
	expectX := func(ms int64) (int, string) {
		if i, ok := slotByOpen[ms-ms%60000]; ok {
			return lx.center(i), "slot"
		}
		for k, g := range lx.gaps {
			// 区间终点属于尾段缺口：设计书 5.1 的尾段是 (末根收盘, to]。
			if (ms >= g[0] && ms < g[1]) || (ms == run.Dataset.ToMS && g[1] == run.Dataset.ToMS) {
				return lx.bandX[k] + bandPX/2, "gap"
			}
		}
		return lx.start[n-1] + lx.slot, "edge"
	}

	// 价格图：蜡烛（或抽样后的收盘价折线）、信号点与成交点。
	var closeLine [][2]int
	var candles []*hElem
	var sigMark, fillMark []*hElem
	_, priceTop, _, _ := plotOf(t, price)
	for _, e := range price {
		switch {
		case e.hasClass("candle"):
			candles = append(candles, e)
		case e.name == "polyline" && e.hasClass("close"):
			closeLine = append(closeLine, points(t, e)...)
		case e.attrs["data-kind"] == "signal":
			sigMark = append(sigMark, e)
		case e.attrs["data-kind"] == "fill":
			fillMark = append(fillMark, e)
		}
	}
	bars := map[string][]string{}
	for _, l := range dataRows(t, dataDir, "bars.csv") {
		f := strings.Split(l, ",")
		bars[f[0]] = f
	}
	if sampled {
		if len(candles) != 0 {
			t.Errorf("抽样模式下不应画蜡烛: %d", len(candles))
		}
		// 抽样后的收盘价折线：每个顶点都是某一根 K 线的槽位中心与收盘价纵坐标，首根与末根在。
		set := map[[2]int]bool{}
		for i, l := range equity {
			set[[2]int{lx.center(i), pa.y(rat(t, row(l)[2]))}] = true
		}
		for _, p := range closeLine {
			if !set[p] {
				t.Errorf("收盘价折线上出现不属于任何一根 K 线的点: %v", p)
			}
		}
		if len(closeLine) < 2 || closeLine[0][0] != lx.center(0) || closeLine[len(closeLine)-1][0] != lx.center(n-1) {
			t.Errorf("收盘价折线应从首根画到末根")
		}
		// 带标记的根是锚点：渲染器须把锚点传给抽样，这些根的点才会在折线上。
		onLine := map[[2]int]bool{}
		for _, p := range closeLine {
			onLine[p] = true
		}
		for _, m := range append(append([]*hElem{}, sigMark...), fillMark...) {
			if m.attrs["data-pos"] != "slot" {
				continue
			}
			i, ok := slotByOpen[parseInt64(t, m.attrs["data-t"])-parseInt64(t, m.attrs["data-t"])%60000]
			if !ok {
				t.Fatalf("标记 %v 的时刻不对应任何一根 K 线", m.attrs)
			}
			if !onLine[[2]int{lx.center(i), pa.y(rat(t, row(equity[i])[2]))}] {
				t.Errorf("带标记的第 %d 根应作为锚点保留在收盘价折线上", i)
			}
		}
	} else {
		if len(candles) != n {
			t.Fatalf("蜡烛数应等于 K 线根数: %d != %d", len(candles), n)
		}
		for i, c := range candles {
			b, ok := bars[fmt.Sprint(opens[i])]
			if !ok {
				t.Fatalf("数据集里没有开盘 %d 的 K 线", opens[i])
			}
			if c.attrs["data-bar"] != fmt.Sprint(opens[i]) {
				t.Errorf("第 %d 根蜡烛的 data-bar 应为开盘毫秒: %q", i, c.attrs["data-bar"])
			}
			yO, yC := pa.y(rat(t, b[4])), pa.y(rat(t, b[7]))
			top, h := yO, yC-yO
			if h < 0 {
				top, h = yC, yO-yC
			}
			if h == 0 {
				h = 1
			}
			bodyW := lx.slot - 2
			var body, wick *hElem
			for _, ch := range children(els, indexOf(els, c)) {
				if ch.name == "rect" {
					body = ch
				} else if ch.hasClass("wick") {
					wick = ch
				}
			}
			if body == nil || wick == nil {
				t.Fatalf("第 %d 根蜡烛缺实体或影线", i)
			}
			if x := atoi(t, body.attrs["x"]); x != lx.start[i]+(lx.slot-bodyW)/2 || atoi(t, body.attrs["width"]) != bodyW ||
				atoi(t, body.attrs["y"]) != top || atoi(t, body.attrs["height"]) != h {
				t.Errorf("第 %d 根蜡烛的实体不符: %v（应为 x=%d y=%d w=%d h=%d）", i, body.attrs, lx.start[i]+(lx.slot-bodyW)/2, top, bodyW, h)
			}
			if (b[7] >= b[4]) != body.hasClass("up") {
				t.Errorf("第 %d 根蜡烛的涨跌色不符", i)
			}
			if atoi(t, wick.attrs["x1"]) != lx.center(i) || atoi(t, wick.attrs["x2"]) != lx.center(i) ||
				atoi(t, wick.attrs["y1"]) != pa.y(rat(t, b[5])) || atoi(t, wick.attrs["y2"]) != pa.y(rat(t, b[6])) {
				t.Errorf("第 %d 根蜡烛的影线不符: %v", i, wick.attrs)
			}
		}
	}
	// 成交点：画在模拟成交所在那根的槽位中心与成交价上。
	fills := map[string][]string{}
	for _, l := range dataRows(t, dir, "fills.csv") {
		f := strings.Split(l, ",")
		fills[f[0]+"/"+f[1]] = f
	}
	if len(fillMark) != len(fills) {
		t.Errorf("成交点数应等于成交笔数: %d != %d", len(fillMark), len(fills))
	}
	for _, m := range fillMark {
		f, ok := fills[m.attrs["data-source"]+"/"+m.attrs["data-id"]]
		if !ok {
			t.Errorf("图上的成交 %v 在 fills.csv 里没有", m.attrs)
			continue
		}
		i, ok := slotByOpen[parseInt64(t, f[7])]
		if !ok {
			t.Errorf("成交 %s 的模拟时刻不是任何一根 K 线的开盘", f[1])
			continue
		}
		if xCenter(t, m) != lx.center(i) || yCenter(t, m) != pa.y(rat(t, f[4])) ||
			m.attrs["data-side"] != f[2] || !m.hasClass("fill-"+f[2]) || m.attrs["data-t"] != f[7] || m.attrs["data-pos"] != "slot" {
			t.Errorf("成交点 %s 的位置或属性不符: %v（应为 x=%d y=%d）", f[1], m.attrs, lx.center(i), pa.y(rat(t, f[4])))
		}
	}
	// 信号点：不上图的不出现；上图的位置按落点规则，都在价格上方的同一条信号带里。
	// 同一落点的多条信号合并成一个点：合并点的条数之和等于上图的信号数，每条信号都能在它那个落点的悬浮里找到。
	type sigRow struct{ source, id string }
	byX := map[int][]*hElem{}
	for _, m := range sigMark {
		byX[xCenter(t, m)] = append(byX[xCenter(t, m)], m)
	}
	drawable := 0
	sigY := -1
	for _, l := range dataRows(t, dir, "signals.csv") {
		f := strings.Split(l, ",")
		if !drawableResults[f[5]] {
			continue
		}
		drawable++
		x, pos := expectX(parseInt64(t, f[3]))
		ms := byX[x]
		if len(ms) == 0 {
			t.Errorf("上图的信号 %s/%s 在它的落点 x=%d 没有信号点", f[0], f[1], x)
			continue
		}
		m := ms[0]
		if m.attrs["data-pos"] != pos {
			t.Errorf("信号 %s 的落点类型不符: %s（应为 %s）", f[1], m.attrs["data-pos"], pos)
		}
		if m.attrs["data-id"] != "" && m.attrs["data-id"] != f[1] {
			t.Errorf("信号点 %s 的 id 不符: %s", f[1], m.attrs["data-id"])
		}
		if m.attrs["data-id"] == "" && !strings.Contains(titleText(els, indexOf(els, m)), "信号 "+f[0]+"/"+f[1]+"\n") {
			t.Errorf("合并点的悬浮应列出信号 %s/%s", f[0], f[1])
		}
	}
	total := 0
	for _, m := range sigMark {
		n := 1
		if c := m.attrs["data-count"]; c != "" {
			n = atoi(t, c)
		}
		total += n
		if !drawableResults[strings.TrimPrefix(firstClass(m, "sig-"), "sig-")] {
			t.Errorf("不上图的信号出现在图上: %v", m.attrs)
		}
		if !aggregatedHover && titleText(els, indexOf(els, m)) == "" {
			t.Errorf("信号点应带悬浮说明: %v", m.attrs)
		}
		y := yCenter(t, m)
		if sigY >= 0 && y != sigY {
			t.Errorf("信号点应在同一条信号带里")
		}
		if y >= priceTop {
			t.Errorf("信号点应在价格上方的信号带里: cy=%d 绘图区上沿 %d", y, priceTop)
		}
		sigY = y
	}
	if total != drawable {
		t.Errorf("信号点的条数之和应等于上图的信号数: %d != %d", total, drawable)
	}

	// 与实现无关的纵轴断言：覆盖性与紧凑性从数据算出来，不从报告自己的刻度标签反推，
	// 否则纵轴范围取错时交叉核对会自洽。范围须覆盖全部最高价、最低价与成交价，净值图含初始现金，回撤图从 0 起；
	// 数据极值到纵轴边界的余量小于一个步长。
	assertAxisCovers(t, "价格", price, minLow, maxHigh)
	assertAxisCovers(t, "净值", eq, ratMin(t, rat(t, summary.InitialCash), equities...), ratMax(t, rat(t, summary.InitialCash), equities...))
	assertAxisCovers(t, "回撤", dd, rat(t, "0"), ratMax(t, rat(t, "0"), drawdowns...))
	if da.lo.Sign() != 0 {
		t.Errorf("回撤纵轴应从 0 起: %s", da.lo.RatString())
	}

	// 横轴时间标签：每个标签落在某一根 K 线的槽位中心，文字是该根开盘的真实 UTC 时刻（窗口超过一天时带月日）；
	// 相邻标签至少相隔一个标签宽度；文字的坐标在 viewBox 内。
	withDate := run.Dataset.ToMS-run.Dataset.FromMS > 24*3600*1000
	for _, kind := range []string{"price", "equity", "drawdown"} {
		svg := svgOf(els, kind)
		root := byID(els, "chart-"+kind)
		vb := strings.Fields(root.attrs["viewBox"])
		width, height := atoi(t, vb[2]), atoi(t, vb[3])
		var ticks []*hElem
		for _, e := range svg {
			if e.hasClass("xlab") {
				ticks = append(ticks, e)
				if x, y := atoi(t, e.attrs["x"]), atoi(t, e.attrs["y"]); x < 0 || x > width || y < 0 || y > height {
					t.Errorf("%s 图的时间标签画在 viewBox 之外: %v", kind, e.attrs)
				}
			}
			if e.name == "text" {
				if x, y := atoi(t, e.attrs["x"]), atoi(t, e.attrs["y"]); x < 0 || x > width || y < 0 || y > height {
					t.Errorf("%s 图的文字 %q 画在 viewBox 之外: %v", kind, e.text, e.attrs)
				}
			}
		}
		if len(ticks) == 0 || (n > 1 && len(ticks) < 2) {
			t.Fatalf("%s 图的时间标签太少: %d", kind, len(ticks))
		}
		gap := 60
		if withDate {
			gap = 80
		}
		prevOpen := int64(-1)
		for k, tk := range ticks {
			i := slotOfX(lx, atoi(t, tk.attrs["x"]))
			if i < 0 || tk.text != timeLabel(opens[i], withDate) {
				t.Errorf("%s 图的时间标签应取该槽位 K 线的真实开盘时刻: %q（横坐标 %s）", kind, tk.text, tk.attrs["x"])
				continue
			}
			if opens[i] <= prevOpen {
				t.Errorf("%s 图的时间标签应随时间严格递增", kind)
			}
			prevOpen = opens[i]
			if k > 0 && atoi(t, tk.attrs["x"])-atoi(t, ticks[k-1].attrs["x"]) < gap {
				t.Errorf("%s 图相邻时间标签至少相隔 %d 像素", kind, gap)
			}
		}
		first, last := ticks[0], ticks[len(ticks)-1]
		if atoi(t, first.attrs["x"]) != lx.center(0) || atoi(t, last.attrs["x"]) != lx.center(n-1) {
			t.Errorf("%s 图的首末时间标签应在首末根的槽位中心", kind)
		}
	}

	// 净值图：净值折线、初始现金虚线、峰值阶梯线、逐根悬浮列。
	_, eqTop, _, eqH := plotOf(t, eq)
	initY := ea.y(initial)
	var eqLine, stepLine [][2]int
	var base *hElem
	hover := 0
	for _, e := range eq {
		switch {
		case e.name == "polyline" && e.hasClass("equity"):
			eqLine = append(eqLine, points(t, e)...)
		case e.name == "polyline" && e.hasClass("step"):
			stepLine = append(stepLine, points(t, e)...)
		case e.hasClass("baseline"):
			base = e
		case e.hasClass("hover"):
			hover++
			i := slotByOpen[parseInt64(t, e.attrs["data-bar"])]
			if atoi(t, e.attrs["x"]) != lx.start[i] || atoi(t, e.attrs["width"]) != lx.slot ||
				atoi(t, e.attrs["y"]) != eqTop || atoi(t, e.attrs["height"]) != eqH {
				t.Errorf("第 %d 列的悬浮区应覆盖它所代表的槽位", i)
			}
		}
	}
	if base == nil || atoi(t, base.attrs["y1"]) != initY || atoi(t, base.attrs["y2"]) != initY ||
		atoi(t, base.attrs["x1"]) != lx.plotX || atoi(t, base.attrs["x2"]) != lx.plotX+lx.plotW {
		t.Errorf("初始现金虚线应在初始现金的纵坐标上并横贯绘图区: %v", base)
	}
	// 峰值阶梯线经过的点：未抽样时逐根；抽样时只经过保留点，其中规则保证保留的有
	// 每桶的首末根与净值创出新高的每一根（其余保留点取决于锚点，测试不重算）。
	peak := initial
	peakSet := map[[2]int]bool{}
	eqSet := map[[2]int]bool{}
	bucket := 1
	if sampled {
		bucket = report.BucketWidth(n)
	}
	for i, l := range equity {
		v := rat(t, row(l)[5])
		newHigh := v.Cmp(peak) > 0
		if newHigh {
			peak = v
		}
		if !sampled || newHigh || i%bucket == 0 || i%bucket == bucket-1 || i == n-1 {
			peakSet[[2]int{lx.center(i), ea.y(peak)}] = true
		}
		eqSet[[2]int{lx.center(i), ea.y(v)}] = true
	}
	// 相等的净值在输出里有相等的纵坐标：从折线上实际画出的点读，不拿实现的换算自己比自己。
	yOfValue := map[string]int{}
	for _, p := range eqLine {
		i := slotOfX(lx, p[0])
		if i < 0 {
			continue
		}
		if y, seen := yOfValue[row(equity[i])[5]]; seen && y != p[1] {
			t.Errorf("相等的净值 %s 在折线上有不同的纵坐标: %d 与 %d", row(equity[i])[5], y, p[1])
		} else if !seen {
			yOfValue[row(equity[i])[5]] = p[1]
		}
	}
	if !sampled {
		if len(eqLine) != n {
			t.Fatalf("净值折线应有 %d 个点: %d", n, len(eqLine))
		}
		for i, p := range eqLine {
			if !eqSet[p] || p[0] != lx.center(i) {
				t.Errorf("净值折线的第 %d 个点不符: %v", i, p)
			}
		}
	} else {
		for _, p := range eqLine {
			if !eqSet[p] {
				t.Errorf("净值折线上出现不属于任何一根 K 线的点: %v", p)
			}
		}
		if eqLine[0][0] != lx.center(0) || eqLine[len(eqLine)-1][0] != lx.center(n-1) {
			t.Errorf("净值折线应从首根画到末根")
		}
	}
	for p := range peakSet {
		found := false
		for _, q := range stepLine {
			found = found || q == p
		}
		if !found {
			t.Errorf("峰值阶梯线应经过每一根的峰值点 %v", p)
		}
	}
	// 未抽样时逐根悬浮，列数等于 K 线根数；抽样时每个保留点一列，列数等于净值折线的顶点数；
	// 保留点超过 4000 时没有逐根悬浮列，明细见 CSV。
	if vertices := len(eqLine); vertices <= 4000 && hover != vertices {
		t.Errorf("净值图应每个保留点悬浮一列: 顶点 %d，悬浮列 %d", vertices, hover)
	} else if vertices > 4000 && hover != 0 {
		t.Errorf("保留点过多时不应再逐根悬浮: %d", hover)
	}

	// 回撤图：回撤折线与最大回撤点。
	var ddLine [][2]int
	var maxdd *hElem
	for _, e := range dd {
		switch {
		case e.name == "polyline" && e.hasClass("drawdown"):
			ddLine = append(ddLine, points(t, e)...)
		case e.attrs["data-kind"] == "maxdd":
			maxdd = e
		}
	}
	maxDD, at := rat(t, "0"), 0
	ddSet := map[[2]int]bool{}
	for i, l := range equity {
		v := rat(t, row(l)[6])
		if v.Cmp(maxDD) > 0 {
			maxDD, at = v, i
		}
		ddSet[[2]int{lx.center(i), da.y(v)}] = true
	}
	if !sampled {
		if len(ddLine) != n {
			t.Fatalf("回撤折线应有 %d 个点: %d", n, len(ddLine))
		}
		for i, p := range ddLine {
			if !ddSet[p] || p[0] != lx.center(i) {
				t.Errorf("回撤折线的第 %d 个点不符: %v", i, p)
			}
		}
	} else {
		for _, p := range ddLine {
			if !ddSet[p] {
				t.Errorf("回撤折线上出现不属于任何一根 K 线的点: %v", p)
			}
		}
	}
	if maxDD.Sign() > 0 {
		if maxdd == nil || atoi(t, maxdd.attrs["cx"]) != lx.center(at) || atoi(t, maxdd.attrs["cy"]) != da.y(maxDD) ||
			maxdd.attrs["data-t"] != fmt.Sprint(opens[at]) {
			t.Errorf("最大回撤点应标在最大回撤所在那根: %v", maxdd)
		}
	} else if maxdd != nil {
		t.Errorf("没有回撤时不应标最大回撤点")
	}
}

func indexOf(els []*hElem, e *hElem) int {
	for i, x := range els {
		if x == e {
			return i
		}
	}
	return -1
}

// firstClass 取 class 里以 prefix 开头的第一个类名。
func firstClass(e *hElem, prefix string) string {
	for _, f := range strings.Fields(e.attrs["class"]) {
		if strings.HasPrefix(f, prefix) {
			return f
		}
	}
	return ""
}
