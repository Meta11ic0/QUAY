package report

// 本文件是独立实现的差分用例。参考实现只依据 RECORD「S3 共识」第 16–20 条的文字逐句写出，
// 由量化席在 S3 实施后复核时独立完成（2026-11-26），不调用被测的内部函数；
// 主 Agent 读取全文核对后并入项目，只随实现的改动做了两处适配：locate 多了区间终点参数
//（区间终点属于尾段缺口），纵轴在极窄跨度也满足条数约定、不再有「已知例外」。
// 全部用例纯内存、种子固定，不读写文件。

import (
	"fmt"
	"math/big"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// ---------------- 参考实现 ----------------

// qzSegs 按连续性分段：相邻两根开盘相差一个周期属于同一段。
func qzSegs(opens []int64) [][2]int {
	var segs [][2]int
	for i := range opens {
		if i == 0 || opens[i]-opens[i-1] != domain.BarMs {
			segs = append(segs, [2]int{i, i})
		} else {
			segs[len(segs)-1][1] = i
		}
	}
	return segs
}

func qzArgext(vals []domain.Fixed, b, e int, wantMin bool) int {
	k := b
	for i := b + 1; i < e; i++ {
		if (wantMin && vals[i] < vals[k]) || (!wantMin && vals[i] > vals[k]) {
			k = i
		}
	}
	return k
}

// qzKept 是共识第 20 条的逐句翻译：桶宽 = ceil(n/1000)；每个连续段内按 w 分桶；
// 每桶保留第一根、最后一根，以及三条序列各自在桶内的最小值与最大值所在的根（并列取序号最小）；并入锚点；升序去重。
// 第二个返回值是每个桶 [b,e) 与桶内常规点个数，用来核对上界。
func qzKept(opens []int64, series [][]domain.Fixed, anchors []int) ([]int, int) {
	n := len(opens)
	if n <= 2000 {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out, 0
	}
	w := (n + 999) / 1000
	regular := map[int]bool{}
	for _, sg := range qzSegs(opens) {
		for b := sg[0]; b <= sg[1]; b += w {
			e := b + w
			if e > sg[1]+1 {
				e = sg[1] + 1
			}
			regular[b], regular[e-1] = true, true
			for _, vals := range series {
				regular[qzArgext(vals, b, e, true)] = true
				regular[qzArgext(vals, b, e, false)] = true
			}
		}
	}
	kept := map[int]bool{}
	for k := range regular {
		kept[k] = true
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
	maxRegular := 0
	for _, sg := range qzSegs(opens) {
		for b := sg[0]; b <= sg[1]; b += w {
			e := b + w
			if e > sg[1]+1 {
				e = sg[1] + 1
			}
			c := 0
			for i := b; i < e; i++ {
				if regular[i] {
					c++
				}
			}
			if c > maxRegular {
				maxRegular = c
			}
		}
	}
	return out, maxRegular
}

var qzPow10 = func() []*big.Int {
	ps := []*big.Int{big.NewInt(1)}
	for i := 0; i < 20; i++ {
		ps = append(ps, new(big.Int).Mul(ps[len(ps)-1], big.NewInt(10)))
	}
	return ps
}()

// qzY 是独立的像素映射：下界在底边、上界在顶边，四舍五入（半数向上），越界夹住。
func qzY(v, alo, ahi *big.Int, plotY, plotH int) int {
	span := new(big.Int).Sub(ahi, alo)
	d := new(big.Int).Sub(v, alo)
	if d.Sign() < 0 {
		d.SetInt64(0)
	}
	if d.Cmp(span) > 0 {
		d.Set(span)
	}
	num := d.Mul(d, big.NewInt(int64(plotH)))
	half := new(big.Int).Rsh(span, 1)
	num.Add(num, half)
	return plotY + plotH - int(new(big.Int).Quo(num, span).Int64())
}

// qzAxisRef 核对一条纵轴的全部性质（共识第 18 条）。返回违规说明。
func qzAxisRef(a axis, lo, hi *big.Int, plotY, plotH int) []string {
	var bad []string
	if hi.Cmp(lo) <= 0 {
		if len(a.grids) != 1 {
			bad = append(bad, fmt.Sprintf("范围为 0 时应只有一条刻度: %d", len(a.grids)))
		} else if strings.ContainsAny(a.grids[0].Label, "NaIF") || a.grids[0].Y != plotY+plotH/2 {
			bad = append(bad, fmt.Sprintf("退化刻度不合法: %+v", a.grids[0]))
		}
		return bad
	}
	// 条数约定：跨度不小于 3 个定点单位时 4 至 8 条；跨度只有 1、2 个单位是退化情形，2 至 3 条。
	spanU := new(big.Int).Sub(hi, lo).Int64()
	n := len(a.grids)
	switch {
	case spanU >= 3 && (n < 4 || n > 8):
		bad = append(bad, fmt.Sprintf("刻度数 %d 不在 4–8", n))
	case spanU < 3 && (n < 2 || n > 3):
		bad = append(bad, fmt.Sprintf("退化区间的刻度数 %d 不在 2–3", n))
	}
	vals := make([]*big.Int, 0, len(a.grids))
	seen := map[string]bool{}
	for i, g := range a.grids {
		if seen[g.Label] {
			bad = append(bad, "标签重复 "+g.Label)
		}
		seen[g.Label] = true
		neg := strings.HasPrefix(g.Label, "-")
		s := strings.TrimPrefix(g.Label, "-")
		w, f, ok := strings.Cut(s, ".")
		if !ok {
			bad = append(bad, "标签没有小数点 "+g.Label)
			continue
		}
		if len(f) < 2 || len(f) > 8 {
			bad = append(bad, fmt.Sprintf("小数位 %d 不在 2–8: %s", len(f), g.Label))
		}
		wi, _ := new(big.Int).SetString(w, 10)
		fi, _ := new(big.Int).SetString(f, 10)
		v := new(big.Int).Mul(wi, qzPow10[8])
		v.Add(v, new(big.Int).Mul(fi, qzPow10[8-len(f)]))
		if neg {
			v.Neg(v)
		}
		vals = append(vals, v)
		// 标签须精确表示刻度值（足以区分相邻刻度）
		if new(big.Int).Mod(new(big.Int).Abs(v), qzPow10[8-len(f)]).Sign() != 0 {
			bad = append(bad, "标签不能精确表示刻度 "+g.Label)
		}
		if i > 0 {
			prev := vals[i-1]
			st := new(big.Int).Sub(v, prev)
			if st.Sign() <= 0 {
				bad = append(bad, "刻度非严格递增 "+g.Label)
			}
			if i > 1 && st.Cmp(new(big.Int).Sub(prev, vals[i-2])) != 0 {
				bad = append(bad, "相邻刻度间距不等 "+g.Label)
			}
		}
	}
	for i := 1; i < len(vals); i++ {
		st := new(big.Int).Sub(vals[i], vals[i-1])
		k := 0
		m := new(big.Int).Abs(st)
		for m.Cmp(big.NewInt(10)) >= 0 && m.Int64()%10 == 0 {
			m.Div(m, big.NewInt(10))
			k++
		}
		if m.Int64() != 1 && m.Int64() != 2 && m.Int64() != 5 {
			bad = append(bad, fmt.Sprintf("步长 %s 不是 1/2/5×10^k", st))
		}
	}
	first, last := vals[0], vals[len(vals)-1]
	if first.Cmp(lo) > 0 || last.Cmp(hi) < 0 {
		bad = append(bad, "范围没包住数据")
	}
	st := new(big.Int).Sub(last, first)
	st.Div(st, big.NewInt(int64(len(vals)-1)))
	if new(big.Int).Add(first, st).Cmp(lo) <= 0 {
		bad = append(bad, "下端多补了刻度")
	}
	if new(big.Int).Sub(last, st).Cmp(hi) >= 0 {
		bad = append(bad, "上端多补了刻度")
	}
	for i, g := range a.grids {
		if want := qzY(vals[i], first, last, plotY, plotH); g.Y != want {
			bad = append(bad, fmt.Sprintf("第 %d 条刻度像素 %d 应为 %d", i, g.Y, want))
			break
		}
	}
	if a.grids[0].Y != plotY+plotH || a.grids[len(a.grids)-1].Y != plotY {
		bad = append(bad, "两端没落在底边/顶边")
	}
	for _, v := range []*big.Int{lo, hi, first, last} {
		y := qzY(v, first, last, plotY, plotH)
		if y != a.y(v) {
			bad = append(bad, fmt.Sprintf("像素映射不符: %s -> %d (ref %d)", v, a.y(v), y))
			break
		}
	}
	// 数据上下界须落在绘图区内（不要求贴边：下界落在两条刻度之间时向下补了一条）。
	for _, v := range []*big.Int{lo, hi} {
		if y := a.y(v); y < plotY || y > plotY+plotH {
			bad = append(bad, fmt.Sprintf("数据 %s 被映射到绘图区外: %d", v, y))
		}
	}
	// 数据恰在轴端时贴边。
	if first.Cmp(lo) == 0 && a.y(lo) != plotY+plotH {
		bad = append(bad, "下端刻度恰为数据下界却没有落在底边")
	}
	if last.Cmp(hi) == 0 && a.y(hi) != plotY {
		bad = append(bad, "上端刻度恰为数据上界却没有落在顶边")
	}
	// 映射单调不减（值越大像素越小）。
	prevY := a.y(first)
	for k := 0; k <= 64; k++ {
		v := new(big.Int).Add(first, new(big.Int).Div(new(big.Int).Mul(st, big.NewInt(int64(k))), big.NewInt(64)))
		if yy := a.y(v); yy > prevY {
			bad = append(bad, "像素映射不单调")
			break
		} else {
			prevY = yy
		}
	}
	return bad
}

// ---------------- 数据生成 ----------------

func qzOpens(n int, pattern string, rng *rand.Rand) []int64 {
	opens := make([]int64, n)
	m := int64(0)
	for i := 0; i < n; i++ {
		switch pattern {
		case "dense":
		case "one-mid":
			if i == n/2 {
				m += 37
			}
		case "every-7":
			if i%7 == 0 && i > 0 {
				m++
			}
		case "every-45":
			if i%45 == 0 && i > 0 {
				m += 3
			}
		case "singles":
			if i > 0 {
				m++
			}
		case "random-10pct":
			if i > 0 && rng.Intn(10) == 0 {
				m += int64(1 + rng.Intn(20))
			}
		case "random-40pct":
			if i > 0 && rng.Intn(5) < 2 {
				m += int64(1 + rng.Intn(60))
			}
		}
		opens[i] = 1735689600000 + m*domain.BarMs
		m++
	}
	return opens
}

func qzSeries(kind string, n int, rng *rand.Rand) []domain.Fixed {
	out := make([]domain.Fixed, n)
	switch kind {
	case "random":
		for i := range out {
			out[i] = domain.Fixed(rng.Int63n(1_000_000_000))
		}
	case "ties":
		for i := range out {
			out[i] = domain.Fixed(rng.Intn(7)) * 1000
		}
	case "monotone":
		for i := range out {
			out[i] = domain.Fixed(i) * 3
		}
	case "spiky":
		for i := range out {
			if i%wOf(n) == wOf(n)/2 {
				out[i] = 5_000_000_000
			} else {
				out[i] = domain.Fixed(rng.Intn(1000))
			}
		}
	case "constant":
		for i := range out {
			out[i] = 42
		}
	}
	return out
}

func wOf(n int) int {
	if n <= 2000 {
		return 1
	}
	return (n + 999) / 1000
}

func qzBars(opens []int64, rng *rand.Rand) []domain.Candle {
	bars := make([]domain.Candle, len(opens))
	for i, o := range opens {
		c := domain.Fixed(1000000000 + rng.Int63n(1000000))
		bars[i] = domain.Candle{OpenTimeMS: o, CloseTimeMS: o + domain.BarMs, AvailableAtMS: o + domain.BarMs, Close: c}
	}
	return bars
}

// ---------------- 用例 ----------------

func TestDiffSampling(t *testing.T) {
	rng := rand.New(rand.NewSource(20261126))
	cases, keepts := 0, 0
	maxRegular := 0
	var bucketOver []string
	// 根数不超过两万时跑满整张矩阵（24 种根数 × 7 种缺口形态 × 5 种序列形态 × 4 种锚点密度）；
	// 更大的根数只保留三种缺口形态、两种序列形态与三种锚点密度，耗时从五十多秒降到几秒。
	sizes := []int{1999, 2000, 2001, 2002, 2003, 2004, 2005, 2010, 2025, 2500, 2999, 3000, 3001, 3999, 4000, 4001,
		5999, 6000, 6001, 8001, 9999, 10000, 10001, 20001, 44640, 44641, 100000, 100001}
	for _, n := range sizes {
		patterns := []string{"dense", "one-mid", "every-7", "every-45", "singles", "random-10pct", "random-40pct"}
		kinds := []string{"random", "ties", "monotone", "spiky", "constant"}
		anchorKinds := []string{"none", "sparse", "dense", "all"}
		if n > 20001 {
			patterns = []string{"dense", "every-45", "random-10pct"}
			kinds = []string{"random", "ties"}
			anchorKinds = []string{"none", "sparse", "all"}
		}
		for _, pattern := range patterns {
			opens := qzOpens(n, pattern, rng)
			bars := qzBars(opens, rng)
			closeS := make([]domain.Fixed, n)
			for i := range closeS {
				closeS[i] = bars[i].Close
			}
			for _, sk := range kinds {
				eq := qzSeries(sk, n, rng)
				dd := qzSeries(sk, n, rng)
				for _, ak := range anchorKinds {
					var anchors []int
					switch ak {
					case "sparse":
						for i := 0; i < n; i += 251 {
							anchors = append(anchors, i)
						}
					case "dense":
						for i := 0; i < n; i += 3 {
							anchors = append(anchors, i)
						}
					case "all":
						for i := 0; i < n; i++ {
							anchors = append(anchors, i)
						}
					}
					got := Sample(bars, series{close: closeS, equity: eq, drawdown: dd}, anchors)
					want, mr := qzKept(opens, [][]domain.Fixed{closeS, eq, dd}, anchors)
					cases++
					keepts += len(got)
					if mr > maxRegular {
						maxRegular = mr
					}
					if len(got) != len(want) {
						t.Fatalf("n=%d %s %s %s: 保留数 %d，参考 %d", n, pattern, sk, ak, len(got), len(want))
					}
					for i := range got {
						if got[i] != want[i] {
							t.Fatalf("n=%d %s %s %s: 第 %d 个保留点 %d，参考 %d", n, pattern, sk, ak, i, got[i], want[i])
						}
					}
					// 上界：桶数不超过 1000 加（中段）缺口数；常规点总数不超过 8 乘桶数。
					if n > 2000 {
						w := (n + 999) / 1000
						buckets, midGaps := 0, 0
						for si, sg := range qzSegs(opens) {
							if si > 0 {
								midGaps++
							}
							buckets += (sg[1] - sg[0] + w) / w
						}
						if buckets > 1000+midGaps {
							bucketOver = append(bucketOver, fmt.Sprintf("n=%d %s: 桶数 %d > 1000+%d", n, pattern, buckets, midGaps))
						}
						regularTotal := 0
						anchorSet := map[int]bool{}
						for _, a := range anchors {
							anchorSet[a] = true
						}
						for _, i := range got {
							if !anchorSet[i] {
								regularTotal++
							}
						}
						if regularTotal > 8*buckets {
							t.Errorf("n=%d %s: 常规点 %d 超过 8×桶数 %d", n, pattern, regularTotal, buckets)
						}
					}
				}
			}
		}
	}
	t.Logf("抽样差分：%d 个用例逐点一致；单桶常规点最大 %d（上界 8）；保留点合计 %d", cases, maxRegular, keepts)
	if len(bucketOver) > 0 {
		t.Logf("共识文字的上界「桶至多 1000 加缺口数个」在以下形态被超出 1（属共识措辞的差一，代码无错）: %v", bucketOver[:min(5, len(bucketOver))])
	}
}

// 纵轴：固定边界例 + 随机例，核对全部性质。
func TestDiffAxis(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	type sc struct{ lo, hi int64 }
	cases := []sc{
		{10000000000, 12000000000}, {99999819940, 100000000000}, {54000000, 56000000},
		{9223372036852775807 - 200000000, 9223372036852775807}, {100000000000, 100000000000}, {0, 236954},
		{0, 1}, {0, 2}, {0, 3}, {0, 4}, {0, 5}, {0, 6}, {0, 7}, {0, 9}, {0, 10}, {0, 24}, {0, 25}, {0, 100},
		{9223372036854775806, 9223372036854775807}, {0, 9223372036854775807}, {1, 9223372036854775807},
		{500000000, 500000001}, {1, 500000000}, {12345, 12345 + 99999}, {0, 499999999}, {0, 500000000},
	}
	for k := 0; k < 20000; k++ {
		lo := rng.Int63n(1 << 62)
		var span int64
		switch rng.Intn(4) {
		case 0:
			span = int64(rng.Intn(50)) + 1
		case 1:
			span = int64(1 + rng.Intn(1000000))
		case 2:
			span = rng.Int63n(1 << 40)
		default:
			span = rng.Int63n(1 << 62)
		}
		if lo+span < 0 {
			lo = 0
		}
		cases = append(cases, sc{lo, lo + span})
	}
	dist := map[int]int{}
	for _, c := range cases {
		a := newAxis(domain.Fixed(c.lo), domain.Fixed(c.hi), 50, 220)
		dist[len(a.grids)]++
		if problems := qzAxisRef(a, big.NewInt(c.lo), big.NewInt(c.hi), 50, 220); len(problems) > 0 {
			t.Fatalf("lo=%d hi=%d: %v  grids=%+v", c.lo, c.hi, problems, a.grids)
		}
	}
	t.Logf("纵轴：%d 例；刻度数分布 %v", len(cases), dist)
}

// 峰值：与「净值与初始现金的滚动最大值」的独立实现逐根比对。
func TestDiffPeaks(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for trial := 0; trial < 300; trial++ {
		n := 1 + rng.Intn(400)
		init := domain.Fixed(rng.Int63n(1 << 40))
		eq := make([]domain.Equity, n)
		v := init
		for i := range eq {
			if rng.Intn(3) == 0 {
				v += domain.Fixed(rng.Int63n(1 << 30))
			} else {
				v -= domain.Fixed(rng.Int63n(1 << 30))
				if v < 0 {
					v = 0
				}
			}
			eq[i].Equity = v
		}
		res := engine.Result{Equity: eq, Summary: engine.Summary{InitialCash: init}}
		got := peaksOf(res)
		run := init
		for i, p := range eq {
			if p.Equity > run {
				run = p.Equity
			}
			if got[i] != run {
				t.Fatalf("第 %d 根峰值 %s 应为 %s", i, got[i], run)
			}
		}
	}
}

// 落点：与三段判定的独立实现逐例比对。
func TestDiffLocate(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	for trial := 0; trial < 3000; trial++ {
		n := 1 + rng.Intn(40)
		// 随机留出首段、中段与尾段缺口
		m := int64(rng.Intn(5))
		opens := make([]int64, n)
		for i := range opens {
			if i > 0 && rng.Intn(4) == 0 {
				m += int64(1 + rng.Intn(9))
			}
			opens[i] = 1735689600000 + m*domain.BarMs
			m++
		}
		to := opens[n-1] + domain.BarMs + int64(rng.Intn(6))*domain.BarMs
		bars := qzBars(opens, rng)
		gaps := dataset.Gaps(bars[0].OpenTimeMS, to, bars)
		xm := newXMap(gaps, bars, leftMargin)
		slotOf := map[int64]int{}
		for i, b := range bars {
			slotOf[b.OpenTimeMS] = i
		}
		// 参考实现：三段判定加「区间终点属于尾段缺口」。
		check := func(tm int64) {
			x, pos, slot, band := locate(xm, slotOf, gaps, tm, to)
			wantX, wantPos := xm.rightEdge(), posEdge
			wantSlot, wantBand := -1, -1
			if i, ok := slotOf[tm-tm%domain.BarMs]; ok {
				wantX, wantPos, wantSlot = xm.center(i), posSlot, i
			} else {
				for b, g := range gaps {
					if (tm >= g.StartMS && tm < g.EndMS) || (tm == to && g.EndMS == to) {
						wantX, wantPos, wantBand = xm.bandCenter(b), posGap, b
						break
					}
				}
			}
			if x != wantX || pos != wantPos || slot != wantSlot || band != wantBand {
				t.Fatalf("n=%d t=%d: (%d,%s,%d,%d) 应为 (%d,%s,%d,%d)", n, tm, x, pos, slot, band, wantX, wantPos, wantSlot, wantBand)
			}
		}
		// 固定探针：随机时刻几乎取不到恰等于区间终点的值，而那里正是规则的分支所在。
		// 另取终点前后一分钟、每段缺口的两端与端点前一刻、每根 K 线的开盘时刻与前一分钟。
		for _, tm := range []int64{to - domain.BarMs, to, to + domain.BarMs, bars[0].OpenTimeMS - domain.BarMs} {
			check(tm)
		}
		for _, g := range gaps {
			for _, tm := range []int64{g.StartMS, g.StartMS + 1, g.EndMS - 1, g.EndMS} {
				check(tm)
			}
		}
		for _, b := range bars {
			check(b.OpenTimeMS)
			check(b.OpenTimeMS - 1)
		}
		for k := 0; k < 60; k++ {
			tm := bars[0].OpenTimeMS + int64(rng.Intn(int((to-bars[0].OpenTimeMS)/domain.BarMs+3)))*domain.BarMs + int64(rng.Intn(60000))
			check(tm)
		}
	}
}

// 折线与阶梯线：逐点比对独立实现（按连续段切开；单点段成点；阶梯先水平后垂直）。
func TestDiffLines(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	type qzPt struct{ x, y int }
	fmtPts := func(p []qzPt) string {
		parts := make([]string, len(p))
		for i, q := range p {
			parts[i] = strconv.Itoa(q.x) + "," + strconv.Itoa(q.y)
		}
		return strings.Join(parts, " ")
	}
	for trial := 0; trial < 3000; trial++ {
		n := 1 + rng.Intn(60)
		m := int64(0)
		opens := make([]int64, n)
		for i := range opens {
			if i > 0 && rng.Intn(5) == 0 {
				m += int64(1 + rng.Intn(5))
			}
			opens[i] = 1735689600000 + m*domain.BarMs
			m++
		}
		bars := qzBars(opens, rng)
		xm := newXMap(dataset.Gaps(bars[0].OpenTimeMS, opens[n-1]+domain.BarMs, bars), bars, leftMargin)
		segOf := make([]int, n)
		for si, sg := range qzSegs(opens) {
			for i := sg[0]; i <= sg[1]; i++ {
				segOf[i] = si
			}
		}
		kept := make([]int, 0, n)
		for i := 0; i < n; i++ {
			if rng.Intn(3) != 0 {
				kept = append(kept, i)
			}
		}
		ys := make([]int, n)
		for i := range ys {
			ys[i] = rng.Intn(150)
		}
		yf := func(i int) int { return ys[i] }
		lines, dots := polyline(xm, segOf, kept, yf, "x")
		slines, sdots := stepLine(xm, segOf, kept, yf, "x")

		var wantLines, wantStep, wantDots []string
		var cur, curStep []qzPt
		prev := -1
		flush := func() {
			if len(cur) == 1 {
				wantDots = append(wantDots, fmtPts(cur))
				wantStep = append(wantStep, fmtPts(curStep))
			} else if len(cur) > 1 {
				wantLines = append(wantLines, fmtPts(cur))
				wantStep = append(wantStep, fmtPts(curStep))
			}
			cur, curStep = nil, nil
		}
		for _, i := range kept {
			x, y := xm.center(i), ys[i]
			if segOf[i] != prev {
				flush()
				cur = append(cur, qzPt{x, y})
				curStep = append(curStep, qzPt{x, y})
			} else {
				lastY := curStep[len(curStep)-1].y
				cur = append(cur, qzPt{x, y})
				curStep = append(curStep, qzPt{x, lastY}, qzPt{x, y})
			}
			prev = segOf[i]
		}
		flush()
		gotLines := make([]string, len(lines))
		for i, s := range lines {
			gotLines[i] = s.Points
		}
		gotDots := make([]string, len(dots))
		for i, d := range dots {
			gotDots[i] = fmtPts([]qzPt{{d.X, d.Y}})
		}
		gotStep := make([]string, len(slines))
		for i, s := range slines {
			gotStep[i] = s.Points
		}
		if strings.Join(gotLines, "|") != strings.Join(wantLines, "|") || strings.Join(gotDots, "|") != strings.Join(wantDots, "|") {
			t.Fatalf("折线不符:\n got %v %v\nwant %v %v", gotLines, gotDots, wantLines, wantDots)
		}
		var wantStepMulti []string
		singleSteps := 0
		for _, s := range wantStep {
			if strings.Contains(s, " ") {
				wantStepMulti = append(wantStepMulti, s)
			} else {
				singleSteps++
			}
		}
		if strings.Join(gotStep, "|") != strings.Join(wantStepMulti, "|") {
			t.Fatalf("阶梯线不符:\n got %v\nwant %v", gotStep, wantStepMulti)
		}
		// stepLine 自身对单点段返回点（与折线一致）。
		if len(sdots) != singleSteps {
			t.Fatalf("stepLine 的单点段应返回点: got %d want %d", len(sdots), singleSteps)
		}
	}
}

// 横轴：独立公式（槽位宽 = clamp((960-24g)/n, 4, 120)）。
func TestDiffXMap(t *testing.T) {
	rng := rand.New(rand.NewSource(19))
	for trial := 0; trial < 3000; trial++ {
		n := 1 + rng.Intn(3000)
		m := int64(0)
		opens := make([]int64, n)
		for i := range opens {
			if i > 0 && rng.Intn(6) == 0 {
				m += int64(1 + rng.Intn(30))
			}
			opens[i] = 1735689600000 + m*domain.BarMs
			m++
		}
		bars := qzBars(opens, rng)
		to := opens[n-1] + domain.BarMs + int64(rng.Intn(4))*domain.BarMs
		gaps := dataset.Gaps(bars[0].OpenTimeMS, to, bars)
		xm := newXMap(gaps, bars, leftMargin)
		g := len(gaps)
		slot := (960 - 24*g) / n
		if slot < 4 {
			slot = 4
		}
		if slot > 120 {
			slot = 120
		}
		if xm.slotW != slot || xm.plotW != n*slot+g*24 || xm.width() != 84+xm.plotW+40 {
			t.Fatalf("槽位宽/绘图区不符: %d %d (n=%d g=%d)", xm.slotW, xm.plotW, n, g)
		}
		for i := range opens {
			bandsBefore := 0
			for _, gg := range gaps {
				if gg.EndMS <= opens[i] {
					bandsBefore++
				}
			}
			if want := 84 + bandsBefore*24 + i*slot; xm.start[i] != want {
				t.Fatalf("第 %d 根左边缘 %d 应为 %d", i, xm.start[i], want)
			}
		}
		for b, gg := range gaps {
			barsBefore := 0
			for _, o := range opens {
				if o < gg.EndMS {
					barsBefore++
				}
			}
			if want := 84 + b*24 + barsBefore*slot; xm.bandX[b] != want {
				t.Fatalf("色带 %d 左边缘 %d 应为 %d", b, xm.bandX[b], want)
			}
		}
	}
}

// 穷举小跨度并按步长量级抽样更大的跨度：纵轴刻度数在任何跨度下都满足条数约定。
func TestDiffAxisSpanEnumeration(t *testing.T) {
	type key struct{ span int64 }
	over := map[int64][]int64{} // span -> 刻度数越上界的 lo
	under := map[int64][]int64{}
	degenerateOver := map[int64][]int64{} // 跨度只有 1、2 个单位时超过 3 条
	los := []int64{0, 1, 2, 3, 7, 12345, 999999999, 9223372036000000000}
	for span := int64(1); span <= 60000; span++ {
		for _, lo := range los {
			a := newAxis(domain.Fixed(lo), domain.Fixed(lo+span), 50, 220)
			n := len(a.grids)
			switch {
			case span >= 3 && n > 8:
				over[span] = append(over[span], lo)
			case span >= 3 && n < 4:
				under[span] = append(under[span], lo)
			case span < 3 && (n < 2 || n > 3):
				degenerateOver[span] = append(degenerateOver[span], lo)
			}
		}
	}
	// 按步长量级抽样更大的跨度：span = k×10^p 附近的每个值
	for p := 5; p <= 18; p++ {
		base := int64(1)
		for i := 0; i < p; i++ {
			base *= 10
		}
		for k := int64(1); k <= 9; k++ {
			for d := int64(-12); d <= 12; d++ {
				span := k*base + d
				if span <= 0 {
					continue
				}
				for _, lo := range los {
					if lo+span < lo {
						continue
					}
					a := newAxis(domain.Fixed(lo), domain.Fixed(lo+span), 50, 220)
					n := len(a.grids)
					if n > 8 {
						over[span] = append(over[span], lo)
					} else if n < 4 {
						under[span] = append(under[span], lo)
					}
				}
			}
		}
	}
	// 汇总成排好序的跨度清单，只为了在失败时给出可读的证据。
	sortedKeys := func(m map[int64][]int64) []int64 {
		out := make([]int64, 0, len(m))
		for s := range m {
			out = append(out, s)
		}
		for i := 0; i < len(out); i++ {
			for j := i + 1; j < len(out); j++ {
				if out[j] < out[i] {
					out[i], out[j] = out[j], out[i]
				}
			}
		}
		return out
	}
	overSpans, underSpans, degenerate := sortedKeys(over), sortedKeys(under), sortedKeys(degenerateOver)
	t.Logf("小跨度穷举：跨度 1 至 60000 乘 8 个下界，另按步长量级抽样 %d 个跨度", 14*25*8)
	for _, s := range overSpans[:min(5, len(overSpans))] {
		t.Errorf("跨度 %d 个定点单位时刻度数超过 8 条（例如下界 %d）", s, over[s][0])
	}
	for _, s := range underSpans[:min(5, len(underSpans))] {
		t.Errorf("跨度 %d 个定点单位时刻度数少于 4 条（例如下界 %d）", s, under[s][0])
	}
	for _, s := range degenerate[:min(5, len(degenerate))] {
		t.Errorf("退化跨度 %d 个定点单位的刻度数不在 2 至 3 条（例如下界 %d）", s, degenerateOver[s][0])
	}
}
