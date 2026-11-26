package report

import (
	"fmt"
	"strconv"
	"strings"

	"example.com/quay/internal/domain"
)

// 表头逐字取自设计书第 6 节。字段中不会出现逗号、引号或换行，
// 因此直接拼接即符合 CSV：LF 行尾，末行有换行，零行时只有表头。
const (
	signalsHeader = "source,id,event_time_ms,available_at_ms,target_base,result,reason\n"
	ordersHeader  = "source,signal_id,target_base,side,qty,status,reason,zero_volume_skips\n"
	fillsHeader   = "source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after\n"
	equityHeader  = "bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown\n"
)

// SignalsCSV 渲染 signals.csv。
func SignalsCSV(rows []domain.Signal) []byte {
	var b strings.Builder
	b.WriteString(signalsHeader)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,%s,%s\n", r.Source, r.ID,
			strconv.FormatInt(r.EventTimeMS, 10), strconv.FormatInt(r.AvailableAtMS, 10),
			r.Target, r.Result, r.Reason)
	}
	return []byte(b.String())
}

// OrdersCSV 渲染 orders.csv。
func OrdersCSV(rows []domain.Order) []byte {
	var b strings.Builder
	b.WriteString(ordersHeader)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,%s,%s,%s\n", r.Source, r.SignalID, r.Target, r.Side, r.Qty,
			r.Status, r.Reason, strconv.FormatInt(r.ZeroVolumeSkips, 10))
	}
	return []byte(b.String())
}

// FillsCSV 渲染 fills.csv。
func FillsCSV(rows []domain.Fill) []byte {
	var b strings.Builder
	b.WriteString(fillsHeader)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s\n", r.Source, r.SignalID, r.Side, r.Qty,
			r.Price, r.Notional, r.Fee,
			strconv.FormatInt(r.ModeledFillTimeMS, 10), strconv.FormatInt(r.RecordedAtMS, 10),
			r.CashAfter, r.PositionAfter)
	}
	return []byte(b.String())
}

// EquityCSV 渲染 equity.csv，同一根 K 线只写一条。
func EquityCSV(rows []domain.Equity) []byte {
	var b strings.Builder
	b.WriteString(equityHeader)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,%s,%s\n",
			strconv.FormatInt(r.BarOpenTimeMS, 10), strconv.FormatInt(r.AvailableAtMS, 10),
			r.Close, r.Cash, r.Position, r.Equity, r.Drawdown)
	}
	return []byte(b.String())
}
