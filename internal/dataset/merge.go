package dataset

import (
	"sort"

	"example.com/quay/internal/domain"
)

// Row 是来源适配器交给数据集的一行：逐行校验已经通过，剩下的只是筛选与合并。
// 适配器只给开盘毫秒与开高低收量，三列时间由数据集一处生成。
type Row struct {
	OpenMS                         int64
	Open, High, Low, Close, Volume domain.Fixed
	// Confirmed 为假表示上游的 confirm 是 "0"（K 线还没结束）。
	Confirmed bool
	// Attempt 是这行出自第几次尝试（证据序号），冲突时指给用户看。
	Attempt int
}

// MergeStats 是合并过程的两个计数，写进 dataset.json。
type MergeStats struct {
	// DuplicatesIgnored 是同键同值被丢弃的多余行数。
	DuplicatesIgnored int64
	// UnconfirmedSkipped 是窗口内被丢弃的未确认行数（窗口外的不计）。
	UnconfirmedSkipped int64
	// UnconfirmedAt 是被丢弃的未确认行的开盘时刻，升序且不重复。
	UnconfirmedAt []int64
}

// Conflict 是同一根 K 线的两个不同版本：先到的是 First，后到的是 Second。
type Conflict struct {
	OpenMS        int64
	First, Second Row
}

// Merge 按冻结的顺序筛选并合并：
//  1. 丢弃窗口外（开盘早于 fromMS 或不早于 toMS）的行，不计数；
//  2. 丢弃未确认的行并计数，只计窗口内的；
//  3. 同键比较开、高、低、收与成交量的解析值：全等只留先到的一份并计重复，
//     不同记下首个冲突；未确认行已在上一步丢弃，不参与冲突判定；
//  4. 按开盘时刻升序，生成 close_time_ms（开盘加一分钟）与 available_at_ms（等于收盘），received_at_ms 留空。
//
// rows 可以是任意顺序：上游新的在前，页内也可能乱序，结果与顺序无关（冲突记的是到达顺序里的第一个）。
func Merge(rows []Row, fromMS, toMS int64) (bars []domain.Candle, stats MergeStats, conflict *Conflict) {
	kept := make(map[int64]*Row)
	unconfirmed := map[int64]bool{}
	for _, r := range rows {
		if r.OpenMS < fromMS || r.OpenMS >= toMS {
			continue
		}
		if !r.Confirmed {
			stats.UnconfirmedSkipped++
			unconfirmed[r.OpenMS] = true
			continue
		}
		prev, seen := kept[r.OpenMS]
		switch {
		case !seen:
			first := r
			kept[r.OpenMS] = &first
		case sameValues(*prev, r):
			stats.DuplicatesIgnored++
		case conflict == nil:
			conflict = &Conflict{OpenMS: r.OpenMS, First: *prev, Second: r}
		}
	}
	for ms := range unconfirmed {
		stats.UnconfirmedAt = append(stats.UnconfirmedAt, ms)
	}
	sort.Slice(stats.UnconfirmedAt, func(i, j int) bool { return stats.UnconfirmedAt[i] < stats.UnconfirmedAt[j] })
	bars = make([]domain.Candle, 0, len(kept))
	for _, r := range kept {
		bars = append(bars, domain.Candle{
			OpenTimeMS: r.OpenMS, CloseTimeMS: r.OpenMS + domain.BarMs, AvailableAtMS: r.OpenMS + domain.BarMs,
			Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume,
		})
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].OpenTimeMS < bars[j].OpenTimeMS })
	return bars, stats, conflict
}

func sameValues(a, b Row) bool {
	return a.Open == b.Open && a.High == b.High && a.Low == b.Low && a.Close == b.Close && a.Volume == b.Volume
}
