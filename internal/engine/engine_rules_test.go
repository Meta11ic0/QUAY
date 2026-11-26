package engine

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// wantFault 断言错误的类别、原因码，以及消息含有指定片段。
// 内部错误的原因码只有两个，调用点的细节靠消息片段区分。
func wantFault(t *testing.T, err error, kind domain.FaultKind, reason, msgPart string) {
	t.Helper()
	var f *domain.Fault
	if !errors.As(err, &f) {
		t.Fatalf("应报 *domain.Fault，得到 %T %v", err, err)
	}
	if f.Kind != kind || (reason != "" && f.Reason != reason) {
		t.Fatalf("kind=%d reason=%q（%v），want kind=%d reason=%q", f.Kind, f.Reason, err, kind, reason)
	}
	if !strings.Contains(f.Message, msgPart) {
		t.Fatalf("消息 %q 应含 %q", f.Message, msgPart)
	}
}

// ---- 拒单 ----

func TestRejectBelowMinOrderThenSeatReleased(t *testing.T) {
	bars := flat(6, "100")
	cfg := sigCfg(func(c *Config) { c.MinOrder = fx("0.1") })
	rows := []domain.Signal{sig("t", "small", 1, "0.05"), sig("t", "big", 3, "1")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	o := nth(t, res.Orders, 0)
	if o.Status != domain.OrderRejected || o.Reason != domain.ReasonBelowMinOrder || o.Side != domain.SideBuy || o.Qty.String() != "0.05000000" {
		t.Fatalf("小单应在执行时被拒: %+v", o)
	}
	// 席位已释放：后一条合法信号在 00:02 那根的第 4 步进入席位，00:04 开盘成交。
	if nth(t, res.Orders, 1).Status != domain.OrderFilled || len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(4) {
		t.Fatalf("席位应已释放: %+v / %v", res.Orders, fillsAt(res))
	}
	wantStr(t, "成交后现金", str(nth(t, res.Fills, 0).CashAfter), "897.99000000")
}

func TestRejectInsufficientCash(t *testing.T) {
	bars := flat(3, "100")
	cfg := sigCfg(func(c *Config) { c.InitialCash = fx("100") })
	rows := []domain.Signal{sig("t", "s", 1, "1")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	if nth(t, res.Orders, 0).Status != domain.OrderRejected || nth(t, res.Orders, 0).Reason != domain.ReasonInsufficientCash {
		t.Fatalf("现金不足应拒单: %+v", nth(t, res.Orders, 0))
	}
}

// 现金恰好够的边界：黄金外部配置下 111.10+1.111=112.211，少一个最小单位则拒。
func TestCashExactlyEnough(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1")}
	res := mustRun(t, sigCfg(func(c *Config) { c.InitialCash = fx("112.21100000") }), nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 1 || nth(t, res.Fills, 0).CashAfter.String() != "0.00000000" {
		t.Fatalf("现金恰好够时应成交且现金为 0: %+v", res.Fills)
	}
	res = mustRun(t, sigCfg(func(c *Config) { c.InitialCash = fx("112.21099999") }), nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 0 || nth(t, res.Orders, 0).Reason != domain.ReasonInsufficientCash {
		t.Fatalf("少一个单位应拒单: %+v", res.Orders)
	}
}

// price_zero 与 notional_zero 只有卖出可构造：买入价格与名义额都是向上取整。
func TestRejectPriceZeroAndNotionalZero(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "100"), candleAt(2, "0.01"), candleAt(3, "0.01")}
	// 卖价 0.01×0.99=0.0099，向下取到 0.01 的整数倍得 0。
	rows := []domain.Signal{sig("t", "buy", 0, "1"), sig("t", "sell", 2, "0")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 1 || nth(t, res.Orders, 1).Reason != domain.ReasonPriceZero {
		t.Fatalf("卖价舍成 0 应拒单: %+v", res.Orders)
	}
	wantStr(t, "拒单后持仓不变", str(res.Summary.FinalPosition), "1.00000000")
	// 以 0.01 卖出 0.00000001，名义额向下取整为 0。
	cfg := sigCfg(func(c *Config) { c.SlippageBPS = 0; c.FeeBPS = 0 })
	rows = []domain.Signal{sig("t", "buy", 0, "0.00000001"), sig("t", "sell", 2, "0")}
	res = mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	wantStr(t, "微量买入的名义额", str(nth(t, res.Fills, 0).Notional), "0.00000100")
	if nth(t, res.Orders, 1).Reason != domain.ReasonNotionalZero {
		t.Fatalf("名义额为 0 应拒单: %+v", res.Orders)
	}
}

// ---- 溢出与回绕 ----

// 执行期溢出：初始现金取定点上限，成交后价格上行使净值越界，报内部错误退出 4。
func TestOverflowEquity(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "120"), candleAt(1, "120"), candleAt(2, "120"), candleAt(3, "200")}
	cfg := sigCfg(func(c *Config) { c.InitialCash = fx("92233720368.54775807"); c.FeeBPS = 10; c.SlippageBPS = 5 })
	rows := []domain.Signal{sig("t", "buy", 1, "0.01")}
	_, err := runCfg(t, cfg, nil, denseWin(bars), rows, bars, StopCompleted)
	wantFault(t, err, domain.FaultInternal, domain.ReasonFixedPointOverflow, "超出 8 位定点范围")
	if domain.ExitCodeOf(err) != 4 {
		t.Fatalf("执行期溢出应退出 4，得到 %d", domain.ExitCodeOf(err))
	}
}

// 大额买单：中间值若用 int64 直乘会回绕成负数，与现金比较后误成交，须以现金不足拒绝。
// 数量与价格各取 1e5（名义额 1.01e10 仍在定点范围内；各取 1e6 时名义额本身越界，
// 走的是上例的溢出分支）。
func TestOverflowLargeOrderRejectedByCash(t *testing.T) {
	bars := flat(3, "100000")
	cfg := sigCfg(func(c *Config) { c.MaxPosition = fx("1000000") })
	rows := []domain.Signal{sig("t", "big", 1, "100000")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	if nth(t, res.Orders, 0).Status != domain.OrderRejected || nth(t, res.Orders, 0).Reason != domain.ReasonInsufficientCash {
		t.Fatalf("大额买单应以现金不足拒绝: %+v", nth(t, res.Orders, 0))
	}
}

// close×period 超出 int64：精确算术下给出目标，int64 回绕则判断翻转、不发出信号。
func TestSMAProductBeyondInt64EndToEnd(t *testing.T) {
	bars := []domain.Candle{
		candleAt(0, "46116860184.27387903"), candleAt(1, "46116860184.27387904"),
		candleAt(2, "46116860184.27387904"), candleAt(3, "46116860184.27387904"),
	}
	cfg := smaCfg()
	res := mustRun(t, cfg, smaStrat(t, cfg, "2", "0.01000000"), denseWin(bars), nil, bars)
	if len(res.Signals) != 1 || nth(t, res.Signals, 0).Result != domain.ResultAccepted {
		t.Fatalf("应发出一条被接受的信号: %+v", res.Signals)
	}
	if nth(t, res.Orders, 0).Reason != domain.ReasonInsufficientCash {
		t.Fatalf("高价买入应以现金不足拒绝: %+v", nth(t, res.Orders, 0))
	}
}

// 时间比较的回绕守卫：available_at_ms+latency_ms 会回绕成负数，减法形式不会。
func TestTimeComparisonWrapGuard(t *testing.T) {
	const o0 = int64(9223372036854600000)
	bars := []domain.Candle{
		{OpenTimeMS: o0, CloseTimeMS: o0 + 60000, AvailableAtMS: o0 + 60000, Open: fx("100"), High: fx("100"), Low: fx("100"), Close: fx("100"), Volume: fx("10")},
		{OpenTimeMS: o0 + 60000, CloseTimeMS: o0 + 120000, AvailableAtMS: o0 + 120000, Open: fx("100"), High: fx("100"), Low: fx("100"), Close: fx("100"), Volume: fx("10")},
	}
	cfg := sigCfg(func(c *Config) { c.LatencyMS = 600000 })
	rows := []domain.Signal{sigAt("t", "s", o0+60000, "1")}
	win := Window{FromMS: o0, ToMS: o0 + 120000}
	res := mustRun(t, cfg, nil, win, rows, bars)
	if len(res.Fills) != 0 || nth(t, res.Orders, 0).Status != domain.OrderExpired || nth(t, res.Orders, 0).Reason != domain.ReasonExpiredEnd {
		t.Fatalf("回绕守卫失效，未来信号被成交: %+v / %v", res.Orders, fillsAt(res))
	}
}

// ---- 稀疏缺口 ----

func TestSparseMidGap(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "100"), candleAt(3, "100"), candleAt(4, "100")}
	rows := []domain.Signal{
		// 可用时刻恰等于前根收盘：已是待执行意向，进入缺口时按 gap_cancelled 取消。
		sig("t", "a", 2, "1"),
		// 落在中段缺口 (prev_close, gap_end) 内：gap_skipped。
		sigAt("t", "b", ms(2)+30000, "1"),
		// 恰等于 gap_end：不属缺口，正常处理。
		sig("t", "c", 3, "1"),
	}
	res := mustRun(t, sigCfg(), nil, sparseWin(ms(0), ms(5)), rows, bars)
	if nth(t, res.Signals, 0).Result != domain.ResultAccepted {
		t.Fatalf("a 应已被接受: %+v", nth(t, res.Signals, 0))
	}
	if nth(t, res.Signals, 1).Result != domain.ResultGapSkipped {
		t.Fatalf("b 应记 gap_skipped: %+v", nth(t, res.Signals, 1))
	}
	if nth(t, res.Orders, 0).Status != domain.OrderCancelled || nth(t, res.Orders, 0).Reason != domain.ReasonGapCancelled {
		t.Fatalf("a 的意向应被缺口取消: %+v", nth(t, res.Orders, 0))
	}
	if nth(t, res.Signals, 2).Result != domain.ResultAccepted || nth(t, res.Orders, 1).Status != domain.OrderFilled {
		t.Fatalf("c 应被接受并成交: %+v / %+v", nth(t, res.Signals, 2), nth(t, res.Orders, 1))
	}
	wantStr(t, "c 的成交后现金", str(nth(t, res.Fills, 0).CashAfter), "897.99000000")
	if len(res.Equity) != 4 {
		t.Fatalf("缺失分钟不写净值行，应为 4 行: %d", len(res.Equity))
	}
}

func TestSparseHeadGap(t *testing.T) {
	bars := []domain.Candle{candleAt(2, "100"), candleAt(3, "100")}
	rows := []domain.Signal{
		// 首段 [from_ms, first_open)：含左端点。
		sig("t", "h1", 0, "1"),
		sigAt("t", "h2", ms(1)+30000, "1"),
		// 恰等于首根开盘：正常处理。
		sig("t", "h3", 2, "1"),
	}
	res := mustRun(t, sigCfg(), nil, sparseWin(ms(0), ms(4)), rows, bars)
	if nth(t, res.Signals, 0).Result != domain.ResultGapSkipped || nth(t, res.Signals, 1).Result != domain.ResultGapSkipped {
		t.Fatalf("首段缺口内的信号应记 gap_skipped: %+v", res.Signals)
	}
	if nth(t, res.Signals, 2).Result != domain.ResultAccepted || len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(3) {
		t.Fatalf("首根可用的信号应被接受并在下一根成交: %+v / %v", nth(t, res.Signals, 2), fillsAt(res))
	}
}

func TestSparseTailGap(t *testing.T) {
	bars := flat(4, "100") // 末根收盘于 00:04
	rows := []domain.Signal{
		// 可用时刻恰等于末根收盘：照常接受，其订单终态是被缺口取消而非期末过期。
		sig("t", "x", 4, "1"),
		sigAt("t", "w", ms(4)+30000, "1"),
		sig("t", "y", 5, "1"),
		// 尾段 (last_close, to_ms]：含右端点。
		sig("t", "z", 6, "1"),
	}
	res := mustRun(t, sigCfg(), nil, sparseWin(ms(0), ms(6)), rows, bars)
	if nth(t, res.Signals, 0).Result != domain.ResultAccepted {
		t.Fatalf("x 应被接受: %+v", nth(t, res.Signals, 0))
	}
	if nth(t, res.Orders, 0).Status != domain.OrderCancelled || nth(t, res.Orders, 0).Reason != domain.ReasonGapCancelled {
		t.Fatalf("末根之后的意向应以 gap_cancelled 取消: %+v", nth(t, res.Orders, 0))
	}
	for i := 1; i < 4; i++ {
		if res.Signals[i].Result != domain.ResultGapSkipped {
			t.Errorf("尾段缺口内的第 %d 条信号应记 gap_skipped: %+v", i, res.Signals[i])
		}
	}
}

// 缺口清空策略窗口：清空后需重新暖机；持仓与回撤峰值跨缺口保留。
func TestStrategyWindowResetAtGap(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "101"), candleAt(2, "102"), candleAt(4, "103"), candleAt(5, "104")}
	cfg := smaCfg()
	res := mustRun(t, cfg, smaStrat(t, cfg, "2", "0.01000000"), sparseWin(ms(0), ms(6)), nil, bars)
	if len(res.Signals) != 2 || nth(t, res.Signals, 0).Result != domain.ResultAccepted || nth(t, res.Signals, 1).Result != domain.ResultAccepted {
		t.Fatalf("应发出两条被接受的信号（缺口后重新暖机）: %+v", res.Signals)
	}
	if nth(t, res.Orders, 0).Status != domain.OrderCancelled || nth(t, res.Orders, 0).Reason != domain.ReasonGapCancelled {
		t.Fatalf("缺口前的意向应被取消: %+v", nth(t, res.Orders, 0))
	}
	if nth(t, res.Orders, 1).Status != domain.OrderExpired || nth(t, res.Orders, 1).Reason != domain.ReasonExpiredEnd {
		t.Fatalf("缺口后的意向应期末过期: %+v", nth(t, res.Orders, 1))
	}
	if nth(t, res.Signals, 1).ID != "1735689900000" { // 缺口后第一根（00:04）暖机，第二根（00:05）才发出
		t.Errorf("缺口后应重新暖机，信号 id 不符: %s", nth(t, res.Signals, 1).ID)
	}

	stub := &fnStrat{id: "stub", fn: func(int, domain.Candle, domain.Fixed) strategy.Candidate {
		return strategy.Candidate{Maintain: true}
	}}
	mustRun(t, cfg, stub, sparseWin(ms(0), ms(6)), nil, bars)
	if stub.resets != 1 {
		t.Errorf("进入缺口应清空策略窗口 1 次，得到 %d", stub.resets)
	}
}

func TestGapKeepsPositionAndPeak(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "100"), candleAt(2, "100"), candleAt(4, "90")}
	rows := []domain.Signal{sig("t", "buy", 1, "1")}
	res := mustRun(t, sigCfg(), nil, sparseWin(ms(0), ms(5)), rows, bars)
	last := res.Equity[len(res.Equity)-1]
	wantStr(t, "缺口后的持仓", str(last.Position), "1.00000000")
	wantStr(t, "缺口后的净值", str(last.Equity), "987.99000000")
	// 峰值仍是初始现金 1000：(1000−987.99)/1000。若在缺口处被重置会得到 0.01。
	wantStr(t, "缺口后的回撤", str(last.Drawdown), "0.01201000")
}

// dense 数据遇缺口归输入错误退出 2。经 Load 不可达，这里直接构造。
func TestDenseGapIsDataError(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "100"), candleAt(3, "100")}
	_, err := runCfg(t, sigCfg(), nil, Window{FromMS: ms(0), ToMS: ms(4)}, nil, bars, StopCompleted)
	wantFault(t, err, domain.FaultInput, "dense_gap", "缺根")
	if domain.ExitCodeOf(err) != 2 {
		t.Fatalf("dense 缺口应退出 2，得到 %d", domain.ExitCodeOf(err))
	}
	_, err = runCfg(t, sigCfg(), nil, Window{FromMS: ms(0), ToMS: ms(5)}, nil, flat(3, "100"), StopCompleted)
	wantFault(t, err, domain.FaultInput, "dense_tail_gap", "缺根")
}

// ---- 收尾与守卫 ----

func TestFinishKinds(t *testing.T) {
	bars := flat(3, "100")
	rows := []domain.Signal{sig("t", "s", 2, "1")} // 00:02 那根同刻排除，收尾时仍待执行
	res, err := runCfg(t, sigCfg(), nil, denseWin(bars), rows, bars, StopCompleted)
	if err != nil {
		t.Fatal(err)
	}
	if nth(t, res.Orders, 0).Status != domain.OrderExpired || nth(t, res.Orders, 0).Reason != domain.ReasonExpiredEnd {
		t.Fatalf("正常结束应标 expired/expired_end: %+v", nth(t, res.Orders, 0))
	}
	res, err = runCfg(t, sigCfg(), nil, denseWin(bars), rows, bars, StopInterrupted)
	if err != nil {
		t.Fatal(err)
	}
	if nth(t, res.Orders, 0).Status != domain.OrderCancelled || nth(t, res.Orders, 0).Reason != domain.ReasonSessionInterrupted {
		t.Fatalf("中断应标 cancelled/session_interrupted: %+v", nth(t, res.Orders, 0))
	}
}

func TestEngineGuards(t *testing.T) {
	bars := flat(3, "100")
	e, err := New(sigCfg(), nil, denseWin(bars), nil)
	if err != nil {
		t.Fatal(err)
	}
	// 与上一根重叠的 K 线：内部错误退出 4。
	if err := e.OnBar(bars[0]); err != nil {
		t.Fatal(err)
	}
	err = e.OnBar(bars[0])
	wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "早于上一根收盘")
	if domain.ExitCodeOf(err) != 4 {
		t.Fatalf("重叠 K 线应退出 4，得到 %d", domain.ExitCodeOf(err))
	}

	e, _ = New(sigCfg(), nil, denseWin(bars), nil)
	for _, c := range bars {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Finish(StopCompleted); err != nil {
		t.Fatal(err)
	}
	wantFault(t, e.OnBar(bars[0]), domain.FaultInternal, domain.ReasonEngineInvariant, "收尾")
	wantFault(t, e.Finish(StopCompleted), domain.FaultInternal, domain.ReasonEngineInvariant, "收尾")
}

func newErr(cfg *Config, strat strategy.Strategy, win Window, rows []domain.Signal) error {
	_, err := New(cfg, strat, win, rows)
	return err
}

func TestNewRejectsBadArguments(t *testing.T) {
	win := Window{FromMS: ms(0), ToMS: ms(3)}
	wantFault(t, newErr(nil, nil, win, nil), domain.FaultInternal, domain.ReasonEngineInvariant, "缺少配置")
	wantFault(t, newErr(smaCfg(), nil, win, nil), domain.FaultInternal, domain.ReasonEngineInvariant, "缺少策略实例")
	wantFault(t, newErr(sigCfg(), alwaysStrat("1"), win, nil), domain.FaultInternal, domain.ReasonEngineInvariant, "不应带有策略实例")
	wantFault(t, newErr(sigCfg(), nil, Window{FromMS: ms(3), ToMS: ms(1)}, nil), domain.FaultInternal, domain.ReasonEngineInvariant, "区间非法")
	wantFault(t, newErr(sigCfg(), nil, win, []domain.Signal{sig("t", "b", 2, "1"), sig("t", "a", 1, "1")}),
		domain.FaultInternal, domain.ReasonEngineInvariant, "未按可用时刻升序")
}

// 同刻两条信号按 (source, id) 的 ASCII 字节序决定谁先占席位。
func TestSameInstantOrdering(t *testing.T) {
	bars := flat(4, "100")
	upper := sig("A", "x", 1, "1")
	lower := sig("a", "x", 1, "0.5")
	res := mustRun(t, sigCfg(), nil, denseWin(bars), []domain.Signal{upper, lower}, bars)
	if nth(t, res.Signals, 0).Result != domain.ResultAccepted || nth(t, res.Signals, 1).Result != domain.ResultIgnored {
		t.Fatalf("ASCII 序在前的应占席位: %+v", res.Signals)
	}
	res = mustRun(t, sigCfg(), nil, denseWin(bars), []domain.Signal{lower, upper}, bars)
	if nth(t, res.Signals, 0).Result != domain.ResultAccepted || nth(t, res.Signals, 1).Reason != domain.ReasonPendingLocked {
		t.Fatalf("换序后应由另一条占席位: %+v", res.Signals)
	}
}

// 内置信号的 available_at_ms 取本根可用时刻；可用时刻晚于收盘时成交相应后移。
func TestBuiltInSignalUsesBarAvailableTime(t *testing.T) {
	bars := flat(7, "100")
	for i := range bars {
		bars[i] = withAvailable(bars[i], bars[i].CloseTimeMS+90000)
	}
	cfg := smaCfg()
	res := mustRun(t, cfg, alwaysStrat("0.01"), denseWin(bars), nil, bars)
	if len(res.Signals) != 1 || nth(t, res.Signals, 0).AvailableAtMS != ms(1)+90000 {
		t.Fatalf("内置信号可用时刻应为本根可用时刻: %+v", res.Signals)
	}
	// 历史可用时在 00:02 开盘成交；可用时刻晚 90 秒时须等到 00:03 开盘。
	if len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(3) {
		t.Fatalf("成交应后移到 00:03: %v", fillsAt(res))
	}
	if nth(t, res.Fills, 0).RecordedAtMS != ms(4)+90000 {
		t.Fatalf("记录时刻应为成交根的可用时刻: %d", nth(t, res.Fills, 0).RecordedAtMS)
	}
}

// 两个按构造不可达的拒单原因，由执行纯函数直调钉住字面值。
func TestAttemptUnreachableReasons(t *testing.T) {
	cfg := sigCfg()
	out, err := attempt(cfg, fx("1000"), 0, fx("1"), domain.SideSell, fx("100"))
	if err != nil || out.ok || out.reason != domain.ReasonInsufficientPosition {
		t.Fatalf("卖出超过持仓应拒: %+v %v", out, err)
	}
	see("order_reason", out.reason)
	// 手续费超过名义额只在 fee_bps 远超上限时出现，配置校验不允许，这里直接构造：
	// 滑点为 0、以 1.00 卖出 0.00000001，名义额 0.00000001、手续费 0.00000002。
	bad := sigCfg(func(c *Config) { c.SlippageBPS = 0; c.FeeBPS = 20000 })
	out, err = attempt(bad, fx("1000"), fx("1"), fx("0.00000001"), domain.SideSell, fx("1.00"))
	if err != nil || out.ok || out.reason != domain.ReasonNegativeNetProceeds {
		t.Fatalf("净卖出收入为负应拒: %+v %v", out, err)
	}
	see("order_reason", out.reason)
	// 拒单原因共存时按枚举顺序取前者。
	out, _ = attempt(sigCfg(func(c *Config) { c.MinOrder = fx("0.1") }), fx("1000"), 0, fx("0.05"), domain.SideSell, fx("0.01"))
	if out.reason != domain.ReasonBelowMinOrder {
		t.Fatalf("below_min_order 应先于 price_zero: %+v", out)
	}
	out, _ = attempt(sigCfg(), fx("1000"), fx("1"), fx("0.00000001"), domain.SideSell, fx("0.01"))
	if out.reason != domain.ReasonPriceZero {
		t.Fatalf("price_zero 应先于 notional_zero: %+v", out)
	}
}

// 引擎不改写入参；同一输入连跑两次账本完全一致。
func TestInputsNotMutatedAndRepeatable(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sig("fixture", "sell-1", 3, "0")}
	barsCopy, rowsCopy := append([]domain.Candle(nil), bars...), append([]domain.Signal(nil), rows...)
	a := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if !reflect.DeepEqual(bars, barsCopy) || !reflect.DeepEqual(rows, rowsCopy) {
		t.Fatal("引擎改写了入参")
	}
	b := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("同一输入两次运行的账本不一致")
	}
	// Result 返回副本：改动返回值不影响同一引擎实例再次取出的账本。
	e, err := New(sigCfg(), nil, denseWin(bars), rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range bars {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Finish(StopCompleted); err != nil {
		t.Fatal(err)
	}
	r1, err := e.Result()
	if err != nil {
		t.Fatal(err)
	}
	fillsCopy := append([]domain.Fill(nil), r1.Fills...)
	if len(r1.Fills) == 0 {
		t.Fatal("序列应产生成交")
	}
	r1.Fills[0].CashAfter = 0
	r2, err := e.Result()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r2.Fills, fillsCopy) {
		t.Fatal("改动 Result 的返回值后，同一引擎再次取出的账本被改变")
	}
}

// 零成交：净值恒为初始现金，收益率与回撤为 0，不输出负零。
func TestZeroTrade(t *testing.T) {
	bars := goldenBars()
	res := mustRun(t, sigCfg(), nil, denseWin(bars), nil, bars)
	if len(res.Fills) != 0 || len(res.Orders) != 0 || len(res.Signals) != 0 {
		t.Fatalf("不应有成交、订单或信号: %d/%d/%d", len(res.Fills), len(res.Orders), len(res.Signals))
	}
	wantStr(t, "return_ratio", str(res.Summary.ReturnRatio), "0.00000000")
	wantStr(t, "max_drawdown_ratio", str(res.Summary.MaxDrawdownRatio), "0.00000000")
	wantStr(t, "final_equity", str(res.Summary.FinalEquity), "1000.00000000")
}
