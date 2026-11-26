package dataset

import "example.com/quay/internal/domain"

// Gap 是一段连续缺失的分钟槽位，区间为 [StartMS,EndMS)，端点对齐分钟。
// 首段、中段与尾段空缺各算一段。
type Gap struct {
	StartMS int64
	EndMS   int64
}

// Minutes 是这段缺口缺失的分钟槽位数。
func (g Gap) Minutes() int64 { return (g.EndMS - g.StartMS) / domain.BarMs }

// Contains 报告 t 是否落在本段缺口内（左闭右开，与信号「落在缺口区间内」同口径）。
func (g Gap) Contains(t int64) bool { return t >= g.StartMS && t < g.EndMS }

// Gaps 按 [from,to) 的分钟槽位找出没有 K 线的各段。
// 前提与 CountMissing 相同，由 Load 在调用前建立：K 线对齐分钟、开盘时刻严格递增且各不相同、
// 都落在区间内、区间端点对齐分钟。各段分钟数之和等于 CountMissing。
// 报表的缺口色带与数据质量块、加载时定位首个缺口，共用这一份结果。
func Gaps(from, to int64, bars []domain.Candle) []Gap {
	var gaps []Gap
	cursor := from
	for _, b := range bars {
		if b.OpenTimeMS > cursor {
			gaps = append(gaps, Gap{StartMS: cursor, EndMS: b.OpenTimeMS})
		}
		cursor = b.CloseTimeMS
	}
	if cursor < to {
		gaps = append(gaps, Gap{StartMS: cursor, EndMS: to})
	}
	return gaps
}
