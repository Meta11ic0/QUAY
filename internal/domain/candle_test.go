package domain

import "testing"

// goldenBar 返回一根完全合法的 K 线作为变异基准。
func goldenBar() Candle {
	return Candle{
		OpenTimeMS:    1735689660000,
		CloseTimeMS:   1735689720000,
		AvailableAtMS: 1735689720000,
		Open:          Fixed(100_000_000_00),
		High:          Fixed(101_000_000_00),
		Low:           Fixed(100_000_000_00),
		Close:         Fixed(101_000_000_00),
		Volume:        Fixed(1_000_000_000),
	}
}

func TestCandleValidateOK(t *testing.T) {
	b := goldenBar()
	if err := b.Validate(); err != nil {
		t.Fatalf("合法 K 线意外报错: %v", err)
	}
	// available 晚于 close 且 received 已记录的形态同样合法。
	b.AvailableAtMS = 1735689720123
	b.ReceivedAtMS = 1735689720100
	if err := b.Validate(); err != nil {
		t.Fatalf("recorded 形态 K 线意外报错: %v", err)
	}
	// 零成交量合法（S2 的零量开盘语义）。
	b2 := goldenBar()
	b2.Volume = 0
	if err := b2.Validate(); err != nil {
		t.Fatalf("零成交量 K 线意外报错: %v", err)
	}
}

func TestCandleValidateErrors(t *testing.T) {
	cases := []struct {
		desc   string
		mutate func(*Candle)
	}{
		{"open_time 为负", func(c *Candle) { c.OpenTimeMS = -60000; c.CloseTimeMS = 0 }},
		// open_time+60000 回绕为负，且 close_time 恰等于回绕值：只有 close_time 为负这一条能拦住。
		{"close_time 回绕为负", func(c *Candle) { c.OpenTimeMS = 9_223_372_036_854_775_000; c.CloseTimeMS = c.OpenTimeMS + BarMs }},
		{"close_time 为负", func(c *Candle) { c.CloseTimeMS = -60000 }},
		{"周期 59999", func(c *Candle) { c.CloseTimeMS = c.OpenTimeMS + 59999 }},
		{"周期 60001", func(c *Candle) { c.CloseTimeMS = c.OpenTimeMS + 60001 }},
		{"open_time 溢出", func(c *Candle) { c.OpenTimeMS = 9_223_372_036_854_775_000; c.CloseTimeMS = 0 }},
		{"未对齐分钟", func(c *Candle) {
			c.OpenTimeMS = 1735689660001
			c.CloseTimeMS = 1735689720001
			c.AvailableAtMS = 1735689720001
		}},
		{"available 早于 close（未来函数）", func(c *Candle) { c.AvailableAtMS = c.CloseTimeMS - 1 }},
		{"available 早于 received", func(c *Candle) {
			c.ReceivedAtMS = 1735689720500
		}},
		{"open 非正", func(c *Candle) { c.Open = 0 }},
		{"close 非正", func(c *Candle) { c.Close = -1 }},
		{"volume 为负", func(c *Candle) { c.Volume = -1 }},
		{"high 低于 open", func(c *Candle) { c.High = c.Open - 1 }},
		{"high 低于 close", func(c *Candle) { c.High = c.Close - 1 }},
		{"low 高于 open", func(c *Candle) { c.Low = c.Open + 1 }},
		{"low 高于 close", func(c *Candle) { c.Low = c.Close + 1 }},
		{"high 低于 low", func(c *Candle) {
			c.High = Fixed(99_000_000_00)
			c.Low = Fixed(102_000_000_00)
			c.Open = Fixed(99_500_000_00)
			c.Close = Fixed(99_500_000_00)
		}},
	}
	for _, c := range cases {
		b := goldenBar()
		c.mutate(&b)
		if err := b.Validate(); err == nil {
			t.Errorf("%s: 意外通过校验", c.desc)
		}
	}
}
