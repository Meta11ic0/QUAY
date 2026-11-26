package report

import (
	"bytes"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
)

func fx(s string) domain.Fixed { return domain.MustFixed(s) }

func TestCSVHeadersOnly(t *testing.T) {
	got := map[string][]byte{
		"signals.csv": SignalsCSV(nil),
		"orders.csv":  OrdersCSV(nil),
		"fills.csv":   FillsCSV(nil),
		"equity.csv":  EquityCSV(nil),
	}
	headers := map[string]string{
		"signals.csv": "source,id,event_time_ms,available_at_ms,target_base,result,reason\n",
		"orders.csv":  "source,signal_id,target_base,side,qty,status,reason,zero_volume_skips\n",
		"fills.csv":   "source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after\n",
		"equity.csv":  "bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown\n",
	}
	for name, g := range got {
		if !bytes.Equal(g, []byte(headers[name])) {
			t.Errorf("%s 零行时应只有表头，得到 %q", name, g)
		}
	}
}

func TestCSVRowFormat(t *testing.T) {
	cases := []struct {
		desc string
		got  []byte
		want string
	}{
		{"信号行", SignalsCSV([]domain.Signal{{Source: "fixture", ID: "buy-1", EventTimeMS: 1735689660000,
			AvailableAtMS: 1735689660000, Target: fx("1"), Result: domain.ResultAccepted}}),
			"source,id,event_time_ms,available_at_ms,target_base,result,reason\n" +
				"fixture,buy-1,1735689660000,1735689660000,1.00000000,accepted,\n"},
		{"订单行", OrdersCSV([]domain.Order{{Source: "fixture", SignalID: "buy-1", Target: fx("1"),
			Side: domain.SideBuy, Qty: fx("1"), Status: domain.OrderFilled}}),
			"source,signal_id,target_base,side,qty,status,reason,zero_volume_skips\n" +
				"fixture,buy-1,1.00000000,buy,1.00000000,filled,,0\n"},
		{"成交行", FillsCSV([]domain.Fill{{Source: "fixture", SignalID: "buy-1", Side: domain.SideBuy,
			Qty: fx("1"), Price: fx("111.10"), Notional: fx("111.10"), Fee: fx("1.111"),
			ModeledFillTimeMS: 1735689720000, RecordedAtMS: 1735689780000, CashAfter: fx("887.789"),
			PositionAfter: fx("1")}}),
			"source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after\n" +
				"fixture,buy-1,buy,1.00000000,111.10000000,111.10000000,1.11100000,1735689720000,1735689780000,887.78900000,1.00000000\n"},
		{"净值行", EquityCSV([]domain.Equity{{BarOpenTimeMS: 1735689600000, AvailableAtMS: 1735689660000,
			Close: fx("100"), Cash: fx("1000"), Position: fx("0"), Equity: fx("1000"), Drawdown: fx("0")}}),
			"bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown\n" +
				"1735689600000,1735689660000,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n"},
	}
	for _, c := range cases {
		if !bytes.Equal(c.got, []byte(c.want)) {
			t.Errorf("%s:\n got %q\nwant %q", c.desc, c.got, c.want)
		}
	}
}

// 输出不含 CR、引号与负零。
func TestCSVNoCRQuoteOrNegativeZero(t *testing.T) {
	// 文本 -0.00000000 解析出的值是零，格式化后不得再带负号。
	rows := []domain.Signal{{Source: "a", ID: "b", Target: fx("-0.00000000"), Result: domain.ResultRejected,
		Reason: domain.ReasonTargetNegative}}
	out := string(SignalsCSV(rows))
	for _, bad := range []string{"\r", "\"", "-0.00000000"} {
		if strings.Contains(out, bad) {
			t.Errorf("输出不应含 %q: %q", bad, out)
		}
	}
	if !strings.Contains(out, ",0.00000000,rejected,") {
		t.Errorf("零应格式化为 0.00000000: %q", out)
	}
}
