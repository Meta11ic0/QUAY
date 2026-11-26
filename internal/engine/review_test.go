package engine

import (
	"testing"

	"example.com/quay/internal/domain"
)

// 本文件是 S2 复核后补充的用例：钉住复核中发现未被测试覆盖的接线与行为边界。

// 区间外的信号须由加载器预先判定；未判定却落在区间外的行在构造引擎时被拒绝，
// 使「开盘前那一步取不到信号」成为引擎自己的不变量。
func TestNewRejectsUndecidedOutsideWindow(t *testing.T) {
	bars := flat(3, "100")
	_, err := New(sigCfg(), nil, denseWin(bars), []domain.Signal{sigAt("t", "s", ms(0)-1, "1")})
	wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "未判定")
	_, err = New(sigCfg(), nil, denseWin(bars), []domain.Signal{sigAt("t", "s", ms(3)+1, "1")})
	wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "未判定")
}

// 加载器已判定的行（区间外、重复）由引擎原样放行，不重新判定，也不重复成交。
func TestPreDecidedRowsPassThrough(t *testing.T) {
	bars := goldenBars()
	// 行序按可用时刻升序，与加载器的输出一致。
	rows := []domain.Signal{
		sig("t", "a", 1, "1"),
		// 文本不同、值相同的重复行：加载器判为 duplicate。
		{Source: "t", ID: "a", EventTimeMS: ms(1), AvailableAtMS: ms(1), Target: fx("1.0"), Result: domain.ResultDuplicate},
		// 晚于区间终点的信号：加载器判为 outside_window，引擎不因其落在区间外而拒绝。
		{Source: "t", ID: "late", EventTimeMS: ms(9), AvailableAtMS: ms(9), Target: fx("1"), Result: domain.ResultOutsideWindow},
	}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if nth(t, res.Signals, 1).Result != domain.ResultDuplicate || nth(t, res.Signals, 2).Result != domain.ResultOutsideWindow {
		t.Fatalf("已判定的行应原样放行: %+v", res.Signals)
	}
	if nth(t, res.Signals, 0).Result != domain.ResultAccepted || len(res.Orders) != 1 || len(res.Fills) != 1 {
		t.Fatalf("重复行不应重复成交: %+v / %v", res.Orders, fillsAt(res))
	}
}

// 舍入方向在引擎里的接线。舍入矩阵在算术层，黄金样本又恰好整除，
// 这里用一组处处需要取整的输入钉住：买入名义额向上、手续费向上、持仓市值向下。
func TestRoundingWiringInEngine(t *testing.T) {
	bars := flat(4, "100.03")
	cfg := sigCfg(func(c *Config) { c.SlippageBPS = 5; c.FeeBPS = 10 })
	rows := []domain.Signal{sig("t", "buy", 0, "0.12345678"), sig("t", "sell", 2, "0")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 2 {
		t.Fatalf("应有两次成交: %v", fillsAt(res))
	}
	buy, sell := nth(t, res.Fills, 0), nth(t, res.Fills, 1)
	// 买价 100.03×1.0005=100.080015 向上取到 0.01 的整数倍；名义额与手续费向上。
	wantStr(t, "买价", str(buy.Price), "100.09000000")
	wantStr(t, "买入名义额", str(buy.Notional), "12.35678912")
	wantStr(t, "买入手续费", str(buy.Fee), "0.01235679")
	wantStr(t, "买入后现金", str(buy.CashAfter), "987.63085409")
	// 持仓市值 100.03×0.12345678=12.3493817034 向下取整。
	wantStr(t, "买入后净值", str(nth(t, res.Equity, 1).Equity), "999.98023579")
	// 卖价 100.03×0.9995=99.979985 向下取到 0.01 的整数倍；名义额向下、手续费向上。
	wantStr(t, "卖价", str(sell.Price), "99.97000000")
	wantStr(t, "卖出名义额", str(sell.Notional), "12.34197429")
	wantStr(t, "卖出手续费", str(sell.Fee), "0.01234198")
	wantStr(t, "卖出后现金", str(sell.CashAfter), "999.96048640")
	wantStr(t, "期末净值", str(res.Summary.FinalEquity), "999.96048640")
}

// 成交计算里的溢出分支：名义额超出定点范围时报内部错误，不回绕、不成交。
// 数量与价格各取 1e6 时精确名义额 1.01e12 超出定点上限（约 9.22e10），
// 所以走的是溢出分支而不是 insufficient_cash；若用 int64 直乘，会回绕成约 194 元而静默误成交。
func TestOverflowNotionalInAttempt(t *testing.T) {
	// 买入名义额越界。
	bars := flat(3, "1000000")
	cfg := sigCfg(func(c *Config) { c.MaxPosition = fx("2000000") })
	rows := []domain.Signal{sig("t", "big", 1, "1000000")}
	_, err := runCfg(t, cfg, nil, denseWin(bars), rows, bars, StopCompleted)
	wantFault(t, err, domain.FaultInternal, domain.ReasonFixedPointOverflow, "超出 8 位定点范围")
	if domain.ExitCodeOf(err) != 4 {
		t.Fatalf("买入名义额越界应退 4: %d", domain.ExitCodeOf(err))
	}

	// 卖出名义额越界：先以 1e6 的数量在低价买入，再在高价卖出。
	rise := []domain.Candle{candleAt(0, "10"), candleAt(1, "10"), candleAt(2, "10"), candleAt(3, "1000000")}
	cfg = sigCfg(func(c *Config) {
		c.MaxPosition = fx("2000000")
		c.InitialCash = fx("1000000000")
		c.FeeBPS, c.SlippageBPS = 10, 5
	})
	rows = []domain.Signal{sig("t", "buy", 0, "1000000"), sig("t", "sell", 2, "0")}
	e, err := New(cfg, nil, denseWin(rise), rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rise[:3] {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	// 出错后引擎不再返回账本，这里直接看内部状态：越界发生在卖出，此前只有一笔买入成交。
	if len(e.fills) != 1 {
		t.Fatalf("卖出之前应只有一笔买入成交: %d", len(e.fills))
	}
	wantFault(t, e.OnBar(rise[3]), domain.FaultInternal, domain.ReasonFixedPointOverflow, "超出 8 位定点范围")
	if len(e.fills) != 1 {
		t.Fatalf("卖出名义额越界不得成交: %d", len(e.fills))
	}
}

// 信号级判定优先级：缺口检查先于目标校验。落在缺口内的信号即使超限也记 gap_skipped，
// 不会被记成 rejected/target_limit；可用时刻相同的两条各自判定。
func TestGapCheckPrecedesTargetValidation(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "100"), candleAt(3, "100")}
	rows := []domain.Signal{
		sigAt("t", "over", ms(2)+30000, "5"), // 超过 max_position_base=1
		sigAt("t", "ok", ms(2)+30000, "1"),
	}
	res := mustRun(t, sigCfg(), nil, sparseWin(ms(0), ms(5)), rows, bars)
	for i, s := range res.Signals {
		if s.Result != domain.ResultGapSkipped || s.Reason != "" {
			t.Errorf("缺口内的第 %d 条信号应记 gap_skipped: %+v", i, s)
		}
	}
	if len(res.Orders) != 0 {
		t.Fatalf("缺口内的信号不应进入席位: %+v", res.Orders)
	}
}

// 引擎出错后进入失败态：账本可能含本根成交却缺净值行，之后不得再喂入 K 线、收尾或取结果。
func TestEngineFailedState(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "120"), candleAt(1, "120"), candleAt(2, "120"), candleAt(3, "200")}
	cfg := sigCfg(func(c *Config) { c.InitialCash = fx("92233720368.54775807"); c.FeeBPS = 10; c.SlippageBPS = 5 })
	e, err := New(cfg, nil, denseWin(bars), []domain.Signal{sig("t", "buy", 1, "0.01")})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range bars[:3] {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	wantFault(t, e.OnBar(bars[3]), domain.FaultInternal, domain.ReasonFixedPointOverflow, "超出 8 位定点范围")
	wantFault(t, e.OnBar(bars[3]), domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")
	wantFault(t, e.Finish(StopCompleted), domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")
	if _, err := e.Result(); err == nil {
		t.Fatal("失败态下不得返回账本")
	} else {
		wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")
	}

	// 数据契约错误同样使引擎进入失败态。
	e, _ = New(sigCfg(), nil, Window{FromMS: ms(0), ToMS: ms(4)}, nil)
	if err := e.OnBar(candleAt(0, "100")); err != nil {
		t.Fatal(err)
	}
	wantFault(t, e.OnBar(candleAt(2, "100")), domain.FaultInput, "dense_gap", "缺根")
	wantFault(t, e.Finish(StopCompleted), domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")

	// 收尾时才发现 dense 尾段缺根：同样进入失败态。
	e, _ = New(sigCfg(), nil, Window{FromMS: ms(0), ToMS: ms(5)}, nil)
	for _, c := range flat(3, "100") {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	wantFault(t, e.Finish(StopCompleted), domain.FaultInput, "dense_tail_gap", "缺根")
	wantFault(t, e.Finish(StopCompleted), domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")
	if _, err := e.Result(); err == nil {
		t.Fatal("失败态下不得返回账本")
	}
	// Result 内部出错后置位的那一处，在合法配置下不可达（能走到那里的算术错误会先在 OnBar 里出现），
	// 置位逻辑由同一份代码路径承担，不单独构造用例。
}
