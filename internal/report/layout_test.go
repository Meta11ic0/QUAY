package report

import (
	"fmt"
	"math"
	"math/big"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

// barsAt 按给定的分钟序号（相对 goldenStart）生成平盘 K 线；序号不连续就形成缺口。
func barsAt(minutes []int, price domain.Fixed) []domain.Candle {
	bars := make([]domain.Candle, len(minutes))
	for i, m := range minutes {
		bars[i] = flatBars(1, goldenStart+int64(m)*60000, price)[0]
	}
	return bars
}

func seq(from, to int) []int {
	out := make([]int, 0, to-from)
	for m := from; m < to; m++ {
		out = append(out, m)
	}
	return out
}

// 横轴映射：每根 K 线一个槽位，每个缺口一条 24 像素的色带；黄金运行 5 根、无缺口时槽位 120、绘图区 600。
func TestXMapGolden(t *testing.T) {
	m := newXMap(nil, barsAt(seq(0, 5), fx("100")), leftMargin)
	if m.slotW != 120 || m.plotW != 600 || m.width() != leftMargin+600+rightMargin {
		t.Fatalf("槽位 %d 绘图区 %d 宽 %d", m.slotW, m.plotW, m.width())
	}
	for i, want := range []int{84, 204, 324, 444, 564} {
		if m.start[i] != want || m.center(i) != want+60 {
			t.Errorf("第 %d 根的槽位左边缘应为 %d: %d", i, want, m.start[i])
		}
	}
	if m.rightEdge() != 684 {
		t.Errorf("右边缘应为 684: %d", m.rightEdge())
	}
}

// 分钟 0、1、3、4 四根：相邻根间距相等，中段缺口占一条固定宽度的色带，落在它之后第一根之前。
func TestXMapMidGap(t *testing.T) {
	bars := barsAt([]int{0, 1, 3, 4}, fx("100"))
	gaps := dataset.Gaps(goldenStart, goldenStart+5*60000, bars)
	if len(gaps) != 1 || gaps[0].StartMS != goldenStart+2*60000 || gaps[0].EndMS != goldenStart+3*60000 {
		t.Fatalf("缺口应为分钟 2 的一段: %+v", gaps)
	}
	m := newXMap(gaps, bars, leftMargin)
	// 槽位 (960-24)/4=234，限制到 120；绘图区 4*120+24=504。
	if m.slotW != 120 || m.plotW != 504 || len(m.bandX) != 1 || m.bandX[0] != leftMargin+2*120 {
		t.Fatalf("槽位 %d 绘图区 %d 色带 %v", m.slotW, m.plotW, m.bandX)
	}
	want := []int{84, 204, 348, 468}
	for i, w := range want {
		if m.start[i] != w {
			t.Errorf("第 %d 根左边缘应为 %d: %d", i, w, m.start[i])
		}
	}
	centers := []int{m.center(0), m.center(1), m.center(2), m.center(3)}
	if centers[1]-centers[0] != 120 || centers[3]-centers[2] != 120 || centers[2]-centers[1] != 120+bandWidth {
		t.Errorf("相邻根间距应相等、缺口处多一个色带宽: %v", centers)
	}
	if m.bandCenter(0) != m.bandX[0]+12 {
		t.Errorf("色带中心应在色带正中")
	}
}

// 首段与尾段空缺也算缺口：首段带在第一个槽位之前，尾段带在最后一个槽位之后。
func TestXMapHeadAndTailGap(t *testing.T) {
	bars := barsAt([]int{1, 2}, fx("100"))
	gaps := dataset.Gaps(goldenStart, goldenStart+4*60000, bars)
	if len(gaps) != 2 || gaps[0].StartMS != goldenStart || gaps[0].EndMS != goldenStart+60000 ||
		gaps[1].StartMS != goldenStart+3*60000 || gaps[1].EndMS != goldenStart+4*60000 {
		t.Fatalf("应有首段与尾段两段缺口: %+v", gaps)
	}
	m := newXMap(gaps, bars, leftMargin)
	// (960-48)/2=456 → 120；绘图区 2*120+2*24=288。
	if m.slotW != 120 || m.plotW != 288 || len(m.bandX) != 2 {
		t.Fatalf("槽位 %d 绘图区 %d 色带 %v", m.slotW, m.plotW, m.bandX)
	}
	if m.bandX[0] != leftMargin || m.bandX[1] != leftMargin+24+2*120 {
		t.Errorf("首段带应在第一个槽位之前、尾段带在最后一个槽位之后: %v", m.bandX)
	}
	if m.start[0] != leftMargin+24 || m.start[1] != leftMargin+24+120 || m.rightEdge() != leftMargin+24+240 {
		t.Errorf("槽位位置不符: %v", m.start)
	}
}

// 槽位宽等于「960 减去 24 乘缺口段数」除以根数向下取整，再限制在 4 到 120 之间。
// 表里覆盖上限切换（8 根与 9 根）、共识点名的 150 根与 151 根、下限切换（240 根与 241 根）与带缺口的情形。
func TestXMapSlotFormula(t *testing.T) {
	cases := []struct {
		n, gaps int
		slot    int
	}{
		{1, 0, 120}, {8, 0, 120}, {9, 0, 106}, {150, 0, 6}, {151, 0, 6}, {200, 0, 4}, {240, 0, 4}, {241, 0, 4},
		{100000, 0, 4}, {100, 10, 7}, {5, 1, 120}, {2000, 0, 4},
	}
	for _, c := range cases {
		bars := flatBars(c.n, goldenStart, fx("100"))
		gaps := make([]dataset.Gap, c.gaps)
		m := newXMap(gaps, bars, leftMargin)
		if m.slotW != c.slot {
			t.Errorf("%d 根 %d 段缺口：槽位应为 %d，得到 %d", c.n, c.gaps, c.slot, m.slotW)
		}
		if m.plotW != c.n*c.slot+c.gaps*bandWidth || m.width() != leftMargin+m.plotW+rightMargin {
			t.Errorf("%d 根 %d 段缺口：绘图区宽度不符 %d", c.n, c.gaps, m.plotW)
		}
	}
}

// 规整刻度：相邻刻度相差一个步长，步长是 1、2、5 乘 10 的幂，4 至 8 条，标签互不相同且足以区分相邻刻度。
// 取值覆盖大额现金、SMA 黄金运行的 0.0018 区间、零成交的退化区间与恰为定点上限的净值。
func TestNiceAxis(t *testing.T) {
	cases := []struct {
		desc      string
		lo, hi    string
		wantTicks int
		wantLabel []string
	}{
		{"黄金价格区间", "100.00000000", "120.00000000", 5, []string{"100.00", "105.00", "110.00", "115.00", "120.00"}},
		{"SMA 净值区间", "999.99819940", "1000.00000000", 5, []string{"999.9980", "999.9985", "999.9990", "999.9995", "1000.0000"}},
		{"窄区间两端补刻度", "0.54000000", "0.56000000", 5, []string{"0.540", "0.545", "0.550", "0.555", "0.560"}},
		{"大额现金", "92233720368.52775807", "92233720368.54775807", 0, nil},
		{"零成交的退化区间", "1000.00000000", "1000.00000000", 1, []string{"1000.00"}},
		{"回撤从零起", "0.00000000", "0.00236954", 0, nil},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			lo, hi := fx(c.lo), fx(c.hi)
			a := newAxis(lo, hi, 50, 200)
			if len(a.grids) < 1 || len(a.grids) > 8 {
				t.Fatalf("刻度应在 1 至 8 条: %v", a.grids)
			}
			if c.wantTicks > 0 && len(a.grids) != c.wantTicks {
				t.Errorf("刻度应为 %d 条: %v", c.wantTicks, a.grids)
			}
			seen := map[string]bool{}
			for _, g := range a.grids {
				if seen[g.Label] {
					t.Errorf("刻度标签重复: %s", g.Label)
				}
				seen[g.Label] = true
				if g.Y < 50 || g.Y > 250 {
					t.Errorf("刻度线应在绘图区内: %d", g.Y)
				}
			}
			if c.wantLabel != nil {
				var got []string
				for _, g := range a.grids {
					got = append(got, g.Label)
				}
				if fmt.Sprint(got) != fmt.Sprint(c.wantLabel) {
					t.Errorf("标签不符:\n got %v\nwant %v", got, c.wantLabel)
				}
			}
			// 纵轴范围包住数据；相等的值有相等的像素；上下界分别落在底边与顶边。
			if a.lo.Cmp(big.NewInt(int64(lo))) > 0 || a.hi.Cmp(big.NewInt(int64(hi))) < 0 {
				t.Errorf("纵轴范围应包住数据: %s 至 %s", a.lo, a.hi)
			}
			if c.wantTicks == 1 {
				if a.y(a.lo) != 150 || a.y(a.hi) != 150 {
					t.Errorf("范围为 0 时唯一的刻度应落在正中: %d %d", a.y(a.lo), a.y(a.hi))
				}
			} else if a.y(a.lo) != 250 || a.y(a.hi) != 50 {
				t.Errorf("下界应落在底边、上界落在顶边: %d %d", a.y(a.lo), a.y(a.hi))
			}
			mid := new(big.Int).Add(a.lo, a.hi)
			mid.Div(mid, big.NewInt(2))
			if y := a.y(mid); y < 50 || y > 250 {
				t.Errorf("中点的像素应在绘图区内: %d", y)
			}
		})
	}
}

// 规整步长的两个方向：不小于目标的最小步长，与下一个更小的步长。
func TestNiceSteps(t *testing.T) {
	cases := []struct{ desired, atLeast, below int64 }{
		{1, 1, 1}, {2, 2, 1}, {3, 5, 2}, {7, 10, 5}, {24, 50, 20}, {51, 100, 50}, {123, 200, 100}, {999, 1000, 500},
	}
	for _, c := range cases {
		if got := niceStepAtLeast(c.desired); got != c.atLeast {
			t.Errorf("不小于 %d 的最小步长应为 %d: %d", c.desired, c.atLeast, got)
		}
		if got := niceStepBelow(c.atLeast); got != c.below {
			t.Errorf("%d 的下一个更小步长应为 %d: %d", c.atLeast, c.below, got)
		}
	}
}

// 小数位：至少 2 位，至多 8 位，恰好能表示步长。
func TestDecimalsFor(t *testing.T) {
	cases := map[int64]int{1: 8, 10: 7, 100: 6, 1000: 5, 10000: 4, 100000: 3, 1000000: 2, 5000000: 2, 100000000: 2}
	for step, want := range cases {
		if got := decimalsFor(step); got != want {
			t.Errorf("步长 %d 的小数位应为 %d: %d", step, want, got)
		}
	}
}

// 显示用的三项数值换算只做整数与字符串运算：百分比、基点、定点小数。
func TestDisplayConversions(t *testing.T) {
	percent := []struct {
		in   string
		want string
	}{
		{"0.00000000", "0.000000%"}, {"0.00540100", "0.540100%"}, {"-0.00000180", "-0.000180%"},
		{"1.00000000", "100.000000%"}, {"-0.50000000", "-50.000000%"}, {"-0.00000010", "-0.000010%"},
		{"0.00000001", "0.000001%"},
	}
	for _, c := range percent {
		if got := Percent(fx(c.in)); got != c.want {
			t.Errorf("Percent(%s) 应为 %s: %s", c.in, c.want, got)
		}
	}
	bps := []struct {
		in   int64
		want string
	}{{0, "0%"}, {5, "0.05%"}, {10, "0.1%"}, {100, "1%"}, {123, "1.23%"}, {1000, "10%"}}
	for _, c := range bps {
		if got := BasisPointsPercent(c.in); got != c.want {
			t.Errorf("BasisPointsPercent(%d) 应为 %s: %s", c.in, c.want, got)
		}
	}
	dec := []struct {
		in   string
		d    int
		want string
	}{{"100", 2, "100.00"}, {"100.12", 2, "100.12"}, {"0.0018", 4, "0.0018"}, {"0.0018", 2, "0.00"},
		{"-3.5", 3, "-3.500"}, {"92233720368.54775807", 8, "92233720368.54775807"}}
	for _, c := range dec {
		if got := Decimals(fx(c.in), c.d); got != c.want {
			t.Errorf("Decimals(%s, %d) 应为 %s: %s", c.in, c.d, c.want, got)
		}
	}
	// 上限附近补出的刻度超出 int64，也能完整写出。
	over := new(big.Int).Add(big.NewInt(math.MaxInt64), big.NewInt(5))
	if got := decimalsBig(over, 2); got != "92233720368.54" {
		t.Errorf("超出 int64 的刻度值: %s", got)
	}
}

// 峰值一致性：阶梯线逐根等于净值与初始现金的滚动最大值；用它重算的回撤列与账本逐行相等。
func TestPeaksConsistency(t *testing.T) {
	for _, sma := range []bool{false, true} {
		in := goldenInput(t, sma)
		peaks := peaksOf(in.Result)
		if len(peaks) != len(in.Result.Equity) {
			t.Fatalf("峰值序列应与净值行等长")
		}
		run := in.Result.Summary.InitialCash
		for i, p := range in.Result.Equity {
			if p.Equity > run {
				run = p.Equity
			}
			if peaks[i] != run {
				t.Errorf("第 %d 行峰值应为 %s: %s", i, run, peaks[i])
			}
			var want domain.Fixed
			if p.Equity < run {
				diff, _ := domain.Sub(run, p.Equity)
				want, _ = domain.RatioRound(diff, run)
			}
			if p.Drawdown != want {
				t.Errorf("第 %d 行回撤应由峰值重算出来: 账本 %s，重算 %s", i, p.Drawdown, want)
			}
		}
	}
}

// 折线在连续段之间断开，单点段画成点；阶梯线先水平后垂直。
func TestPolylineAndStep(t *testing.T) {
	bars := barsAt([]int{0, 1, 3, 4, 7}, fx("100"))
	gaps := dataset.Gaps(goldenStart, goldenStart+8*60000, bars)
	xm := newXMap(gaps, bars, leftMargin)
	segOf := make([]int, 5)
	for si, sg := range segmentsOf(bars) {
		for i := sg.start; i < sg.end; i++ {
			segOf[i] = si
		}
	}
	kept := []int{0, 1, 2, 3, 4}
	ymod := func(i int) int { return 100 + i*10 }
	lines, dots := polyline(xm, segOf, kept, ymod, "equity")
	// 连续段是 {0,1}、{3,4} 与单点段 {2}：两条折线加一个点。
	if len(lines) != 2 || len(dots) != 1 {
		t.Fatalf("应有两条折线段与一个单点: %d %d", len(lines), len(dots))
	}
	if dots[0].X != xm.center(4) || dots[0].Y != ymod(4) {
		t.Errorf("单点应在自己的槽位中心: %+v", dots[0])
	}
	want0 := fmt.Sprintf("%d,%d %d,%d", xm.center(0), ymod(0), xm.center(1), ymod(1))
	if lines[0].Points != want0 {
		t.Errorf("第一段折线不符: %s", lines[0].Points)
	}
	steps, _ := stepLine(xm, segOf, kept, ymod, "step")
	if len(steps) != 2 {
		t.Fatalf("阶梯线应有两条: %d", len(steps))
	}
	// 先水平：第二个点的 x 是新列、y 是旧值；再垂直：第三个点是新列的新值。
	wantStep := fmt.Sprintf("%d,%d %d,%d %d,%d", xm.center(0), ymod(0), xm.center(1), ymod(0), xm.center(1), ymod(1))
	if steps[0].Points != wantStep {
		t.Errorf("阶梯线应先水平后垂直: %s", steps[0].Points)
	}
}
