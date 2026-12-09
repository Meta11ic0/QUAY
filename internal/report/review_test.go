package report

import (
	"math/big"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

// 本文件是 S3 四席复核后补的用例：产品席、开发席与测试席指出的呈现缺陷与测试缺口。

// 同一落点的多条信号合并成一个点：颜色按固定优先级，悬浮列出全部，带合并条数；
// 细刻度带模式同样合并；逐列汇总按合并前的条数计并附中文释义。
func TestMergedSignalsAtSameSlot(t *testing.T) {
	bars := barsAt(seq(0, 5), fx("100"))
	meta := metaFor(goldenStart, goldenStart+5*60000)
	sig := func(id, target, result, reason string) domain.Signal {
		return domain.Signal{Source: "fixture", ID: id, EventTimeMS: minMS(1), AvailableAtMS: minMS(1),
			Target: fx(target), Result: result, Reason: reason}
	}
	three := []domain.Signal{
		sig("ok", "0.5", domain.ResultAccepted, ""),
		sig("over", "5", domain.ResultRejected, domain.ReasonTargetLimit),
		sig("ig", "0.25", domain.ResultIgnored, domain.ReasonPendingLocked),
	}
	charts, notes := buildCharts(craftedInput(bars, meta, three, nil, nil))
	price := charts[0]
	var at1 []Marker
	for _, m := range price.Markers {
		if m.Kind == "signal" {
			at1 = append(at1, m)
		}
	}
	if len(at1) != 1 {
		t.Fatalf("同一分钟的三条信号应合并成一个点，得到 %d 个: %+v", len(at1), price.Markers)
	}
	m := at1[0]
	if m.Class != "sig-rejected" || m.Count != 3 || m.Source != "" || m.ID != "" || m.X != price.PlotX+120+60 {
		t.Errorf("合并点应取优先级最高的颜色、带条数、不带单条信号的来源与 id，并在该分钟槽位中心: %+v", m)
	}
	for _, w := range []string{"信号 fixture/ok", "信号 fixture/over", "信号 fixture/ig", "已拒绝（rejected）",
		"原因 超过仓位上限（target_limit）", "已接受（accepted）", "已忽略（ignored）"} {
		if !strings.Contains(m.Title, w) {
			t.Errorf("合并点的悬浮应列出每一条信号，缺 %q:\n%s", w, m.Title)
		}
	}
	if got := strings.Join(notes, "\n"); !strings.Contains(got, "有 3 条信号与其他信号画在同一个落点上（同一分钟，或同一段缺口）") ||
		!strings.Contains(got, "悬浮列出这一落点的全部信号。") ||
		!strings.Contains(got, "已拒绝（rejected）、已忽略（ignored）、缺口跳过（gap_skipped）、已接受（accepted）、未变化（unchanged）的先后") {
		t.Errorf("图注应写明合并规则:\n%s", got)
	}
	// 图例只列出现过的信号结果，顺序同优先级。
	var classes []string
	for _, l := range price.Legend {
		classes = append(classes, l.Class)
	}
	if strings.Join(classes, ",") != "up,down,band,sig-rejected,sig-ignored,sig-accepted" {
		t.Errorf("价格图图例不符: %v", classes)
	}

	// 细刻度带：同一分钟 202 条信号合并成一个刻度，仍带悬浮。
	var many []domain.Signal
	many = append(many, sig("over", "5", domain.ResultRejected, domain.ReasonTargetLimit))
	for i := 0; i < 201; i++ {
		many = append(many, sig("ig"+strconv.Itoa(i), "0.25", domain.ResultIgnored, domain.ReasonPendingLocked))
	}
	charts, _ = buildCharts(craftedInput(bars, meta, many, nil, nil))
	ticks := 0
	for _, mk := range charts[0].Markers {
		if mk.Kind == "signal" {
			ticks++
			if !mk.Thin || mk.Count != 202 || mk.Class != "sig-rejected" || mk.Title == "" {
				t.Errorf("细刻度带下同一分钟的信号应合并成一个带悬浮的刻度: Thin=%v Count=%d %s", mk.Thin, mk.Count, mk.Class)
			}
			if mk.W != 2 || mk.H != thinTickH || mk.X+mk.W/2 != charts[0].PlotX+180 {
				t.Errorf("合并后的刻度应以槽位中心为轴: %+v", mk)
			}
		}
	}
	if ticks != 1 {
		t.Errorf("应只有一个刻度: %d", ticks)
	}

	// 锚点过多时逐列汇总按合并前的条数计，并用中文释义；单个标记不再带悬浮。
	const n = 4002
	day := barsAt(seq(0, n), fx("100"))
	dayMeta := metaFor(goldenStart, goldenStart+n*60000)
	spread := append([]domain.Signal{}, three...)
	for i := 1; i < n; i++ {
		spread = append(spread, domain.Signal{Source: "fixture", ID: strconv.Itoa(i), EventTimeMS: minMS(i), AvailableAtMS: minMS(i),
			Target: fx("0.25"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
	}
	charts, notes = buildCharts(craftedInput(day, dayMeta, spread, nil, nil))
	price = charts[0]
	// 三条信号在分钟 1，与其余 4001 条各占一个槽位：每个带标记的槽位一列，共 4001 列。
	if len(price.Columns) == 0 || len(price.Columns) != n-1 {
		t.Fatalf("应处于逐列汇总模式，每个带标记的槽位一列: %d", len(price.Columns))
	}
	// 逐列汇总时标记都没有说明，整组移到「无说明」一组，画在悬浮列之下。
	if len(price.Untitled) == 0 || len(price.Markers) != 0 {
		t.Fatalf("逐列汇总模式下标记应全部无说明: 无说明 %d 个，有说明 %d 个", len(price.Untitled), len(price.Markers))
	}
	for k, mk := range price.Untitled {
		if mk.Title != "" {
			t.Fatalf("逐列汇总模式下第 %d 个标记不应再带说明文字（会白白写进报告）", k)
		}
	}
	// 逐列汇总时单个点没有悬浮：图注如实说明是按合并前的条数做列汇总。
	if got := strings.Join(notes, "\n"); !strings.Contains(got, "逐列汇总按合并前的条数计") || strings.Contains(got, "悬浮列出这一落点") {
		t.Errorf("逐列汇总时的合并图注不符:\n%s", got)
	}
	if first := price.Columns[0]; !strings.Contains(first.Title, "信号 4 个，已接受（accepted） 1，已拒绝（rejected） 1，已忽略（ignored） 2") ||
		!strings.Contains(first.Title, utcSecond(minMS(1))) {
		t.Errorf("逐列汇总应按合并前的条数计、附释义与时刻: %q", first.Title)
	}
	if second := price.Columns[1]; !strings.Contains(second.Title, "信号 1 个，已忽略（ignored） 1") {
		t.Errorf("逐列汇总应给出该列的条数与释义: %q", second.Title)
	}
}

// 横轴时间标签（八种配置：五根、单根、80 根、2000 根、1441 根、3000 根、44640 根带缺口、300 根隔一根缺一根）：
// 标签是该槽位 K 线开盘的真实 UTC 时刻，相邻标签至少相隔一个标签宽度（只写时分 60 像素，带月日 80 像素）；
// 首根与末根的标签都在。缺口标签同样按间距抽稀。
func TestAxisLabelsDoNotOverlap(t *testing.T) {
	cases := []struct {
		n   int
		gap int // 每隔多少分钟去掉一根；0 表示没有缺口
	}{
		{n: 1}, {n: 5}, {n: 80}, {n: 2000}, {n: 1441}, {n: 3000}, {n: 44640, gap: 100}, {n: 300, gap: 2},
	}
	for _, c := range cases {
		minutes := seq(0, c.n)
		if c.gap > 0 {
			minutes = minutes[:0]
			for m := 0; m < c.n; m++ {
				if m%c.gap != 0 {
					minutes = append(minutes, m)
				}
			}
		}
		bars := barsAt(minutes, fx("100"))
		meta := metaFor(goldenStart, goldenStart+int64(c.n)*60000)
		gaps := dataset.Gaps(meta.FromMS, meta.ToMS, bars)
		meta.GapPolicy, meta.MissingCount = "sparse", int64(len(gaps))
		in := runInput(t, smaSettings, meta, bars, nil)
		v, err := BuildView(in)
		if err != nil {
			t.Fatal(err)
		}
		withDate := c.n*60000 > 24*3600*1000
		xm := newXMap(gaps, bars, v.Charts[0].PlotX)
		gap := labelGap
		if withDate {
			gap = datedLabelGap
		}
		for _, ch := range v.Charts {
			if len(ch.XTicks) < 1 || (c.n > 1 && len(ch.XTicks) < 2) {
				t.Fatalf("%d 根：时间标签太少: %+v", c.n, ch.XTicks)
			}
			if c.n == 1 {
				if len(ch.XTicks) != 1 || ch.XTicks[0].X != xm.center(0) {
					t.Errorf("单根数据集应只有一个时间标签，在该根的槽位中心: %+v", ch.XTicks)
				}
				continue
			}
			prevT := int64(-1)
			for k, tk := range ch.XTicks {
				// 标签的横坐标是某一根 K 线的槽位中心，文本是该根开盘的时刻。
				i := -1
				for j := range bars {
					if xm.center(j) == tk.X {
						i = j
						break
					}
				}
				if i < 0 || tk.Label != axisLabel(bars[i].OpenTimeMS, withDate) {
					t.Errorf("%d 根：时间标签应取该根 K 线的真实开盘时刻: %+v", c.n, tk)
					continue
				}
				if bars[i].OpenTimeMS <= prevT {
					t.Errorf("%d 根：时间标签应随时间严格递增", c.n)
				}
				prevT = bars[i].OpenTimeMS
				if k > 0 && tk.X-ch.XTicks[k-1].X < gap {
					t.Errorf("%d 根：相邻时间标签至少相隔 %d 像素: %+v", c.n, gap, ch.XTicks)
				}
				if tk.X < ch.PlotX || tk.X > ch.PlotRight {
					t.Errorf("%d 根：时间标签应在绘图区横向范围内: %+v", c.n, tk)
				}
			}
			// 标签自身不超宽：只写时分的 5 个字符约 28 像素，带月日的 11 个字符约 62 至 67 像素，都小于各自的最小间距。
			if withDate {
				if len(ch.XTicks[0].Label) != 11 || !strings.Contains(ch.XTicks[0].Label, " ") {
					t.Errorf("%d 根：超过一天的窗口，时间标签应带月日: %q", c.n, ch.XTicks[0].Label)
				}
			} else if len(ch.XTicks[0].Label) != 5 {
				t.Errorf("%d 根：一天以内的窗口，时间标签只写时分: %q", c.n, ch.XTicks[0].Label)
			}
			// 首根的标签总在；末根的标签总在：挤不下时换掉前一个，而不是丢掉末根。
			if first := ch.XTicks[0]; first.X != xm.center(0) || first.Label != axisLabel(bars[0].OpenTimeMS, withDate) {
				t.Errorf("%d 根：首根的时间标签应在首根的槽位中心: %+v", c.n, first)
			}
			if last := ch.XTicks[len(ch.XTicks)-1]; last.X != xm.center(len(bars)-1) ||
				last.Label != axisLabel(bars[len(bars)-1].OpenTimeMS, withDate) {
				t.Errorf("%d 根：末根的时间标签应保留: 末标签 %+v，末根中心 %d", c.n, last, xm.center(len(bars)-1))
			}
		}
		if c.gap > 0 {
			prev := -bandLabelGap
			for _, bl := range v.Charts[0].BandLabels {
				if bl.X-prev < bandLabelGap {
					t.Errorf("%d 根：相邻缺口标签至少相隔 %d 像素", c.n, bandLabelGap)
				}
				prev = bl.X
			}
			// 相邻色带只隔 28 像素时标签必须抽稀；色带相距很远时每条都可以标。
			wantMax := (xm.width() + bandLabelGap) / bandLabelGap
			if len(v.Charts[0].BandLabels) == 0 || len(v.Charts[0].BandLabels) > len(gaps) || len(v.Charts[0].BandLabels) > wantMax {
				t.Errorf("%d 根：缺口标签应按间距抽稀: %d 条标签、%d 段缺口", c.n, len(v.Charts[0].BandLabels), len(gaps))
			}
		}
	}
}

// 图例：图中出现的每种颜色都在图例里，图例只列出现过的信号结果与成交方向；抽样后价格图画收盘价折线。
func TestLegendCoversEveryMarkerColor(t *testing.T) {
	check := func(t *testing.T, in Input) Chart {
		t.Helper()
		v, err := BuildView(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range v.Charts {
			listed := map[string]bool{}
			for _, l := range ch.Legend {
				if listed[l.Class] || l.Label == "" {
					t.Errorf("%s 图的图例有重复类名或空说明: %+v", ch.Kind, ch.Legend)
				}
				listed[l.Class] = true
			}
			if len(ch.Legend) == 0 {
				t.Errorf("%s 图没有图例", ch.Kind)
			}
			for _, mk := range ch.Markers {
				if !listed[mk.Class] {
					t.Errorf("%s 图的标记颜色 %s 没有图例", ch.Kind, mk.Class)
				}
			}
			for _, d := range ch.Dots {
				if !listed[strings.TrimPrefix(d.Class, "d-")] {
					t.Errorf("%s 图的点 %s 没有图例", ch.Kind, d.Class)
				}
			}
			for _, l := range ch.Lines {
				if !listed[l.Class] {
					t.Errorf("%s 图的折线 %s 没有图例", ch.Kind, l.Class)
				}
			}
		}
		return v.Charts[0]
	}
	classes := func(c Chart) string {
		var s []string
		for _, l := range c.Legend {
			s = append(s, l.Class)
		}
		return strings.Join(s, ",")
	}
	price := check(t, goldenInput(t, false))
	if classes(price) != "up,down,band,sig-accepted,fill-buy,fill-sell" {
		t.Errorf("黄金外部信号运行的价格图图例不符: %s", classes(price))
	}
	// 零成交、零信号：图例只有蜡烛与色带。
	price = check(t, runInput(t, smaSettings, metaFor(goldenStart, goldenStart+5*60000), barsAt(seq(0, 5), fx("100")), nil))
	if classes(price) != "up,down,band" {
		t.Errorf("没有信号与成交时不应列出它们: %s", classes(price))
	}
	// 抽样后画收盘价折线，不列蜡烛。
	in := runInput(t, smaSettings, metaFor(goldenStart, goldenStart+2501*60000), sawBars(2501, goldenStart, fx("100"), fx("1")), nil)
	price = check(t, in)
	if !strings.HasPrefix(classes(price), "close,band,") || strings.Contains(classes(price), "up") {
		t.Errorf("抽样后的价格图图例应以收盘价折线开头、不列蜡烛: %s", classes(price))
	}
}

// 图表上方的提示行按本次运行实际提供的悬浮来写，四种状态各不相同。
func TestChartHintByState(t *testing.T) {
	const (
		candle = "价格图：悬浮 K 线、信号点与成交点可看到明细"
		line   = "价格图：抽样后的收盘价折线不悬浮，信号点与成交点可悬浮"
		column = "价格图：带标记的根太多，悬浮改为每一列的汇总"
		perBar = "净值图与回撤图：逐列悬浮，给出该分钟的数值。"
		none   = "净值图与回撤图：不提供悬浮，明细见 CSV。"
		legend = "颜色含义见下方图例。"
	)
	v, err := BuildView(goldenInput(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if v.Hint != candle+"；"+perBar+legend {
		t.Errorf("未抽样的提示行不符: %q", v.Hint)
	}
	n := 2501
	v, err = BuildView(runInput(t, smaSettings, metaFor(goldenStart, goldenStart+int64(n)*60000), sawBars(n, goldenStart, fx("100"), fx("1")), nil))
	if err != nil {
		t.Fatal(err)
	}
	if v.Hint != line+"；"+perBar+legend {
		t.Errorf("抽样的提示行不符: %q", v.Hint)
	}
	// 抽样且保留点超过 4000：净值与回撤不再逐列悬浮。
	in := craftedInput(flatBars(44640, goldenStart, fx("100")), metaFor(goldenStart, goldenStart+44640*60000), nil, nil, nil)
	// 三条序列在每桶内部各有不同的极值位置：每桶保留首末根加 5 个极值根，常规点远超 4000；没有任何信号与成交，锚点很少。
	for i := range in.Result.Equity {
		k := i % 45
		in.Bars[i].Close = fx("100")
		in.Result.Equity[i].Equity, in.Result.Equity[i].Drawdown = fx("1000"), 0
		switch {
		case k == 10:
			in.Bars[i].Close = fx("101")
		case k == 20:
			in.Bars[i].Close = fx("99")
		case k == 30:
			in.Result.Equity[i].Equity = fx("1001")
		case k == 35:
			in.Result.Equity[i].Equity = fx("999")
		case k == 15:
			in.Result.Equity[i].Drawdown = fx("0.002")
		}
		in.Bars[i].High = in.Bars[i].Close
		in.Bars[i].Low = in.Bars[i].Close
	}
	v, err = BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Charts[1].Columns) != 0 || len(v.Charts[0].Columns) != 0 || v.Charts[1].Kept <= 4000 {
		t.Fatalf("准备数据有误：保留点应超过 4000、锚点不超过 4000: 保留 %d，汇总列 %d，净值列 %d",
			v.Charts[1].Kept, len(v.Charts[0].Columns), len(v.Charts[1].Columns))
	}
	if v.Hint != line+"；"+none+legend {
		t.Errorf("保留点过多的提示行不符: %q", v.Hint)
	}
	// 带标记的根超过 4000：价格图改为逐列汇总。
	const n2 = 4002
	var signals []domain.Signal
	for i := 0; i < n2-1; i++ {
		signals = append(signals, domain.Signal{Source: "fixture", ID: strconv.Itoa(i), EventTimeMS: minMS(i), AvailableAtMS: minMS(i),
			Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
	}
	v, err = BuildView(craftedInput(barsAt(seq(0, n2), fx("100")), metaFor(goldenStart, goldenStart+n2*60000), signals, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	// 锚点都是保留点：逐列汇总出现时保留点必然超过 4000，净值图与回撤图也就没有逐列悬浮。
	if len(v.Charts[0].Columns) == 0 || len(v.Charts[0].Columns) != n2-1 || len(v.Charts[1].Columns) != 0 || v.Charts[1].Kept <= 4000 {
		t.Fatalf("准备数据有误：应处于逐列汇总模式且净值图无逐列悬浮: 汇总列 %d，净值列 %d，保留 %d",
			len(v.Charts[0].Columns), len(v.Charts[1].Columns), v.Charts[1].Kept)
	}
	if v.Hint != column+"；"+none+legend {
		t.Errorf("逐列汇总的提示行不符: %q", v.Hint)
	}
}

// 因缺口被取消的订单：它的信号在缺口之前进入席位，可用时刻不晚于缺口前最后一根 K 线的可用时刻，且没有成交。
// 这条不变量对三种情形都成立，而另外两种写法各只覆盖一部分：
//   - 意向在缺口前最后一根才进入席位：historical-close 下可用时刻等于缺口起点，按左闭右开算「落在缺口内」；
//     recorded-receive 下可用时刻晚于收盘时刻，落在缺口区间之内。共识原文「落在缺口区间内」只对这两种成立。
//   - 带延迟时意向跨根存续，被更后面的缺口取消：可用时刻早于缺口起点，不在缺口之内。
//     主 Agent 最初写的「必然早于缺口起点」只对这种成立。
func TestGapCancelledOrdersPrecedeTheGap(t *testing.T) {
	const delay = int64(100)
	// K 线在分钟 0、1、5、6、10：第 1 根收盘后策略发出买入，被紧随的缺口取消；
	// 第 6 根收盘后发出第二张，又被第二段缺口取消。两段缺口、两张订单，不变量要对准各自的那一段。
	cases := []struct {
		desc     string
		recorded bool
		latency  bool
		minutes  []int
		closes   []string
		inside   bool // 信号的可用时刻是否落在取消它的那段缺口区间之内
	}{
		{"historical-close，缺口前最后一根进入席位", false, false, []int{0, 1, 5, 6, 10},
			[]string{"100", "101", "101", "102", "102"}, true},
		{"recorded-receive，缺口前最后一根进入席位", true, false, []int{0, 1, 5, 6, 10},
			[]string{"100", "101", "101", "102", "102"}, true},
		{"带延迟，意向跨根存续后被缺口取消", false, true, []int{0, 1, 2, 6}, []string{"100", "101", "101", "101"}, false},
		{"recorded-receive 且带延迟", true, true, []int{0, 1, 2, 6}, []string{"100", "101", "101", "101"}, false},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			bars := barsAt(c.minutes, fx("100"))
			for i, cl := range c.closes {
				bars[i].Open, bars[i].High, bars[i].Low, bars[i].Close = fx(cl), fx(cl), fx(cl), fx(cl)
			}
			if c.recorded {
				for i := range bars {
					bars[i].AvailableAtMS = bars[i].CloseTimeMS + delay
					bars[i].ReceivedAtMS = bars[i].CloseTimeMS
				}
			}
			settings := smaSettings
			if c.latency {
				settings = strings.Replace(smaSettings, `"latency_ms": 0`, `"latency_ms": 200000`, 1)
			}
			to := c.minutes[len(c.minutes)-1] + 2
			meta := metaFor(goldenStart, goldenStart+int64(to)*60000)
			meta.GapPolicy = "sparse"
			gaps := dataset.Gaps(meta.FromMS, meta.ToMS, bars)
			meta.RowCount, meta.MissingCount = int64(len(bars)), 0
			for _, g := range gaps {
				meta.MissingCount += g.Minutes()
			}
			in := runInput(t, settings, meta, bars, nil)
			res := in.Result
			if len(res.Orders) == 0 || len(res.Fills) != 0 {
				t.Fatalf("准备数据有误：应有订单、没有成交: %+v", res.Orders)
			}
			for _, o := range res.Orders {
				if o.Reason != domain.ReasonGapCancelled {
					t.Fatalf("准备数据有误：订单应因缺口取消: %+v", o)
				}
				avail := signalAvailable(res.Signals, o.SignalID)
				// 成立的不变量：存在一段缺口，它之前最后一根 K 线的收盘时刻等于缺口起点，且那根的可用时刻不早于信号。
				mine := -1
				for gi, g := range in.Gaps {
					for _, b := range bars {
						if b.CloseTimeMS == g.StartMS && b.AvailableAtMS >= avail {
							mine = gi
						}
					}
					if mine >= 0 {
						break
					}
				}
				if mine < 0 {
					t.Fatalf("gap_cancelled 订单的信号可用时刻应不晚于某段缺口前最后一根 K 线的可用时刻: %d", avail)
				}
				if got := in.Gaps[mine].Contains(avail); got != c.inside {
					t.Errorf("准备数据有误或判断有误：可用时刻 %d 是否落在缺口内应为 %v", avail, c.inside)
				}
			}
		})
	}
}

func signalAvailable(signals []domain.Signal, id string) int64 {
	for _, s := range signals {
		if s.ID == id {
			return s.AvailableAtMS
		}
	}
	return -1
}

// 纵轴的覆盖性与紧凑性，与实现的取整方式无关：范围覆盖全部最高价、最低价与成交价，净值图含初始现金，
// 回撤图从 0 起；数据极值到纵轴边界的余量小于一个步长。取值覆盖带影线的 K 线与低于全部最低价的成交价。
func TestAxisCoverageAndTightness(t *testing.T) {
	wick := barsAt(seq(0, 5), fx("100"))
	wick[2] = domain.Candle{OpenTimeMS: minMS(2), CloseTimeMS: minMS(3), AvailableAtMS: minMS(3),
		Open: fx("100"), High: fx("130"), Low: fx("90"), Close: fx("110"), Volume: fx("10")}
	lowFill := []domain.Fill{{Source: "fixture", SignalID: "sell-1", Side: domain.SideSell, Qty: fx("1"), Price: fx("99"),
		Notional: fx("99"), Fee: fx("0.99"), ModeledFillTimeMS: minMS(2), RecordedAtMS: minMS(3), CashAfter: fx("1098.01")}}
	cases := []struct {
		desc   string
		bars   []domain.Candle
		fills  []domain.Fill
		wantLo string // 价格纵轴下界；空串表示只核对覆盖与紧凑
		wantHi string
	}{
		{"黄金外部信号运行", goldenBars(t), nil, "100.00", "120.00"},
		{"带影线的 K 线：覆盖最高价与最低价", wick, nil, "90.00", "130.00"},
		{"成交价低于全部最低价", barsAt(seq(0, 4), fx("100")), lowFill, "99.00", ""},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			meta := goldenMeta()
			var signals []domain.Signal
			if c.fills == nil {
				signals = goldenSignals(t)
				in := runInput(t, signalsSettings, meta, c.bars, signals)
				c.fills = in.Result.Fills
			} else {
				meta = metaFor(goldenStart, goldenStart+4*60000)
			}
			in := craftedInput(c.bars, meta, nil, nil, c.fills)
			// 回撤取非零值：夹具默认回撤恒为 0 时，「回撤纵轴从 0 起」这条断言没有检出力。
			for i := range c.bars {
				in.Result.Equity[i].Close = c.bars[i].Close
				in.Result.Equity[i].Drawdown = fx([]string{"0", "0.00221100", "0.00000180", "0", "0.00100000"}[i])
			}
			v, err := BuildView(in)
			if err != nil {
				t.Fatal(err)
			}
			lo, hi, step := axisOfChart(t, v.Charts[0])
			minLo, maxHi := c.bars[0].Low, c.bars[0].High
			for _, b := range c.bars {
				if b.Low < minLo {
					minLo = b.Low
				}
				if b.High > maxHi {
					maxHi = b.High
				}
			}
			for _, f := range c.fills {
				if f.Price < minLo {
					minLo = f.Price
				}
				if f.Price > maxHi {
					maxHi = f.Price
				}
			}
			assertAxis(t, "价格", lo, hi, step, ratOf(t, minLo.String()), ratOf(t, maxHi.String()))
			if c.wantLo != "" && lo.RatString() != ratOf(t, c.wantLo).RatString() {
				t.Errorf("价格纵轴下界应为 %s: %s", c.wantLo, lo.RatString())
			}
			if c.wantHi != "" && hi.RatString() != ratOf(t, c.wantHi).RatString() {
				t.Errorf("价格纵轴上界应为 %s: %s", c.wantHi, hi.RatString())
			}
			// 净值纵轴包含初始现金；回撤纵轴从 0 起。
			initial := ratOf(t, in.Result.Summary.InitialCash.String())
			eLo, eHi, eStep := axisOfChart(t, v.Charts[1])
			eMin, eMax := initial, initial
			for _, p := range in.Result.Equity {
				if e := ratOf(t, p.Equity.String()); e.Cmp(eMin) < 0 {
					eMin = e
				} else if e.Cmp(eMax) > 0 {
					eMax = e
				}
			}
			assertAxis(t, "净值", eLo, eHi, eStep, eMin, eMax)
			dLo, dHi, dStep := axisOfChart(t, v.Charts[2])
			if dLo.Sign() != 0 {
				t.Errorf("回撤纵轴应从 0 起: %s", dLo.RatString())
			}
			dMax := new(big.Rat)
			for _, p := range in.Result.Equity {
				if d := ratOf(t, p.Drawdown.String()); d.Cmp(dMax) > 0 {
					dMax = d
				}
			}
			assertAxis(t, "回撤", dLo, dHi, dStep, new(big.Rat), dMax)
		})
	}
}

// axisOfChart 从一张图的首两条与末一条刻度标签读出下界、上界与步长。
func axisOfChart(t *testing.T, ch Chart) (lo, hi, step *big.Rat) {
	t.Helper()
	if len(ch.Grids) < 1 {
		t.Fatalf("%s 图没有刻度", ch.Kind)
	}
	if len(ch.Grids) == 1 {
		// 范围为 0：只有一条刻度，上下界都是它，没有步长。
		return ratOf(t, ch.Grids[0].Label), ratOf(t, ch.Grids[0].Label), new(big.Rat)
	}
	return ratOf(t, ch.Grids[0].Label), ratOf(t, ch.Grids[len(ch.Grids)-1].Label),
		new(big.Rat).Sub(ratOf(t, ch.Grids[1].Label), ratOf(t, ch.Grids[0].Label))
}

// assertAxis 核对覆盖性与紧凑性：范围包住数据的极值，极值到边界的余量小于一个步长。
func assertAxis(t *testing.T, what string, lo, hi, step, min, max *big.Rat) {
	t.Helper()
	if lo.Cmp(min) > 0 || hi.Cmp(max) < 0 {
		t.Errorf("%s纵轴应覆盖数据极值 %s 至 %s: %s 至 %s", what, min.RatString(), max.RatString(), lo.RatString(), hi.RatString())
	}
	if step.Sign() == 0 {
		return
	}
	if margin := new(big.Rat).Sub(min, lo); margin.Cmp(step) >= 0 {
		t.Errorf("%s纵轴下界离数据最小值超过一个步长: 余量 %s，步长 %s", what, margin.RatString(), step.RatString())
	}
	if margin := new(big.Rat).Sub(hi, max); margin.Cmp(step) >= 0 {
		t.Errorf("%s纵轴上界离数据最大值超过一个步长: 余量 %s，步长 %s", what, margin.RatString(), step.RatString())
	}
}

// 只盈利的运行里净值纵轴仍包含初始现金，初始现金虚线不会被压到绘图区底边之外。
func TestEquityAxisIncludesInitialCash(t *testing.T) {
	in := craftedInput(barsAt(seq(0, 5), fx("100")), metaFor(goldenStart, goldenStart+5*60000), nil, nil, nil)
	for i := range in.Result.Equity {
		in.Result.Equity[i].Equity = fx("1100") + domain.Fixed(i)*100000000
	}
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi, _ := axisOfChart(t, v.Charts[1])
	if lo.Cmp(ratOf(t, "1000")) > 0 {
		t.Errorf("净值纵轴下界应不高于初始现金: %s", lo.RatString())
	}
	if hi.Cmp(ratOf(t, "1104")) < 0 {
		t.Errorf("净值纵轴上界应不低于最大净值: %s", hi.RatString())
	}
}

// 纵轴刻度的全域扫描：区间不小于 3 个定点单位时恰有 4 至 8 条，标签互不相同、范围包住数据、
// 小数位在 2 至 8 之间、像素随数值单调；更小的区间是退化情形，只有 2 至 3 条。
// 先把 1 至 300 个单位的每一种跨度穷举一遍（极窄区间全靠条数上界才不越界），再做随机扫描。
func TestAxisTickCountSweep(t *testing.T) {
	for span := int64(1); span <= 300; span++ {
		for _, lo := range []int64{0, 1, 7, 12345, 999999999, 9223372036000000000} {
			a := newAxis(domain.Fixed(lo), domain.Fixed(lo+span), 50, 200)
			if n := len(a.grids); span >= 3 && (n < 4 || n > 8) {
				t.Fatalf("跨度 %d 个单位、下界 %d 时应有 4 至 8 条刻度，得到 %d: %+v", span, lo, n, a.grids)
			} else if span < 3 && (n < 2 || n > 3) {
				t.Fatalf("退化跨度 %d、下界 %d 时应有 2 至 3 条刻度，得到 %d", span, lo, n)
			}
		}
	}
	rng := rand.New(rand.NewSource(20261126))
	for k := 0; k < 4000; k++ {
		span := 1 + rng.Int63n(3) // 1 至 3 个单位：退化
		if k%2 == 1 {
			span = 4 + rng.Int63n(9_000_000_000_000_000)
		}
		lo := rng.Int63n(4_000_000_000_000_000_000)
		hi := lo + span
		a := newAxis(domain.Fixed(lo), domain.Fixed(hi), 50, 200)
		n := len(a.grids)
		if span >= 3 && (n < 4 || n > 8) {
			t.Fatalf("区间 %d 个单位时应有 4 至 8 条刻度，得到 %d: lo=%d", span, n, lo)
		}
		if span < 3 && (n < 2 || n > 3) {
			t.Fatalf("退化区间 %d 个单位时应有 2 至 3 条刻度，得到 %d", span, n)
		}
		seen := map[string]bool{}
		prevY := 1000
		for i, g := range a.grids {
			if seen[g.Label] {
				t.Fatalf("刻度标签重复: %s", g.Label)
			}
			seen[g.Label] = true
			if d := len(g.Label) - strings.Index(g.Label, ".") - 1; d < 2 || d > 8 {
				t.Fatalf("小数位应在 2 至 8 之间: %s", g.Label)
			}
			if i > 0 && g.Y >= prevY {
				t.Fatalf("刻度像素应随数值增大而减小: %+v", a.grids)
			}
			if g.Y < 50 || g.Y > 250 {
				t.Fatalf("刻度像素应在绘图区内: %+v", g)
			}
			prevY = g.Y
		}
		if a.lo.Cmp(big.NewInt(lo)) > 0 || a.hi.Cmp(big.NewInt(hi)) < 0 {
			t.Fatalf("纵轴范围应包住数据")
		}
		if a.y(a.lo) != 250 || a.y(a.hi) != 50 {
			t.Fatalf("下界应落在底边、上界落在顶边")
		}
	}
}

// 像素换算的舍入方向：恰好半像素时向上取整（离绘图区底边更远一格）。
func TestAxisRoundsHalfUp(t *testing.T) {
	a := newAxis(0, 8, 0, 100) // 刻度 0、2、4、6、8，每个单位 12.5 像素
	if got := a.y(big.NewInt(1)); got != 87 {
		t.Errorf("12.5 像素应进成 13，离底边 100 远一格: %d", got)
	}
	if got := a.y(big.NewInt(3)); got != 62 {
		t.Errorf("37.5 像素应进成 38: %d", got)
	}
	if a.y(big.NewInt(2)) != 75 || a.y(big.NewInt(8)) != 0 {
		t.Errorf("整数像素不应偏移: %d %d", a.y(big.NewInt(2)), a.y(big.NewInt(8)))
	}
}

// 左边距按最宽的纵轴标签留出：大额运行的 16 字符标签不会被裁掉，三张图共用同一个左边距。
func TestLeftMarginFitsWidestLabel(t *testing.T) {
	// 初始现金取定点上限：成交后净值的 8 位小数都有效，纵轴标签长 16 个字符。
	settings := strings.Replace(smaSettings, `"1000.00000000"`, `"92233720368.54775807"`, 1)
	v, err := BuildView(runInput(t, settings, goldenMeta(), goldenBars(t), nil))
	if err != nil {
		t.Fatal(err)
	}
	widest := 0
	for _, g := range v.Charts[1].Grids {
		if len(g.Label) > widest {
			widest = len(g.Label)
		}
	}
	if widest < 15 {
		t.Fatalf("准备数据有误：大额运行的净值纵轴标签应很长，得到 %d 个字符", widest)
	}
	for _, ch := range v.Charts {
		if ch.PlotX != v.Charts[0].PlotX || ch.PlotX < widest*62/10+14 || ch.LabelX != ch.PlotX-6 {
			t.Errorf("%s 图的左边距应容纳最宽标签: PlotX=%d 需要 %d", ch.Kind, ch.PlotX, widest*62/10+14)
		}
	}
	// 黄金运行的标签短，左边距仍是默认值。
	v, err = BuildView(goldenInput(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if v.Charts[0].PlotX != leftMargin {
		t.Errorf("标签短时左边距应为默认值: %d", v.Charts[0].PlotX)
	}
}

// 成交点的纵坐标取自它自己的成交价，不随被跳过的成交错位；模拟时刻不是任何一根 K 线开盘的成交不上图。
func TestFillMarkerYUsesOwnPrice(t *testing.T) {
	bars := barsAt(seq(0, 5), fx("100"))
	meta := metaFor(goldenStart, goldenStart+5*60000)
	one := []domain.Fill{{Source: "fixture", SignalID: "a", Side: domain.SideBuy, Qty: fx("1"), Price: fx("101"),
		Notional: fx("101"), Fee: fx("1"), ModeledFillTimeMS: minMS(2), RecordedAtMS: minMS(3)}}
	two := []domain.Fill{{Source: "fixture", SignalID: "orphan", Side: domain.SideBuy, Qty: fx("1"), Price: fx("50"),
		Notional: fx("50"), Fee: fx("1"), ModeledFillTimeMS: minMS(2) + 7, RecordedAtMS: minMS(3)}}
	two = append(two, one...)
	a, _ := buildCharts(craftedInput(bars, meta, nil, nil, one))
	b, _ := buildCharts(craftedInput(bars, meta, nil, nil, two))
	var ya, yb int
	na, nb := 0, 0
	for _, m := range a[0].Markers {
		if m.Kind == "fill" {
			ya, na = m.Y, na+1
		}
	}
	for _, m := range b[0].Markers {
		if m.Kind == "fill" {
			if m.ID == "orphan" {
				t.Errorf("模拟时刻不是任何一根 K 线开盘的成交不上图")
			}
			yb, nb = m.Y, nb+1
		}
	}
	if na != 1 || nb != 1 {
		t.Fatalf("应各有一个成交点: %d %d", na, nb)
	}
	// 成交点落在它自己成交价的纵坐标上，按各自报告里的纵轴刻度重算（不依赖实现的取整方式）。
	if want := yOnAxis(t, a[0], fx("101")); ya != want {
		t.Errorf("成交点应画在成交价的纵坐标上: %d != %d", ya, want)
	}
	if want := yOnAxis(t, b[0], fx("101")); yb != want {
		t.Errorf("有被跳过的成交时，成交点仍应画在成交价的纵坐标上: %d != %d", yb, want)
	}
}

// 槽位宽度的切换点随缺口段数前移：一条缺口时上限在 7 根与 8 根之间切换。
func TestXMapSlotFormulaWithGap(t *testing.T) {
	for _, c := range []struct {
		n, slot int
	}{{7, 120}, {8, 117}} {
		gaps := []dataset.Gap{{StartMS: goldenStart + 60000, EndMS: goldenStart + 120000}}
		m := newXMap(gaps, flatBars(c.n, goldenStart, fx("100")), leftMargin)
		if m.slotW != c.slot {
			t.Errorf("一条缺口、%d 根：槽位应为 %d，得到 %d", c.n, c.slot, m.slotW)
		}
	}
}

// 悬浮说明与账本值逐字一致：成交点的两个时刻与四项金额、净值列的五个数、K 线的开高低收与量；
// 细刻度与逐根悬浮列都带非空的悬浮说明；悬浮列画在最后，压在折线与点之上。
func TestHoverTextsMatchLedger(t *testing.T) {
	in := goldenInput(t, false)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	price, equity := v.Charts[0], v.Charts[1]
	var fill *Marker
	for k := range price.Markers {
		if price.Markers[k].Kind == "fill" && price.Markers[k].Side == domain.SideBuy {
			fill = &price.Markers[k]
		}
	}
	if fill == nil {
		t.Fatal("缺少买入成交点")
	}
	wantFill := "成交 fixture/buy-1 买入（buy）\n数量 1.00000000 BTC\n价格 111.10000000 USDT\n名义额 111.10000000 USDT\n" +
		"手续费 1.11100000 USDT\n模拟 2025-01-01T00:02:00Z\n记录 2025-01-01T00:03:00Z"
	if fill.Title != wantFill {
		t.Errorf("成交点悬浮不符:\n got %q\nwant %q", fill.Title, wantFill)
	}
	wantCandle := "K 线开盘 2025-01-01T00:01:00Z\n开 100.00000000 高 101.00000000 低 100.00000000 收 101.00000000\n量 10.00000000 BTC"
	if price.Candles[1].Title != wantCandle {
		t.Errorf("K 线悬浮不符:\n got %q\nwant %q", price.Candles[1].Title, wantCandle)
	}
	wantColumn := "K 线开盘 2025-01-01T00:02:00Z\n净值 997.78900000 USDT\n峰值 1000.00000000 USDT\n回撤 0.00221100（0.221100%）\n" +
		"现金 887.78900000 USDT\n持仓 1.00000000 BTC"
	if equity.Columns[2].Title != wantColumn {
		t.Errorf("净值列悬浮不符:\n got %q\nwant %q", equity.Columns[2].Title, wantColumn)
	}
	for _, ch := range v.Charts {
		for _, c := range ch.Columns {
			if c.Title == "" {
				t.Errorf("%s 图的悬浮列应有说明", ch.Kind)
			}
		}
	}
	// 细刻度带：每个刻度都有非空的悬浮说明。
	var many []domain.Signal
	for i := 0; i < 201; i++ {
		many = append(many, domain.Signal{Source: "fixture", ID: strconv.Itoa(i), EventTimeMS: minMS(i % 5), AvailableAtMS: minMS(i % 5),
			Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
	}
	charts, _ := buildCharts(craftedInput(goldenBars(t), goldenMeta(), many, nil, nil))
	for _, mk := range charts[0].Markers {
		if !mk.Thin || mk.Title == "" {
			t.Errorf("细刻度应带悬浮说明: Thin=%v %q", mk.Thin, mk.Title)
		}
	}
	// 悬浮列画在折线之后（之上）：折线正上方也能悬浮。
	html := string(mustRender(t, v))
	svg := html[strings.Index(html, `id="chart-equity"`):]
	svg = svg[:strings.Index(svg, "</svg>")]
	if strings.LastIndex(svg, `<polyline`) > strings.LastIndex(svg, `class="hover"`) {
		t.Errorf("净值图的悬浮列应画在折线之后（之上）")
	}
	// 带自身悬浮说明的标记画在悬浮列之上：回撤图里最大回撤点的悬浮仍是「最大回撤 …」，不被列汇总盖住。
	svg = html[strings.Index(html, `id="chart-drawdown"`):]
	svg = svg[:strings.Index(svg, "</svg>")]
	if k := strings.Index(svg, `class="maxdd"`); k < 0 || k < strings.LastIndex(svg, `class="hover"`) ||
		!strings.Contains(svg[k:], "<title>最大回撤 0.00236954（0.236954%）") {
		t.Errorf("最大回撤点应画在悬浮列之上并保留自己的悬浮说明")
	}
	// 价格图里的信号点与成交点同理。
	svg = html[strings.Index(html, `id="chart-price"`):]
	svg = svg[:strings.Index(svg, "</svg>")]
	if k := strings.Index(svg, `class="fill-buy"`); k < 0 || !strings.Contains(svg[k:], "<title>成交 fixture/buy-1 买入（buy）") {
		t.Errorf("成交点应保留自己的悬浮说明")
	}
	if strings.Contains(html, "<!--") {
		t.Errorf("输出里不应有注释")
	}
}

// 版面里与计数有关的文案要能区分段数与根数、区间外与重复、各根数：
// 两段不等长的缺口、一条区间外、两条重复、两根零成交量的 K 线。
func TestCountsInLayoutAreDiscriminating(t *testing.T) {
	// K 线在分钟 0、1、4、6：缺口 [2,4) 缺 2 根、[5,6) 缺 1 根，窗口 [0,7)。
	bars := barsAt([]int{0, 1, 4, 6}, fx("100"))
	bars[1].Volume, bars[3].Volume = 0, 0
	meta := metaFor(goldenStart, goldenStart+7*60000)
	meta.GapPolicy, meta.RowCount, meta.MissingCount = "sparse", 4, 3
	signals := []domain.Signal{
		{Source: "fixture", ID: "a", EventTimeMS: minMS(0), AvailableAtMS: minMS(0), Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked},
		{Source: "fixture", ID: "a", EventTimeMS: minMS(0), AvailableAtMS: minMS(0), Target: fx("2"), Result: domain.ResultDuplicate},
		{Source: "fixture", ID: "a", EventTimeMS: minMS(0), AvailableAtMS: minMS(0), Target: fx("3"), Result: domain.ResultDuplicate},
		{Source: "fixture", ID: "out", EventTimeMS: minMS(9), AvailableAtMS: minMS(9), Target: fx("1"), Result: domain.ResultOutsideWindow},
	}
	in := craftedInput(bars, meta, signals, nil, nil)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(v.Anomalies, "\n")
	if !strings.Contains(joined, "缺口 2 段、共 3 根") {
		t.Errorf("异常提示行的缺口段数与根数不符: %q", joined)
	}
	notes := strings.Join(v.ChartNotes, "\n")
	if !strings.Contains(notes, "另有 1 条区间外、2 条重复信号未画出") {
		t.Errorf("图注的区间外与重复计数不符: %q", notes)
	}
	quality := map[string]string{}
	for _, r := range v.Quality.Rows {
		quality[r.Label] = r.Value
	}
	for label, want := range map[string]string{
		"缺口": "2 段，共 3 根", "零成交量的根数": "2", "已处理根数": "4", "数据集根数": "4", "槽位数": "7",
		"信号结果计数": "已接受（accepted） 0、未变化（unchanged） 0、重复（duplicate） 2、已拒绝（rejected） 0、已忽略（ignored） 1、区间外（outside_window） 1、缺口跳过（gap_skipped） 0",
	} {
		if quality[label] != want {
			t.Errorf("数据质量块的「%s」应为 %q: %q", label, want, quality[label])
		}
	}
	if v.Quality.GapCount != 2 || v.Quality.GapTotal != 3 || len(v.Quality.GapRows) != 2 ||
		v.Quality.GapRows[0].Minutes != "2" || v.Quality.GapRows[1].Minutes != "1" ||
		v.Quality.GapRows[0].Start != "2025-01-01T00:02:00Z" || v.Quality.GapRows[0].End != "2025-01-01T00:04:00Z" {
		t.Errorf("缺口明细不符: %+v", v.Quality)
	}
}

// yOnAxis 按一张图自己的首末刻度标签算某个值的像素位置：下界在首条刻度线、上界在末条刻度线，四舍五入。
func yOnAxis(t *testing.T, ch Chart, v domain.Fixed) int {
	t.Helper()
	lo, hi := ratOf(t, ch.Grids[0].Label), ratOf(t, ch.Grids[len(ch.Grids)-1].Label)
	yLo, yHi := ch.Grids[0].Y, ch.Grids[len(ch.Grids)-1].Y
	if hi.Cmp(lo) == 0 {
		// 上下界相除是零：明确报出来，不让辅助函数自己 panic。
		t.Fatalf("纵轴上下界相等（%s），无法定位 %s", lo.String(), v)
	}
	frac := new(big.Rat).Quo(new(big.Rat).Sub(ratOf(t, v.String()), lo), new(big.Rat).Sub(hi, lo))
	pixels := new(big.Rat).Mul(frac, big.NewRat(int64(yLo-yHi), 1))
	pixels.Add(pixels, big.NewRat(1, 2))
	return yLo - int(new(big.Int).Quo(pixels.Num(), pixels.Denom()).Int64())
}

func ratOf(t *testing.T, s string) *big.Rat {
	t.Helper()
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("解析 %q", s)
	}
	return v
}

// 抽样后折线上的每个顶点都落在某一根 K 线的槽位中心：抽样不重排横坐标，被保留的点仍在它自己的位置。
func TestSampledVerticesSitOnSlotCenters(t *testing.T) {
	n := 44640
	bars := sawBars(n, goldenStart, fx("100"), fx("1"))
	in := runInput(t, smaSettings, metaFor(goldenStart, goldenStart+int64(n)*60000), bars, nil)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Charts[1].Sampled || v.Charts[1].Kept >= n {
		t.Fatal("应处于抽样模式且确实丢掉一些根")
	}
	xm := newXMap(in.Gaps, bars, v.Charts[1].PlotX)
	centers := map[int]bool{}
	for i := range bars {
		centers[xm.center(i)] = true
	}
	vertices := 0
	for _, ch := range v.Charts {
		for _, seg := range append(append([]Seg{}, ch.Lines...), ch.Steps...) {
			for _, p := range pointsOf(seg.Points) {
				vertices++
				if !centers[p] {
					t.Fatalf("%s 图的折线上有不在任何槽位中心的横坐标 %d", ch.Kind, p)
				}
			}
		}
	}
	if vertices < v.Charts[1].Kept {
		t.Errorf("折线应经过全部保留点: 顶点 %d，保留 %d", vertices, v.Charts[1].Kept)
	}
	// 首根与末根都在折线上。
	for _, want := range []int{xm.center(0), xm.center(n - 1)} {
		found := false
		for _, seg := range v.Charts[1].Lines {
			for _, x := range pointsOf(seg.Points) {
				found = found || x == want
			}
		}
		if !found {
			t.Errorf("净值折线应经过横坐标 %d", want)
		}
	}
}

// pointsOf 取出「x,y x,y …」里的全部横坐标。
func pointsOf(s string) []int {
	var xs []int
	for _, p := range strings.Fields(s) {
		x, _, _ := strings.Cut(p, ",")
		n, err := strconv.Atoi(x)
		if err != nil {
			panic("折线点的横坐标不是整数: " + p)
		}
		xs = append(xs, n)
	}
	return xs
}

// 可用时刻恰等于区间终点的信号：有尾段色带时落在尾段色带中心（区间终点属于尾段缺口），
// 没有尾段色带时才贴在最后一个槽位的右边缘。
func TestSignalAtWindowEnd(t *testing.T) {
	// K 线在分钟 0、1，窗口 [0,4)：尾段缺口 [2,4)。at-to 的可用时刻等于区间终点，inside 落在尾段缺口内部。
	tail := []domain.Signal{
		{Source: "fixture", ID: "inside", EventTimeMS: goldenStart + 150000, AvailableAtMS: goldenStart + 150000, Target: fx("1"), Result: domain.ResultGapSkipped},
		{Source: "fixture", ID: "at-to", EventTimeMS: goldenStart + 240000, AvailableAtMS: goldenStart + 240000, Target: fx("1"), Result: domain.ResultGapSkipped},
	}
	in := craftedInput(barsAt([]int{0, 1}, fx("100")), metaFor(goldenStart, goldenStart+4*60000), tail, nil, nil)
	in.Meta.GapPolicy = "sparse"
	charts, _ := buildCharts(in)
	price := charts[0]
	if len(price.Bands) != 1 {
		t.Fatalf("应有一条尾段色带: %+v", price.Bands)
	}
	bandX := price.Bands[0].X + bandWidth/2
	for _, m := range price.Markers {
		if m.Pos != posGap || m.X != bandX {
			t.Errorf("可用时刻等于区间终点的信号应落在尾段色带中心: %s pos=%s x=%d（色带中心 %d）", m.ID, m.Pos, m.X, bandX)
		}
	}
	// 引擎确实把这样的信号记为 gap_skipped：用真实引擎复核。
	meta := metaFor(goldenStart, goldenStart+4*60000)
	meta.GapPolicy, meta.RowCount, meta.MissingCount = "sparse", 2, 2
	run := runInput(t, signalsSettings, meta, barsAt([]int{0, 1}, fx("100")), tail)
	if s := run.Result.Signals[0]; s.Result != domain.ResultGapSkipped {
		t.Fatalf("引擎应把可用时刻等于区间终点的信号记为 gap_skipped: %+v", s)
	}
	if len(run.Result.Signals) != 2 {
		t.Fatalf("准备数据有误：两条信号都应写出: %+v", run.Result.Signals)
	}
	for _, s := range run.Result.Signals {
		if s.Result != domain.ResultGapSkipped {
			t.Errorf("引擎应把尾段缺口内与恰在区间终点的信号都记为 gap_skipped: %+v", s)
		}
		if !inAnyGapOrTailEnd(run.Gaps, s.AvailableAtMS, meta.ToMS) {
			t.Errorf("gap_skipped 信号的可用时刻应落在某段缺口区间内，或等于尾段缺口的终点: %+v", s)
		}
	}
	if atTo := signalAvailable(run.Result.Signals, "at-to"); atTo != meta.ToMS {
		t.Errorf("准备数据有误：at-to 的可用时刻应恰等于区间终点: %d", atTo)
	}

	// 没有尾段色带：贴在最后一个槽位的右边缘。
	bars := barsAt([]int{0, 1, 2}, fx("100"))
	edge := []domain.Signal{{Source: "fixture", ID: "at-to", EventTimeMS: goldenStart + 180000, AvailableAtMS: goldenStart + 180000,
		Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked}}
	charts, _ = buildCharts(craftedInput(bars, metaFor(goldenStart, goldenStart+3*60000), edge, nil, nil))
	xm := newXMap(nil, bars, leftMargin)
	if m := charts[0].Markers[0]; m.Pos != posEdge || m.X != xm.rightEdge() || len(charts[0].Bands) != 0 {
		t.Errorf("没有尾段色带时应贴在最后一个槽位的右边缘: %+v", m)
	}

	// 只有中段缺口、没有尾段缺口：区间终点不属于任何一段缺口，贴右边缘，不落进中段色带。
	midGap := []domain.Signal{{Source: "fixture", ID: "at-to", EventTimeMS: goldenStart + 300000, AvailableAtMS: goldenStart + 300000,
		Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked}}
	barsMid := barsAt([]int{0, 1, 3, 4}, fx("100"))
	charts, _ = buildCharts(craftedInput(barsMid, metaFor(goldenStart, goldenStart+5*60000), midGap, nil, nil))
	xm = newXMap(dataset.Gaps(goldenStart, goldenStart+5*60000, barsMid), barsMid, leftMargin)
	if len(charts[0].Bands) != 1 {
		t.Fatalf("准备数据有误：应只有一条中段色带: %+v", charts[0].Bands)
	}
	if m := charts[0].Markers[0]; m.Pos != posEdge || m.X != xm.rightEdge() || m.X == xm.bandCenter(0) {
		t.Errorf("没有尾段色带时，区间终点的信号应贴右边缘而不是落进中段色带: %+v（右边缘 %d，中段色带中心 %d）",
			m, xm.rightEdge(), xm.bandCenter(0))
	}
	// 首段与尾段都有缺口：落在尾段色带中心，不是首段色带。
	atEndOfThree := []domain.Signal{{Source: "fixture", ID: "at-to", EventTimeMS: goldenStart + 180000, AvailableAtMS: goldenStart + 180000,
		Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked}}
	barsHT := barsAt([]int{1}, fx("100"))
	charts, _ = buildCharts(craftedInput(barsHT, metaFor(goldenStart, goldenStart+3*60000), atEndOfThree, nil, nil))
	xm = newXMap(dataset.Gaps(goldenStart, goldenStart+3*60000, barsHT), barsHT, leftMargin)
	if len(charts[0].Bands) != 2 {
		t.Fatalf("准备数据有误：应有首段与尾段两条色带: %+v", charts[0].Bands)
	}
	if m := charts[0].Markers[0]; m.Pos != posGap || m.X != xm.bandCenter(1) || m.X == xm.bandCenter(0) {
		t.Errorf("区间终点的信号应落在尾段色带中心而不是首段色带: %+v（首段中心 %d，尾段中心 %d）",
			m, xm.bandCenter(0), xm.bandCenter(1))
	}
}

// inAnyGapOrTailEnd 报告 t 是否落在某段缺口区间内，或等于尾段缺口的终点（终点属于尾段缺口）。
func inAnyGapOrTailEnd(gaps []dataset.Gap, t, winTo int64) bool {
	for _, g := range gaps {
		if g.Contains(t) || (g.EndMS == winTo && t == winTo) {
			return true
		}
	}
	return false
}

// 报告侧的峰值跨缺口不重置：持仓创新高后遇到缺口，缺口后净值回落，阶梯线仍停在缺口前的峰值，
// 回撤也按那个峰值算。否则阶梯线与回撤列会自相矛盾。
func TestPeakNotResetAcrossGap(t *testing.T) {
	// K 线在分钟 0、1、2、10；00:00 可用目标 0.01 的买入在分钟 1 成交；分钟 2 收 110 创新高；缺口后分钟 10 收 100。
	bars := barsAt([]int{0, 1, 2, 10}, fx("100"))
	bars[2].Open, bars[2].High, bars[2].Low, bars[2].Close = fx("110"), fx("110"), fx("110"), fx("110")
	meta := metaFor(goldenStart, goldenStart+11*60000)
	meta.GapPolicy, meta.RowCount, meta.MissingCount = "sparse", 4, 7
	buy := []domain.Signal{{Source: "fixture", ID: "buy-1", EventTimeMS: minMS(0), AvailableAtMS: minMS(0), Target: fx("0.01")}}
	in := runInput(t, signalsSettings, meta, bars, buy)
	res := in.Result
	if len(res.Fills) != 1 || len(in.Gaps) != 1 {
		t.Fatalf("准备数据有误: %+v %+v", res.Fills, in.Gaps)
	}
	eq := res.Equity
	if !(eq[2].Equity > eq[1].Equity && eq[2].Equity > res.Summary.InitialCash && eq[3].Equity < eq[2].Equity) {
		t.Fatalf("准备数据有误：应在缺口前创新高、缺口后回落: %+v", eq)
	}
	peaks := peaksOf(res)
	if peaks[3] != peaks[2] || peaks[2] != eq[2].Equity {
		t.Fatalf("峰值不应在缺口处重置: %+v", peaks)
	}
	// 用峰值重算回撤列：缺口后那一行确有回撤，且与 CSV 一致。
	diff, _ := domain.Sub(peaks[3], eq[3].Equity)
	want, _ := domain.RatioRound(diff, peaks[3])
	if eq[3].Drawdown != want || eq[3].Drawdown == 0 {
		t.Errorf("缺口后的回撤应按缺口前的峰值计算: %s != %s", eq[3].Drawdown, want)
	}
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	equity := v.Charts[1]
	// 缺口后的那一根是单点段：净值画成点，峰值也画成点，两个点不重合（峰值高于净值）。
	if len(equity.Steps) != 1 || len(equity.Lines) != 1 {
		t.Fatalf("阶梯线与净值线应在缺口处断开: %d %d", len(equity.Steps), len(equity.Lines))
	}
	first := pointsOf2(equity.Steps[0].Points)
	peakY := first[len(first)-1][1]
	xm := newXMap(in.Gaps, in.Bars, equity.PlotX)
	lastX := xm.center(3)
	var peakDot, equityDot *Dot
	for k := range equity.Dots {
		d := equity.Dots[k]
		if d.X != lastX {
			continue
		}
		if d.Class == "d-step" {
			peakDot = &equity.Dots[k]
		} else if d.Class == "d-equity" {
			equityDot = &equity.Dots[k]
		}
	}
	if peakDot == nil || equityDot == nil {
		t.Fatalf("缺口后的单点段应画出净值点与峰值点: %+v", equity.Dots)
	}
	if peakDot.Y != peakY || peakDot.Y == equityDot.Y {
		t.Errorf("缺口后的峰值点应停在缺口前的峰值且高于净值点: 峰值点 %+v 净值点 %+v 阶梯线末尾 %d", peakDot, equityDot, peakY)
	}
}

// pointsOf2 解析「x,y x,y …」。
func pointsOf2(s string) [][2]int {
	var out [][2]int
	for _, p := range strings.Fields(s) {
		x, y, _ := strings.Cut(p, ",")
		xi, _ := strconv.Atoi(x)
		yi, _ := strconv.Atoi(y)
		out = append(out, [2]int{xi, yi})
	}
	return out
}

// 最高价与最低价所在的根单独作为锚点：它们不是净值或收盘价的极值，只靠「保留最高价与最低价」才保得住。
func TestHighLowAnchorsKept(t *testing.T) {
	const n = 44640
	bars := flatBars(n, goldenStart, fx("100"))
	hiAt, loAt := 45*100+10, 45*300+20
	bars[hiAt].High = fx("150")
	bars[loAt].Low = fx("50")
	in := craftedInput(bars, metaFor(goldenStart, goldenStart+n*60000), nil, nil, nil)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	equity := v.Charts[1]
	if !equity.Sampled || len(equity.Columns) == 0 {
		t.Fatalf("应处于抽样模式且保留点不超过 4000: 保留 %d", equity.Kept)
	}
	cols := map[int64]bool{}
	for _, c := range equity.Columns {
		cols[c.Bar] = true
	}
	for _, i := range []int{hiAt, loAt} {
		if i%45 == 0 || i%45 == 44 {
			t.Fatalf("准备数据有误：极值根应在桶的内部")
		}
		if !cols[bars[i].OpenTimeMS] {
			t.Errorf("最高价或最低价所在的第 %d 根应保留", i)
		}
	}
	// 价格纵轴覆盖这两个极值。
	lo, hi, _ := axisOfChart(t, v.Charts[0])
	if lo.Cmp(ratOf(t, "50")) > 0 || hi.Cmp(ratOf(t, "150")) < 0 {
		t.Errorf("价格纵轴应覆盖最高价与最低价: %s 至 %s", lo.RatString(), hi.RatString())
	}
	// 最大回撤点带它所在那根的时刻。
	maxdd := goldenInput(t, false)
	maxdd.Result.Signals = nil
	v, err = BuildView(maxdd)
	if err != nil {
		t.Fatal(err)
	}
	dd := v.Charts[2]
	if len(dd.Markers) != 1 || dd.Markers[0].T != strconv.FormatInt(goldenStart+240000, 10) ||
		!strings.Contains(dd.Markers[0].Title, "最大回撤 0.00236954（0.236954%）") ||
		!strings.Contains(dd.Markers[0].Title, "2025-01-01T00:04:00Z") {
		t.Errorf("最大回撤点应在 00:04 那根并带时刻与数值: %+v", dd.Markers)
	}
	// 信号点悬浮逐字：来源与 id、目标、结果、事件时刻与可用时刻。
	v, err = BuildView(goldenInput(t, false))
	if err != nil {
		t.Fatal(err)
	}
	want := "信号 fixture/buy-1\n目标 1.00000000 BTC\n已接受（accepted）\n事件 2025-01-01T00:01:00Z\n可用 2025-01-01T00:01:00Z"
	if m := v.Charts[0].Markers[0]; m.Title != want {
		t.Errorf("信号点悬浮不符:\n got %q\nwant %q", m.Title, want)
	}
}

// 事件时刻与可用时刻不同的信号：悬浮里两个时刻各写各的，不互相顶替。
func TestSignalHoverShowsBothTimes(t *testing.T) {
	late := []domain.Signal{{Source: "fixture", ID: "late", EventTimeMS: minMS(0) + 30000, AvailableAtMS: minMS(1),
		Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked}}
	charts, _ := buildCharts(craftedInput(goldenBars(t), goldenMeta(), late, nil, nil))
	want := "信号 fixture/late\n目标 1.00000000 BTC\n已忽略（ignored）\n原因 席位已被占用（pending_locked）\n" +
		"事件 2025-01-01T00:00:30Z\n可用 2025-01-01T00:01:00Z"
	if got := charts[0].Markers[0].Title; got != want {
		t.Errorf("信号点悬浮不符:\n got %q\nwant %q", got, want)
	}
	// 成交点的模拟时刻与记录时刻也不同：各写各的。
	fills := []domain.Fill{{Source: "fixture", SignalID: "f", Side: domain.SideSell, Qty: fx("1"), Price: fx("99.5"),
		Notional: fx("99.5"), Fee: fx("0.995"), ModeledFillTimeMS: minMS(2), RecordedAtMS: minMS(3), CashAfter: fx("1098.5")}}
	charts, _ = buildCharts(craftedInput(goldenBars(t), goldenMeta(), nil, nil, fills))
	wantFill := "成交 fixture/f 卖出（sell）\n数量 1.00000000 BTC\n价格 99.50000000 USDT\n名义额 99.50000000 USDT\n" +
		"手续费 0.99500000 USDT\n模拟 2025-01-01T00:02:00Z\n记录 2025-01-01T00:03:00Z"
	if got := charts[0].Markers[len(charts[0].Markers)-1].Title; got != wantFill {
		t.Errorf("成交点悬浮不符:\n got %q\nwant %q", got, wantFill)
	}
	// 渲染出来后，每个可悬浮的元素都带着非空的 <title>：逐根悬浮列与细刻度都不例外。
	var many []domain.Signal
	for i := 0; i < 201; i++ {
		many = append(many, domain.Signal{Source: "fixture", ID: strconv.Itoa(i), EventTimeMS: minMS(i % 5), AvailableAtMS: minMS(i % 5),
			Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
	}
	in := goldenInput(t, false)
	in.Result.Signals = append(in.Result.Signals, many...)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	assertEveryHoverableHasTitle(t, string(mustRender(t, v)))
}

// assertEveryHoverableHasTitle 断言输出里每个悬浮列与每个细刻度后面紧跟一个非空的 <title>。
func assertEveryHoverableHasTitle(t *testing.T, html string) {
	t.Helper()
	for _, re := range []string{`<rect class="hover"[^>]*>(<title>[^<]+</title>)?</rect>`,
		`<rect class="[^"]* tick"[^>]*>(<title>[^<]+</title>)?</rect>`} {
		found := regexp.MustCompile(re).FindAllStringSubmatch(html, -1)
		if len(found) == 0 {
			t.Fatalf("输出里应有可悬浮的元素: %s", re)
		}
		for _, m := range found {
			if m[1] == "" {
				t.Errorf("可悬浮的元素缺少悬浮说明: %s", m[0][:min(len(m[0]), 160)])
			}
		}
	}
}

// 口径说明里两句曾与设计书第 5 节不一致的文字：手续费的取整精度、成交发生在哪一根 K 线上。
func TestMethodNotesWording(t *testing.T) {
	for _, sma := range []bool{false, true} {
		v, err := BuildView(goldenInput(t, sma))
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(v.Method, "\n")
		for _, w := range []string{"后向上取到 8 位小数。", "第一根有正成交量的 K 线上以开盘价模拟成交", "计一次零量跳过",
			"同一时间只有一个待执行的意向", "槽位数是区间内的分钟数"} {
			if !strings.Contains(joined, w) {
				t.Errorf("口径说明应含 %q:\n%s", w, joined)
			}
		}
		for _, bad := range []string{"后向上取整。", "第一根 K 线上以开盘价模拟成交"} {
			if strings.Contains(joined, bad) {
				t.Errorf("口径说明不应再含 %q", bad)
			}
		}
	}
}
