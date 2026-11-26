package report

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// wantSampled 是抽样规格的独立实现，用来与 Sample 的输出逐点比对：
// 桶宽为「根数除以 1000 向上取整」，在每个连续段内分桶，每桶保留首末根与三条序列各自的
// 最小值、最大值所在的根（并列取最早），再并入锚点。
func wantSampled(bars []domain.Candle, s series, anchors []int) map[int]bool {
	n := len(bars)
	kept := map[int]bool{}
	if n <= sampleThreshold {
		for i := 0; i < n; i++ {
			kept[i] = true
		}
		return kept
	}
	w := (n + sampleBuckets - 1) / sampleBuckets
	for _, sg := range segmentsOf(bars) {
		for b := sg.start; b < sg.end; b += w {
			e := b + w
			if e > sg.end {
				e = sg.end
			}
			kept[b], kept[e-1] = true, true
			for _, vals := range [][]domain.Fixed{s.close, s.equity, s.drawdown} {
				lo, hi := b, b
				for i := b; i < e; i++ {
					if vals[i] < vals[lo] {
						lo = i
					}
					if vals[i] > vals[hi] {
						hi = i
					}
				}
				kept[lo], kept[hi] = true, true
			}
		}
	}
	for _, a := range anchors {
		kept[a] = true
	}
	return kept
}

// testSeries 由 K 线造出三条起伏的序列：收盘价取 K 线收盘，净值与回撤按根序号周期变化。
func testSeries(bars []domain.Candle) series {
	n := len(bars)
	s := series{close: make([]domain.Fixed, n), equity: make([]domain.Fixed, n), drawdown: make([]domain.Fixed, n)}
	for i := range bars {
		s.close[i] = bars[i].Close
		s.equity[i] = fx("1000") + domain.Fixed(int64(i%97))*1000
		s.drawdown[i] = domain.Fixed(int64(i%13)) * 100
	}
	return s
}

// 抽样矩阵：根数取 2000、2001、2501、44640、100000。逐点比对规格、核对上界与锚点，并确认保留点的横坐标不变。
func TestSampleMatrix(t *testing.T) {
	for _, n := range []int{2000, 2001, 2501, 44640, 100000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			bars := sawBars(n, goldenStart, fx("100"), fx("1"))
			s := testSeries(bars)
			var anchors []int
			for i := 0; i < n; i += 97 {
				anchors = append(anchors, i)
			}
			kept := Sample(bars, s, anchors)
			want := wantSampled(bars, s, anchors)
			if len(kept) != len(want) {
				t.Fatalf("保留 %d 根，规格要求 %d 根", len(kept), len(want))
			}
			prev := -1
			for _, i := range kept {
				if i <= prev {
					t.Fatalf("保留序号应升序无重复: %d 出现在 %d 之后", i, prev)
				}
				prev = i
				if !want[i] {
					t.Fatalf("第 %d 根不该保留", i)
				}
				delete(want, i)
			}
			if len(want) != 0 {
				t.Fatalf("漏掉 %d 根，例如 %v", len(want), keysOf(want))
			}
			if kept[0] != 0 || kept[len(kept)-1] != n-1 {
				t.Errorf("首根与末根必须保留: %d %d", kept[0], kept[len(kept)-1])
			}
			anchorSet := map[int]bool{}
			for _, a := range anchors {
				anchorSet[a] = true
			}
			has := map[int]bool{}
			for _, i := range kept {
				has[i] = true
			}
			for a := range anchorSet {
				if !has[a] {
					t.Fatalf("锚点 %d 未保留", a)
				}
			}
			// 每个桶内的常规点不超过 8 个（锚点另计）；常规点总数不超过 8000 加缺口数乘 8。
			if n > sampleThreshold {
				w := (n + sampleBuckets - 1) / sampleBuckets
				total := 0
				for _, sg := range segmentsOf(bars) {
					for b := sg.start; b < sg.end; b += w {
						e := b + w
						if e > sg.end {
							e = sg.end
						}
						regular := 0
						for i := b; i < e; i++ {
							if has[i] && !anchorSet[i] {
								regular++
							}
						}
						total += regular
						if regular > 8 {
							t.Errorf("桶 [%d,%d) 保留了 %d 个常规点", b, e, regular)
						}
					}
				}
				if total > 8*(sampleBuckets+len(segmentsOf(bars))) {
					t.Errorf("常规点总数 %d 超出上界", total)
				}
			}
		})
	}
}

func keysOf(m map[int]bool) []int {
	out := make([]int, 0, 8)
	for k := range m {
		out = append(out, k)
		if len(out) == 8 {
			break
		}
	}
	sort.Ints(out)
	return out
}

// 抽样确实生效：单调序列每桶只留首末两根，保留数远小于根数。
func TestSampleTakesEffect(t *testing.T) {
	n := 44640
	bars := make([]domain.Candle, n)
	for i := range bars {
		bars[i] = flatBars(1, goldenStart+int64(i)*60000, fx("100"))[0]
		bars[i].Close = fx("100") + domain.Fixed(i)*10000
		bars[i].High, bars[i].Low = bars[i].Close, bars[i].Close
	}
	s := testSeries(bars)
	for i := range s.equity {
		s.equity[i] = fx("1000") + domain.Fixed(i)*100
		s.drawdown[i] = 0
	}
	kept := Sample(bars, s, nil)
	if len(kept) >= n || len(kept) > 2*sampleBuckets+2 {
		t.Fatalf("抽样后应远少于 %d 根且不超过每桶两点: %d", n, len(kept))
	}
}

// 极值不丢：把尖峰放在本来会被抽掉的下标上，它所在的根必须保留。
func TestSampleKeepsExtremes(t *testing.T) {
	n := 44640
	bars := make([]domain.Candle, n)
	for i := range bars {
		bars[i] = flatBars(1, goldenStart+int64(i)*60000, fx("100"))[0]
		bars[i].Close = fx("100") + domain.Fixed(i)*10000
		bars[i].High, bars[i].Low = bars[i].Close, bars[i].Close
	}
	s := testSeries(bars)
	for i := range s.equity {
		s.equity[i] = fx("1000") + domain.Fixed(i)*100
		s.drawdown[i] = 0
	}
	w := (n + sampleBuckets - 1) / sampleBuckets
	plain := Sample(bars, s, nil)
	has := map[int]bool{}
	for _, i := range plain {
		has[i] = true
	}
	// 尖峰放在一个桶的正中间：那里本来不保留。
	k := 10*w + w/2
	if has[k] {
		t.Fatalf("准备数据有误：第 %d 根本来就会被保留", k)
	}
	bars[k].Close = fx("500")
	bars[k].High = fx("500")
	s.close[k] = fx("500")
	s.equity[k] = fx("9999")
	s.drawdown[k] = fx("0.5")
	kept := Sample(bars, s, []int{k})
	has = map[int]bool{}
	for _, i := range kept {
		has[i] = true
	}
	if !has[k] {
		t.Errorf("尖峰所在的第 %d 根必须保留", k)
	}
	// 不给锚点也保留：极值所在根由抽样规则本身保住。
	kept = Sample(bars, s, nil)
	found := false
	for _, i := range kept {
		if i == k {
			found = true
		}
	}
	if !found {
		t.Errorf("不给锚点时尖峰所在的第 %d 根也应保留", k)
	}
}

// 带缺口的稀疏变体：桶不跨缺口，每个缺口两侧的根都保留。
func TestSampleSparse(t *testing.T) {
	minutes := append(append(seq(0, 700), seq(1000, 1700)...), seq(3000, 3700)...)
	bars := barsAt(minutes, fx("100"))
	for i := range bars {
		bars[i].Close = fx("100") + domain.Fixed(i%50)*10000
		bars[i].High = bars[i].Close + fx("1")
		bars[i].Low = bars[i].Close - fx("1")
	}
	s := testSeries(bars)
	kept := Sample(bars, s, nil)
	want := wantSampled(bars, s, nil)
	if len(kept) != len(want) {
		t.Fatalf("保留 %d 根，规格要求 %d 根", len(kept), len(want))
	}
	has := map[int]bool{}
	for _, i := range kept {
		has[i] = true
		delete(want, i)
	}
	if len(want) != 0 {
		t.Fatalf("漏掉 %d 根", len(want))
	}
	for _, sg := range segmentsOf(bars) {
		for _, i := range []int{sg.start, sg.end - 1} {
			if !has[i] {
				t.Errorf("缺口两侧的第 %d 根应保留", i)
			}
		}
	}
}

// 锚点数超过上界（8000）时，保留集合仍包含全部锚点。
func TestSampleManyAnchors(t *testing.T) {
	n := 44640
	bars := flatBars(n, goldenStart, fx("100"))
	s := testSeries(bars)
	var anchors []int
	for i := 0; i < n; i += 5 {
		anchors = append(anchors, i)
	}
	if len(anchors) <= 8000 {
		t.Fatalf("锚点应超过 8000: %d", len(anchors))
	}
	kept := Sample(bars, s, anchors)
	has := make(map[int]bool, len(kept))
	for _, i := range kept {
		has[i] = true
	}
	for _, a := range anchors {
		if !has[a] {
			t.Fatalf("锚点 %d 未保留", a)
		}
	}
}

// 2000 根恒等。
func TestSampleIdentity(t *testing.T) {
	bars := sawBars(2000, goldenStart, fx("100"), fx("1"))
	kept := Sample(bars, testSeries(bars), []int{7, 1999})
	if len(kept) != 2000 {
		t.Fatalf("2000 根应全部保留: %d", len(kept))
	}
	for i, k := range kept {
		if i != k {
			t.Fatalf("应恒等: %d → %d", i, k)
		}
	}
}

// craftedInput 不经引擎，直接拼一份渲染输入：K 线平盘、净值为初始现金，信号与成交由用例给定。
func craftedInput(bars []domain.Candle, meta dataset.Metadata, signals []domain.Signal, orders []domain.Order, fills []domain.Fill) Input {
	cfg, _ := engine.ParseConfig([]byte(signalsSettings))
	equity := make([]domain.Equity, len(bars))
	for i, b := range bars {
		equity[i] = domain.Equity{BarOpenTimeMS: b.OpenTimeMS, AvailableAtMS: b.AvailableAtMS, Close: b.Close,
			Cash: fx("1000"), Equity: fx("1000")}
	}
	return Input{
		Command: "backtest", RunMode: RunModeReplay, Meta: meta, Bars: bars,
		Gaps: dataset.Gaps(meta.FromMS, meta.ToMS, bars), Config: cfg,
		Result: engine.Result{Signals: signals, Orders: orders, Fills: fills, Equity: equity,
			Summary: engine.Summary{BarsProcessed: int64(len(bars)), SignalsCount: int64(len(signals)),
				FillsCount: int64(len(fills)), InitialCash: fx("1000"), FinalCash: fx("1000"), FinalEquity: fx("1000")}},
		AppVersion: "v0.1.0", StopReason: StopCompleted,
	}
}

func minMS(m int) int64 { return goldenStart + int64(m)*60000 }

// 标记一律画在槽位中心，落点按固定顺序判定：所在分钟有 K 线 → 该根槽位；落在缺口内 → 色带中心；
// 不早于区间终点且没有尾段色带 → 最后一个槽位的右边缘。区间外与重复的信号不上图。
func TestMarkerPlacement(t *testing.T) {
	// K 线在分钟 0、1、3；窗口 [0,5)：分钟 2 是中段缺口，分钟 4 是尾段缺口。
	bars := barsAt([]int{0, 1, 3}, fx("100"))
	meta := metaFor(goldenStart, goldenStart+5*60000)
	meta.GapPolicy = "sparse"
	meta.RowCount, meta.MissingCount = 3, 2
	sig := func(id string, minute int, result string) domain.Signal {
		return domain.Signal{Source: "fixture", ID: id, EventTimeMS: minMS(minute), AvailableAtMS: minMS(minute),
			Target: fx("1"), Result: result}
	}
	signals := []domain.Signal{
		sig("slot", 1, domain.ResultIgnored), // 分钟 1 有 K 线
		{Source: "fixture", ID: "late", EventTimeMS: minMS(3), AvailableAtMS: minMS(3) + 30000, Target: fx("1"), Result: domain.ResultIgnored},
		sig("gap", 2, domain.ResultGapSkipped),        // 分钟 2 在中段缺口内
		sig("tail", 4, domain.ResultGapSkipped),       // 分钟 4 在尾段缺口内
		sig("outside", 9, domain.ResultOutsideWindow), // 不上图
		sig("dup", 0, domain.ResultDuplicate),         // 不上图
	}
	fills := []domain.Fill{{Source: "fixture", SignalID: "f", Side: domain.SideBuy, Qty: fx("1"), Price: fx("100.01"),
		Notional: fx("100.01"), Fee: fx("1"), ModeledFillTimeMS: minMS(3), RecordedAtMS: minMS(4), CashAfter: fx("900"), PositionAfter: fx("1")}}
	charts, notes := buildCharts(craftedInput(bars, meta, signals, nil, fills))
	price := charts[0]
	xm := newXMap(dataset.Gaps(meta.FromMS, meta.ToMS, bars), bars, leftMargin)
	byID := map[string]Marker{}
	for _, m := range price.Markers {
		byID[m.ID] = m
	}
	for _, id := range []string{"slot", "late", "gap", "tail", "f"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("标记 %s 应上图: %+v", id, price.Markers)
		}
	}
	if _, ok := byID["outside"]; ok {
		t.Errorf("区间外的信号不上图")
	}
	if _, ok := byID["dup"]; ok {
		t.Errorf("重复的信号不上图")
	}
	if m := byID["slot"]; m.X != xm.center(1) || m.Pos != posSlot {
		t.Errorf("分钟 1 的信号应在该根槽位中心: %+v", m)
	}
	if m := byID["late"]; m.X != xm.center(2) || m.Pos != posSlot {
		t.Errorf("可用时刻在分钟 3 之内的信号应落在分钟 3 那根: %+v", m)
	}
	if m := byID["gap"]; m.X != xm.bandCenter(0) || m.Pos != posGap {
		t.Errorf("落在中段缺口的信号应在色带中心: %+v", m)
	}
	if m := byID["tail"]; m.X != xm.bandCenter(1) || m.Pos != posGap {
		t.Errorf("落在尾段缺口的信号应在尾段色带中心: %+v", m)
	}
	if m := byID["f"]; m.X != xm.center(2) || m.Pos != posSlot || m.Side != domain.SideBuy || m.Kind != "fill" {
		t.Errorf("成交应画在模拟成交所在那根的槽位中心: %+v", m)
	}
	// 区间外与重复的信号只在图注里计数。
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "另有 1 条区间外、1 条重复信号未画出") {
		t.Errorf("图注应说明未画出的信号: %s", joined)
	}
	// 信号点在价格上方的信号带里；成交点在成交价上，且排在信号点之后（盖在蜡烛之上）。
	if byID["slot"].Y != price.PlotY-signalBand/2 {
		t.Errorf("信号点应在信号带中心: %d", byID["slot"].Y)
	}
	if len(price.Markers) != 5 {
		t.Errorf("应有 5 个标记: %d", len(price.Markers))
	}
	if k := len(price.Markers) - 1; price.Markers[k].Kind != "fill" {
		t.Errorf("成交点应最后画")
	}
}

// 可用时刻恰等于区间终点、且没有尾段色带时，贴在最后一个槽位的右边缘。
func TestMarkerEdgePlacement(t *testing.T) {
	bars := barsAt([]int{0, 1, 2}, fx("100"))
	meta := metaFor(goldenStart, goldenStart+3*60000)
	signals := []domain.Signal{{Source: "fixture", ID: "edge", EventTimeMS: meta.ToMS, AvailableAtMS: meta.ToMS,
		Target: fx("1"), Result: domain.ResultIgnored}}
	charts, _ := buildCharts(craftedInput(bars, meta, signals, nil, nil))
	xm := newXMap(nil, bars, leftMargin)
	m := charts[0].Markers[0]
	if m.X != xm.rightEdge() || m.Pos != posEdge {
		t.Errorf("应贴在最后一个槽位的右边缘: %+v (右边缘 %d)", m, xm.rightEdge())
	}
}

// 信号数超过 200 时改用细刻度带，每个刻度仍是可悬浮的元素；阈值两侧各一例。
func TestThinSignalThreshold(t *testing.T) {
	for _, c := range []struct {
		count int
		thin  bool
	}{{200, false}, {201, true}} {
		bars := barsAt(seq(0, 5), fx("100"))
		meta := metaFor(goldenStart, goldenStart+5*60000)
		var signals []domain.Signal
		for i := 0; i < c.count; i++ {
			signals = append(signals, domain.Signal{Source: "fixture", ID: fmt.Sprint(i), EventTimeMS: minMS(i % 5),
				AvailableAtMS: minMS(i % 5), Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
		}
		charts, notes := buildCharts(craftedInput(bars, meta, signals, nil, nil))
		for _, m := range charts[0].Markers {
			if m.Thin != c.thin {
				t.Fatalf("%d 个信号：Thin 应为 %v", c.count, c.thin)
			}
			if m.Thin && (m.W != 2 || m.H != thinTickH || m.Title == "") {
				t.Errorf("细刻度应可悬浮且有固定尺寸: %+v", m)
			}
		}
		if got := strings.Join(notes, "\n"); c.thin != strings.Contains(got, "细刻度带") {
			t.Errorf("%d 个信号的图注不符", c.count)
		}
	}
}

// 锚点超过 4000 时改为每列一个汇总悬浮：标记不再各带说明。
func TestAggregatedHoverThreshold(t *testing.T) {
	for _, c := range []struct {
		anchors int
		agg     bool
	}{{4000, false}, {4001, true}} {
		n := c.anchors + 10
		bars := barsAt(seq(0, n), fx("100"))
		meta := metaFor(goldenStart, goldenStart+int64(n)*60000)
		var signals []domain.Signal
		// 信号从分钟 0 放起：最高价、最低价与最大回撤的锚点都落在第 0 根，与信号重合，锚点数恰为 c.anchors。
		for i := 0; i < c.anchors; i++ {
			signals = append(signals, domain.Signal{Source: "fixture", ID: fmt.Sprint(i), EventTimeMS: minMS(i),
				AvailableAtMS: minMS(i), Target: fx("1"), Result: domain.ResultIgnored, Reason: domain.ReasonPendingLocked})
		}
		charts, notes := buildCharts(craftedInput(bars, meta, signals, nil, nil))
		price := charts[0]
		if len(price.Columns) > 0 != c.agg {
			t.Errorf("%d 个锚点：逐列汇总应为 %v，得到 %d 列", c.anchors, c.agg, len(price.Columns))
		}
		if c.agg {
			if len(price.Untitled) == 0 || len(price.Markers) != 0 {
				t.Fatalf("%d 个锚点：逐列汇总时标记应全部无说明", c.anchors)
			}
		} else {
			if len(price.Untitled) != 0 {
				t.Fatalf("%d 个锚点：不应有无说明的标记", c.anchors)
			}
			for _, m := range price.Markers {
				if m.Title == "" {
					t.Fatalf("%d 个锚点：标记应带说明", c.anchors)
				}
			}
		}
		if c.agg {
			// 无说明的刻度画在悬浮列之下：留在最上层会挡住该列的汇总悬浮。
			html := string(mustRender(t, View{Charts: charts}))
			svg := html[strings.Index(html, `id="chart-price"`):]
			svg = svg[:strings.Index(svg, "</svg>")]
			if first := strings.Index(svg, `class="hover"`); first < 0 || first < strings.LastIndex(svg, `data-kind=`) {
				t.Errorf("%d 个锚点：逐列汇总时无说明的标记应画在悬浮列之下", c.anchors)
			}
		}
		if c.agg {
			if len(price.Columns) != c.anchors {
				t.Errorf("每个带标记的槽位一列: %d", len(price.Columns))
			}
			if !strings.Contains(price.Columns[0].Title, "信号 1 个") || !strings.Contains(price.Columns[0].Title, utcSecond(minMS(0))) {
				t.Errorf("汇总悬浮应给出时刻与个数: %q", price.Columns[0].Title)
			}
			xm := newXMap(nil, bars, leftMargin)
			if price.Columns[0].X != xm.start[0] || price.Columns[0].W != xm.slotW {
				t.Errorf("汇总列应覆盖它所代表的槽位")
			}
			if got := strings.Join(notes, "\n"); !strings.Contains(got, "每一列的汇总") {
				t.Errorf("图注应说明悬浮改为逐列汇总")
			}
		}
	}
}

// 每条 gap_skipped 信号的可用时刻落在某段缺口区间内；每张 gap_cancelled 订单的信号可用时刻不晚于某段缺口前
// 最后一根 K 线的可用时刻，且没有成交。后一条的完整表述与两种时刻口径、跨根存续的情形见
// TestGapCancelledOrdersPrecedeTheGap，尾段终点的情形见 TestSignalAtWindowEnd。
func TestGapSignalsFallInGaps(t *testing.T) {
	meta := metaFor(goldenStart, goldenStart+4*60000)
	meta.GapPolicy = "sparse"
	meta.RowCount, meta.MissingCount = 3, 1
	bars := barsAt([]int{0, 1, 3}, fx("100"))
	for i := range bars {
		bars[i].High, bars[i].Low = bars[i].Close, bars[i].Close
	}
	signals := []domain.Signal{
		{Source: "fixture", ID: "pending", EventTimeMS: minMS(1), AvailableAtMS: minMS(1), Target: fx("1")},
		// 可用时刻取分钟 2 的中间：恰为分钟 2 开盘的信号等于前一根的可用时刻，会在上一根里被处理。
		{Source: "fixture", ID: "skipped", EventTimeMS: minMS(2), AvailableAtMS: minMS(2) + 30000, Target: fx("1")},
	}
	in := runInput(t, signalsSettings, meta, bars, signals)
	res := in.Result
	if len(in.Gaps) != 1 || !in.Gaps[0].Contains(minMS(2)) {
		t.Fatalf("应有一段覆盖分钟 2 的缺口: %+v", in.Gaps)
	}
	if res.Signals[1].Result != domain.ResultGapSkipped || len(res.Orders) != 1 ||
		res.Orders[0].Reason != domain.ReasonGapCancelled || len(res.Fills) != 0 {
		t.Fatalf("准备数据有误: %+v %+v", res.Signals, res.Orders)
	}
	// gap_skipped 的信号：可用时刻落在某段缺口区间内。
	for _, s := range res.Signals {
		if s.Result == domain.ResultGapSkipped && !inAnyGap(in.Gaps, s.AvailableAtMS) {
			t.Errorf("gap_skipped 信号 %s 的可用时刻应落在缺口内", s.ID)
		}
	}
	// gap_cancelled 的订单：它的信号在缺口之前进入席位，可用时刻不晚于某段缺口前最后一根 K 线的可用时刻，且没有成交。
	for _, o := range res.Orders {
		if o.Reason == domain.ReasonGapCancelled && !offeredBeforeSomeGap(in.Gaps, bars, byID(res.Signals, o.SignalID)) {
			t.Errorf("gap_cancelled 订单 %s 的信号可用时刻应不晚于某段缺口前最后一根 K 线的可用时刻", o.SignalID)
		}
	}
	// 各段分钟数之和等于 missing_count。
	var total int64
	for _, g := range in.Gaps {
		total += g.Minutes()
	}
	if total != meta.MissingCount {
		t.Errorf("各段分钟数之和 %d 应等于 missing_count %d", total, meta.MissingCount)
	}
}

func byID(signals []domain.Signal, id string) int64 {
	for _, s := range signals {
		if s.ID == id {
			return s.AvailableAtMS
		}
	}
	return -1
}

// offeredBeforeSomeGap 报告 t 是否不晚于某段缺口前最后一根 K 线的可用时刻：
// 因缺口被取消的订单，它的信号在缺口之前进入席位。该条件对 historical-close 与 recorded-receive、
// 以及意向跨根存续的情形都成立；只写「不晚于缺口起点」在 recorded-receive 下不成立。
func offeredBeforeSomeGap(gaps []dataset.Gap, bars []domain.Candle, t int64) bool {
	for _, g := range gaps {
		for _, b := range bars {
			if b.CloseTimeMS == g.StartMS && b.AvailableAtMS >= t {
				return true
			}
		}
	}
	return false
}

func inAnyGap(gaps []dataset.Gap, t int64) bool {
	for _, g := range gaps {
		if g.Contains(t) {
			return true
		}
	}
	return false
}

// 计数不变量：信号各结果的计数之和等于 signals_count，订单各终态的计数之和等于订单行数。
func TestCountInvariants(t *testing.T) {
	for _, sma := range []bool{false, true} {
		in := goldenInput(t, sma)
		v, err := BuildView(in)
		if err != nil {
			t.Fatal(err)
		}
		var sig, ord int64
		for _, r := range v.Quality.Rows {
			switch r.Label {
			case "信号结果计数":
				sig = sumCounts(r.Value)
			case "订单终态计数":
				ord = sumCounts(r.Value)
			}
		}
		if sig != in.Result.Summary.SignalsCount {
			t.Errorf("信号各结果的计数之和 %d 应等于 signals_count %d", sig, in.Result.Summary.SignalsCount)
		}
		if ord != int64(len(in.Result.Orders)) {
			t.Errorf("订单各终态的计数之和 %d 应等于订单行数 %d", ord, len(in.Result.Orders))
		}
		if v.Orders.Count != len(in.Result.Orders) || v.Orders.Count+v.Signals.Count != int(in.Result.Summary.SignalsCount) {
			t.Errorf("订单表 %d 行、信号表 %d 行应合起来覆盖全部 %d 条信号",
				v.Orders.Count, v.Signals.Count, in.Result.Summary.SignalsCount)
		}
	}
}

// sumCounts 取出「说明 数量、说明 数量」里的全部数量：每一项的最后一个空格分隔字段是数量。
func sumCounts(s string) int64 {
	var total int64
	for _, part := range strings.Split(s, "、") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
		if err != nil {
			continue
		}
		total += n
	}
	return total
}

// 黄金报告的结构：五根蜡烛、两个信号点在 {00:01, 00:03}、两个成交点在 {00:02, 00:04}，
// 净值与回撤各有五个点，三张图共用同一个横轴映射。
func TestGoldenCharts(t *testing.T) {
	in := goldenInput(t, false)
	v, err := BuildView(in)
	if err != nil {
		t.Fatal(err)
	}
	price, equity, drawdown := v.Charts[0], v.Charts[1], v.Charts[2]
	xm := newXMap(nil, in.Bars, leftMargin)
	if len(price.Candles) != 5 {
		t.Fatalf("应画五根蜡烛: %d", len(price.Candles))
	}
	var sigMinutes, fillMinutes []string
	for _, m := range price.Markers {
		i := int((msOf(m.T) - goldenStart) / 60000)
		switch m.Kind {
		case "signal":
			sigMinutes = append(sigMinutes, fmt.Sprint(i))
			if m.X != xm.center(int(i)) {
				t.Errorf("信号应在它那一分钟的槽位中心")
			}
		case "fill":
			fillMinutes = append(fillMinutes, fmt.Sprint(i))
		}
	}
	if strings.Join(sigMinutes, ",") != "1,3" || strings.Join(fillMinutes, ",") != "2,4" {
		t.Errorf("信号应在 {00:01, 00:03}、成交应在 {00:02, 00:04}: %v %v", sigMinutes, fillMinutes)
	}
	for i, c := range []Chart{price, equity, drawdown} {
		if c.PlotX != xm.plotX || c.PlotW != xm.plotW || c.Width != xm.width() {
			t.Errorf("第 %d 张图应与其他图共用横轴", i)
		}
	}
	if len(equity.Columns) != 5 || len(drawdown.Columns) != 5 {
		t.Errorf("净值与回撤应各逐根悬浮 5 列: %d %d", len(equity.Columns), len(drawdown.Columns))
	}
	if len(equity.Dots) != 5 || len(drawdown.Dots) != 5 {
		t.Errorf("槽位够宽时净值与回撤各画五个点: %d %d", len(equity.Dots), len(drawdown.Dots))
	}
	if !equity.ShowBaseline || equity.Baseline.Class != "baseline" {
		t.Errorf("净值图应有初始现金虚线")
	}
	if len(equity.Steps) != 1 {
		t.Errorf("峰值阶梯线应是一段: %d", len(equity.Steps))
	}
	if len(drawdown.Markers) != 1 || drawdown.Markers[0].Kind != "maxdd" {
		t.Errorf("回撤图应标出最大回撤点")
	}
	// 成交价含滑点（111.10 买、118.80 卖），纵轴范围覆盖全部 OHLC 与全部成交价：100 至 120。
	if len(price.Grids) == 0 || price.Grids[0].Label != "100.00" || price.Grids[len(price.Grids)-1].Label != "120.00" {
		t.Errorf("价格纵轴应为 100 至 120: %+v", price.Grids)
	}
}

// msOf 把 data-t 的毫秒字符串解析成整数。
func msOf(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// 净值创出新高（峰值上升）的根是锚点，抽样后必须保留，哪怕它落在桶的内部。
// 每桶创新高两次：第一次创新高的根不是桶内最大值所在的根，只靠「保留桶内极值」保不住它。
func TestNewHighAnchorsKept(t *testing.T) {
	const n = 44640
	bars := flatBars(n, goldenStart, fx("100"))
	meta := metaFor(goldenStart, goldenStart+n*60000)
	in := craftedInput(bars, meta, nil, nil, nil)
	var newHighs []int64
	high := domain.Fixed(0)
	for i := range in.Result.Equity {
		if i%45 == 10 || i%45 == 20 {
			high++
			newHighs = append(newHighs, bars[i].OpenTimeMS)
		}
		in.Result.Equity[i].Equity = fx("1000") + high*100000
	}
	if len(newHighs) != 1984 {
		t.Fatalf("准备数据有误：应有 1984 个新高根: %d", len(newHighs))
	}
	charts, notes := buildCharts(in)
	equity := charts[1]
	if !equity.Sampled || !strings.Contains(strings.Join(notes, "\n"), "已抽样") {
		t.Fatal("应处于抽样模式")
	}
	// 保留点不超过 4000：净值图逐根悬浮，每一列对应一个保留的下标。
	cols := map[int64]bool{}
	for _, c := range equity.Columns {
		cols[c.Bar] = true
	}
	for _, ms := range newHighs {
		if !cols[ms] {
			t.Fatalf("创新高的根 %d 抽样后未保留", ms)
		}
	}
	if len(equity.Columns) >= n {
		t.Errorf("准备数据有误：抽样应确实丢掉一些根")
	}
}

// 抽样阈值两侧：恰好 2000 根仍画蜡烛、不抽样；2001 根改收盘价折线。
func TestSampleThresholdSides(t *testing.T) {
	for _, c := range []struct {
		n       int
		sampled bool
	}{{2000, false}, {2001, true}} {
		bars := sawBars(c.n, goldenStart, fx("100"), fx("1"))
		in := runInput(t, smaSettings, metaFor(goldenStart, goldenStart+int64(c.n)*60000), bars, nil)
		v, err := BuildView(in)
		if err != nil {
			t.Fatal(err)
		}
		price := v.Charts[0]
		if price.Sampled != c.sampled {
			t.Errorf("%d 根：Sampled 应为 %v", c.n, c.sampled)
		}
		if c.sampled {
			if len(price.Candles) != 0 || len(price.Lines) == 0 {
				t.Errorf("%d 根：应改画收盘价折线", c.n)
			}
		} else if len(price.Candles) != c.n || len(price.Lines) != 0 {
			t.Errorf("%d 根：应仍画蜡烛", c.n)
		}
	}
}

// 报告的身份行按 stop_reason 显示状态：S3 里命令层只能产出正常结束的报告，
// 其余六种收尾原因在报告包层逐个钉住，供 S6 的中断与失败报告沿用。
func TestViewStatusText(t *testing.T) {
	for stop, status := range stopStatus {
		in := goldenInput(t, false)
		in.StopReason = stop
		v, err := BuildView(in)
		if err != nil {
			t.Fatalf("%s: %v", stop, err)
		}
		if got, want := v.Parts[len(v.Parts)-1], "状态 "+Explain(statusText, status); got != want {
			t.Errorf("stop_reason %s 的身份行应为 %q: %q", stop, want, got)
		}
	}
}
