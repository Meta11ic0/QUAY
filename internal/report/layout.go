package report

import (
	"fmt"
	"math/big"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

// 版面常量（像素）。坐标全部是整数：像素换算用精确有理数，整条链路没有浮点数。
const (
	// plotBase 是槽位宽度的计算基准：槽位宽等于「plotBase 减去 bandWidth 乘缺口段数」
	// 除以根数向下取整，再限制在 minSlot 与 maxSlot 之间。黄金样本 5 根、无缺口时槽位 120。
	plotBase = 960
	// bandWidth 是每条缺口色带的像素宽度，与缺口的分钟数无关。
	bandWidth = 24
	minSlot   = 4
	maxSlot   = 120

	// sampleThreshold 是开始抽样的根数，sampleBuckets 是桶数的上限（按连续段计）。
	sampleThreshold = 2000
	sampleBuckets   = 1000

	leftMargin    = 84
	rightMargin   = 40 // 给带日期的末根时间标签留出位置，不被 viewBox 裁掉
	axisBand      = 30
	titleBand     = 24
	bandLabelBand = 14 // 色带标签所在的一条
	signalBand    = 28
	pricePlotH    = 220
	equityPlotH   = 150
	ddPlotH       = 100

	markerR   = 4
	thinTickH = 12
	candleGap = 2
	// 相邻时间标签与缺口标签的最小像素间距，须大于标签自身的宽度，标签才不重叠：
	// 只写时分的标签约 28 像素宽，带月日的约 62 至 67 像素宽，「缺 1234 根」约 52 像素宽。
	labelGap      = 60
	datedLabelGap = 80
	bandLabelGap  = 64
	dotR          = 2
	// dotSlot 是给每个保留点都画上点标记的最小槽位宽度：槽位够宽时点才看得清。
	dotSlot = 12

	// manySignals 是改用细刻度带的信号数阈值；manyAnchors 是悬浮改为每列汇总的锚点数阈值。
	manySignals = 200
	manyAnchors = 4000
	// collapseRows 是表格折叠的行数阈值。
	collapseRows = 50
)

var pow10 = [9]int64{1, 10, 100, 1_000, 10_000, 100_000, 1_000_000, 10_000_000, 100_000_000}

// xMap 把 K 线下标与缺口映射到横轴像素：每根 K 线占一个槽位，每个缺口占一条色带。
// 三张图共用同一个映射，才能上下对齐。
type xMap struct {
	slotW int
	plotX int
	plotW int
	start []int // 每根 K 线槽位的左边缘
	bandX []int // 每条缺口色带的左边缘，顺序同 Gaps
}

// newXMap 建立横轴映射。bars 须升序，gaps 须升序且各段端点对齐分钟。
// 根数取自 bars 本身，调用方无从传错。
func newXMap(gaps []dataset.Gap, bars []domain.Candle, plotX int) xMap {
	n, g := len(bars), len(gaps)
	m := xMap{slotW: minSlot, plotX: plotX, plotW: g * bandWidth, start: make([]int, n), bandX: make([]int, g)}
	if n == 0 {
		return m
	}
	// 槽位宽随根数计算，再限制在 minSlot 与 maxSlot 之间。
	slot := (plotBase - bandWidth*g) / n
	if slot < minSlot {
		slot = minSlot
	}
	if slot > maxSlot {
		slot = maxSlot
	}
	m.slotW, m.plotW = slot, n*slot+g*bandWidth
	// 每条非尾段缺口的终点等于它之后第一根 K 线的开盘，色带落在这根 K 线的槽位之前。
	bi := 0
	for i := 0; i < n; i++ {
		for bi < g && gaps[bi].EndMS <= bars[i].OpenTimeMS {
			m.bandX[bi] = plotX + bi*bandWidth + i*slot
			bi++
		}
		m.start[i] = plotX + bi*bandWidth + i*slot
	}
	for ; bi < g; bi++ {
		m.bandX[bi] = plotX + bi*bandWidth + n*slot
	}
	return m
}

// center 返回第 i 根 K 线槽位中心的横坐标。
func (m xMap) center(i int) int { return m.start[i] + m.slotW/2 }

// bandCenter 返回第 b 条缺口色带中心的横坐标。
func (m xMap) bandCenter(b int) int { return m.bandX[b] + bandWidth/2 }

// rightEdge 返回最后一个槽位的右边缘。
func (m xMap) rightEdge() int { return m.start[len(m.start)-1] + m.slotW }

// width 返回整张图的宽度。
func (m xMap) width() int { return m.plotX + m.plotW + rightMargin }

// segment 是一段连续的 K 线下标区间 [start,end)。缺口把 K 线分成若干连续段。
type segment struct {
	start, end int
}

// segmentsOf 按相邻两根是否首尾相接把 K 线分成连续段。
func segmentsOf(bars []domain.Candle) []segment {
	var segs []segment
	for i := range bars {
		if i == 0 || bars[i].OpenTimeMS != bars[i-1].CloseTimeMS {
			segs = append(segs, segment{start: i, end: i + 1})
		} else {
			segs[len(segs)-1].end = i + 1
		}
	}
	return segs
}

// niceStepAtLeast 返回不小于 desired 的最小规整步长（1、2、5 乘 10 的幂）。
func niceStepAtLeast(desired int64) int64 {
	if desired < 1 {
		return 1
	}
	p := int64(1)
	for desired/p >= 10 {
		p *= 10
	}
	var n int64
	switch {
	case desired <= p:
		n = 1
	case desired <= 2*p:
		n = 2
	case desired <= 5*p:
		n = 5
	default:
		n = 10
	}
	return n * p
}

// niceStepBelow 返回下一个更小的规整步长，最小为 1 个定点单位。
func niceStepBelow(step int64) int64 {
	if step <= 1 {
		return 1
	}
	p := int64(1)
	for step/(p*10) > 0 {
		p *= 10
	}
	switch step / p {
	case 5:
		return 2 * p
	case 2:
		return p
	default:
		if p == 1 {
			return 1
		}
		return 5 * (p / 10)
	}
}

// niceStepAbove 返回下一个更大的规整步长：1、2、5 依次到 2、5、10 乘 10 的幂。
func niceStepAbove(step int64) int64 {
	p := int64(1)
	for step/(p*10) > 0 {
		p *= 10
	}
	switch step / p {
	case 1:
		return 2 * p
	case 2:
		return 5 * p
	default:
		return 10 * p
	}
}

// decimalsFor 返回能表示步长的最少小数位，至少 2 位、至多 8 位。
func decimalsFor(step int64) int {
	for d := 2; d <= 8; d++ {
		if step%pow10[8-d] == 0 {
			return d
		}
	}
	return 8
}

// Grid 是一条横向刻度线：绘图区内的像素高度与纵轴标签。
type Grid struct {
	Y      int
	LabelY int
	Label  string
}

// axis 是一条纵轴：绘图区对应的数据上下界、刻度线与标签。上下界与刻度值用大整数保存，
// 上限附近的值（如恰为 92233720368.54775807 的净值）在上端补刻度时不会被 int64 截断。
type axis struct {
	lo, hi   *big.Int
	plotY    int
	plotH    int
	decimals int
	grids    []Grid
}

// newAxis 为 [lo,hi] 的数据建纵轴，返回时已附带刻度线与标签。刻度是规整的：相邻两条相差一个步长，
// 步长是 1、2、5 乘 10 的幂，共 4 至 8 条；标签的小数位足以区分相邻刻度，至少 2 位、至多 8 位。
// 纵轴范围是首末两条刻度之间的闭区间：数据下界落在两条刻度之间时向下补一条，上界同理，
// 所以全部数据都落在范围之内，相等的值得到相等的像素。
// 退化情形：区间小于 3 个定点单位时步长已是最小单位，只有 2 至 3 条刻度，落在绘图区正中附近。
func newAxis(lo, hi domain.Fixed, plotY, plotH int) axis {
	loData, hiData := big.NewInt(int64(lo)), big.NewInt(int64(hi))
	a := axis{lo: loData, hi: hiData, plotY: plotY, plotH: plotH, decimals: 2}
	if hiData.Cmp(loData) <= 0 {
		a.grids = []Grid{{Y: a.y(a.lo), Label: Decimals(lo, 2)}}
		return a
	}
	step := niceStepAtLeast(new(big.Int).Sub(hiData, loData).Div(new(big.Int).Sub(hiData, loData), big.NewInt(5)).Int64())
	first, last := tickRange(loData, hiData, step)
	count := new(big.Int).Sub(last, first).Int64() + 1
	for count < 4 && step > 1 {
		step = niceStepBelow(step)
		first, last = tickRange(loData, hiData, step)
		count = new(big.Int).Sub(last, first).Int64() + 1
	}
	// 区间只有几个定点单位时步长已是最小单位，条数仍可能超过 8：改用更大的步长压回去。
	for count > 8 {
		step = niceStepAbove(step)
		first, last = tickRange(loData, hiData, step)
		count = new(big.Int).Sub(last, first).Int64() + 1
	}
	a.decimals = decimalsFor(step)
	stepB := big.NewInt(step)
	a.lo = new(big.Int).Mul(first, stepB)
	a.hi = new(big.Int).Mul(last, stepB)
	for idx := new(big.Int).Set(first); idx.Cmp(last) <= 0; idx.Add(idx, big.NewInt(1)) {
		v := new(big.Int).Mul(idx, stepB)
		a.grids = append(a.grids, Grid{Y: a.y(v), Label: decimalsBig(v, a.decimals)})
	}
	return a
}

// labelWidth 返回纵轴标签按字符数估算的像素宽度：11 像素字体下数字与小数点约 6.2 像素一个。只用整数。
func (a axis) labelWidth() int {
	widest := 0
	for _, g := range a.grids {
		if len(g.Label) > widest {
			widest = len(g.Label)
		}
	}
	return widest * 62 / 10
}

// leftMarginFor 给几张图的纵轴标签留出左边距：至少是最宽标签加 14 像素，不小于 leftMargin。
// 三张图共用同一个值，才能上下对齐。
func leftMarginFor(axes ...axis) int {
	left := leftMargin
	for _, a := range axes {
		if need := a.labelWidth() + 14; need > left {
			left = need
		}
	}
	return left
}

// tickRange 给出步长为 step 时纵轴首末两条刻度的序号（刻度值等于序号乘 step）：
// 先取落在 [lo,hi] 内的刻度，两端没有刻度贴住数据时各向外补一条。
func tickRange(lo, hi *big.Int, step int64) (first, last *big.Int) {
	s := big.NewInt(step)
	first, last = ceilIndex(lo, s), floorIndex(hi, s)
	if new(big.Int).Mul(first, s).Cmp(lo) > 0 {
		first.Sub(first, big.NewInt(1))
	}
	if new(big.Int).Mul(last, s).Cmp(hi) < 0 {
		last.Add(last, big.NewInt(1))
	}
	return first, last
}

// ceilIndex 返回不小于 x/s 的最小整数（s 为正）。
func ceilIndex(x, s *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(x, s, new(big.Int))
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// floorIndex 返回不大于 x/s 的最大整数（s 为正）。
func floorIndex(x, s *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(x, s, new(big.Int))
	if r.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	return q
}

// y 把数据值映射到绘图区的整数像素：纵轴下界落在底边、上界落在顶边。
// 先在定点域相减，再用精确有理数相除并四舍五入；相等的值必得相等的像素。
func (a axis) y(v *big.Int) int {
	span := new(big.Int).Sub(a.hi, a.lo)
	if span.Sign() <= 0 {
		return a.plotY + a.plotH/2
	}
	d := new(big.Int).Sub(v, a.lo)
	if d.Sign() < 0 {
		d.SetInt64(0)
	}
	if d.Cmp(span) > 0 {
		d.Set(span)
	}
	num := d.Mul(d, big.NewInt(int64(a.plotH)))
	q, r := num.QuoRem(num, span, new(big.Int))
	if r.Lsh(r, 1).Cmp(span) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	return a.plotY + a.plotH - int(q.Int64())
}

// decimalsBig 把大整数定点值写成 d 位小数（1 至 8 位）：整数部分与小数部分分别取，不经过 int64，
// 上限附近补出的刻度也能完整写出。
func decimalsBig(v *big.Int, d int) string {
	abs := new(big.Int).Abs(v)
	q, r := new(big.Int).QuoRem(abs, big.NewInt(100_000_000), new(big.Int))
	r.Div(r, big.NewInt(pow10[8-d]))
	s := fmt.Sprintf("%s.%0*d", q.String(), d, r.Int64())
	if v.Sign() < 0 {
		return "-" + s
	}
	return s
}

// series 是与 K 线下标对齐的三条序列，抽样时用来保留桶内的极值。
type series struct {
	close, equity, drawdown []domain.Fixed
}

// Sample 返回抽样后保留的 K 线下标（升序、无重复）。K 线不超过 2000 根时恒等。
//
// 抽样是确定性的，只用整数运算并保极值：桶宽为「根数除以 1000 向上取整」个根序号；
// 在每个连续段内分桶，桶不跨缺口；每个桶保留第一根与最后一根，以及收盘价、净值、回撤
// 各自在桶内的最小值与最大值所在的根（并列取序号最小的）；最后并入 anchors。
// 常规点每桶至多 8 个，锚点全部保留。
func Sample(bars []domain.Candle, s series, anchors []int) []int {
	n := len(bars)
	if n <= sampleThreshold {
		idx := make([]int, n)
		for i := range idx {
			idx[i] = i
		}
		return idx
	}
	w := (n + sampleBuckets - 1) / sampleBuckets
	kept := make(map[int]bool)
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
	out := make([]int, 0, len(kept))
	for i := 0; i < n; i++ {
		if kept[i] {
			out = append(out, i)
		}
	}
	return out
}

// BucketWidth 返回抽样时的桶宽（根数），图注用。
func BucketWidth(n int) int { return (n + sampleBuckets - 1) / sampleBuckets }
