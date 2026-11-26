package engine

import (
	"encoding/json"
	"strconv"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// T0 是 2025-01-01T00:00:00Z，与第 8 节黄金样本同一起点。
const T0 int64 = 1735689600000

func ms(minute int) int64 { return T0 + int64(minute)*60000 }

func fx(s string) domain.Fixed { return domain.MustFixed(s) }

func str(v domain.Fixed) string { return v.String() }

// candleAt 生成一根开盘等于收盘、历史可用时刻的 K 线。
func candleAt(minute int, price string) domain.Candle {
	p := fx(price)
	return domain.Candle{
		OpenTimeMS: ms(minute), CloseTimeMS: ms(minute + 1), AvailableAtMS: ms(minute + 1),
		Open: p, High: p, Low: p, Close: p, Volume: fx("10"),
	}
}

// flat 生成从 00:00 起 n 根开盘等于收盘的连续 K 线。
func flat(n int, price string) []domain.Candle {
	out := make([]domain.Candle, n)
	for i := range out {
		out[i] = candleAt(i, price)
	}
	return out
}

func withVolume(c domain.Candle, vol string) domain.Candle {
	c.Volume = fx(vol)
	return c
}

func withAvailable(c domain.Candle, avail int64) domain.Candle {
	c.AvailableAtMS = avail
	return c
}

// goldenBars 是第 8 节的五根黄金 K 线。
func goldenBars() []domain.Candle {
	mk := func(minute int, o, h, l, cl string) domain.Candle {
		return domain.Candle{
			OpenTimeMS: ms(minute), CloseTimeMS: ms(minute + 1), AvailableAtMS: ms(minute + 1),
			Open: fx(o), High: fx(h), Low: fx(l), Close: fx(cl), Volume: fx("10"),
		}
	}
	return []domain.Candle{
		mk(0, "100", "100", "100", "100"),
		mk(1, "100", "101", "100", "101"),
		mk(2, "110", "110", "110", "110"),
		mk(3, "120", "120", "120", "120"),
		mk(4, "120", "120", "120", "120"),
	}
}

func sigCfg(mut ...func(*Config)) *Config {
	c := &Config{
		Mode: ModeSignals, InitialCash: fx("1000"), MaxPosition: fx("1"),
		QtyStep: fx("0.00000001"), PriceStep: fx("0.01"), MinOrder: fx("0.00000001"),
		FeeBPS: 100, SlippageBPS: 100,
	}
	for _, f := range mut {
		f(c)
	}
	return c
}

func smaCfg(mut ...func(*Config)) *Config {
	c := &Config{
		Mode: ModeStrategy, InitialCash: fx("1000"), MaxPosition: fx("0.01"),
		QtyStep: fx("0.00000001"), PriceStep: fx("0.01"), MinOrder: fx("0.00000001"),
		FeeBPS: 10, SlippageBPS: 5,
	}
	for _, f := range mut {
		f(c)
	}
	return c
}

func sig(source, id string, availMin int, target string) domain.Signal {
	return sigAt(source, id, ms(availMin), target)
}

func sigAt(source, id string, avail int64, target string) domain.Signal {
	return domain.Signal{Source: source, ID: id, EventTimeMS: avail, AvailableAtMS: avail, Target: fx(target)}
}

func denseWin(bars []domain.Candle) Window {
	return Window{FromMS: bars[0].OpenTimeMS, ToMS: bars[len(bars)-1].CloseTimeMS}
}

func sparseWin(from, to int64) Window { return Window{FromMS: from, ToMS: to, Sparse: true} }

// smaStrat 用注册表构造内置均线策略。
func smaStrat(t *testing.T, cfg *Config, period, target string) strategy.Strategy {
	t.Helper()
	s, err := strategy.New(strategy.SMAID,
		[]byte(`{"period":`+period+`,"long_target_base":"`+target+`"}`),
		strategy.Constraints{MaxPosition: cfg.MaxPosition, QtyStep: cfg.QtyStep, MinOrder: cfg.MinOrder}, "strategy")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fnStrat 是按回调给出候选的测试桩策略，并统计缺口清空次数。
type fnStrat struct {
	id     string
	fn     func(k int, c domain.Candle, pos domain.Fixed) strategy.Candidate
	calls  int
	resets int
}

func (s *fnStrat) ID() string { return s.id }

func (s *fnStrat) OnClose(close domain.Fixed, closeMS, availMS int64, pos domain.Fixed) strategy.Candidate {
	k := s.calls
	s.calls++
	return s.fn(k, domain.Candle{CloseTimeMS: closeMS, AvailableAtMS: availMS, Close: close}, pos)
}

func (s *fnStrat) Reset() { s.resets++ }

// Params 返回空参数对象：测试桩不参与配置快照。
func (s *fnStrat) Params() json.RawMessage { return json.RawMessage(`{}`) }

// alwaysStrat 每次收盘都给出同一个目标。
func alwaysStrat(target string) *fnStrat {
	return &fnStrat{id: "stub", fn: func(int, domain.Candle, domain.Fixed) strategy.Candidate {
		return strategy.Candidate{Target: fx(target)}
	}}
}

func runCfg(t *testing.T, cfg *Config, strat strategy.Strategy, win Window, rows []domain.Signal, bars []domain.Candle, stop StopKind) (Result, error) {
	t.Helper()
	e, err := New(cfg, strat, win, rows)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range bars {
		if err := e.OnBar(c); err != nil {
			return Result{}, err
		}
	}
	if err := e.Finish(stop); err != nil {
		return Result{}, err
	}
	res, err := e.Result()
	if err != nil {
		return Result{}, err
	}
	checkInvariants(t, res)
	return res, nil
}

func mustRun(t *testing.T, cfg *Config, strat strategy.Strategy, win Window, rows []domain.Signal, bars []domain.Candle) Result {
	t.Helper()
	res, err := runCfg(t, cfg, strat, win, rows, bars, StopCompleted)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return res
}

// seenEnums 收集全部用例触达过的枚举字面值，由 TestMain 在最后核对。
var seenEnums = map[string]bool{}

func see(kind, v string) {
	if v != "" {
		seenEnums[kind+"="+v] = true
	}
}

// checkInvariants 是引擎用例共用的不变量：accepted 数等于 orders 行数等于各终态之和，
// fills 行数等于 filled 数；摘要计数与账本行数一致；每行现金可由上一行复得。
func checkInvariants(t *testing.T, res Result) {
	t.Helper()
	accepted, term := 0, map[string]int{}
	for _, s := range res.Signals {
		see("result", s.Result)
		see("signal_reason", s.Reason)
		if s.Result == domain.ResultAccepted {
			accepted++
		}
	}
	for _, o := range res.Orders {
		see("status", o.Status)
		see("order_reason", o.Reason)
		term[o.Status]++
	}
	if accepted != len(res.Orders) || len(res.Fills) != term[domain.OrderFilled] {
		t.Fatalf("不变量破坏: accepted=%d orders=%d fills=%d filled=%d",
			accepted, len(res.Orders), len(res.Fills), term[domain.OrderFilled])
	}
	if accepted != term[domain.OrderFilled]+term[domain.OrderRejected]+term[domain.OrderCancelled]+term[domain.OrderExpired] {
		t.Fatalf("订单终态之和 %v 不等于 accepted 数 %d", term, accepted)
	}
	if res.Summary.SignalsCount != int64(len(res.Signals)) || res.Summary.FillsCount != int64(len(res.Fills)) ||
		res.Summary.BarsProcessed != int64(len(res.Equity)) {
		t.Fatalf("摘要计数与账本行数不一致: %+v", res.Summary)
	}
	prev := res.Summary.InitialCash
	for i, f := range res.Fills {
		if i > 0 {
			prev = res.Fills[i-1].CashAfter
		}
		var got domain.Fixed
		if f.Side == domain.SideBuy {
			n, _ := domain.Add(f.Notional, f.Fee)
			got, _ = domain.Sub(prev, n)
		} else {
			n, _ := domain.Sub(f.Notional, f.Fee)
			got, _ = domain.Add(prev, n)
		}
		if got != f.CashAfter {
			t.Fatalf("第 %d 笔成交的 cash_after 无法由上一行复得: %s vs %s", i, got, f.CashAfter)
		}
	}
}

func wantStr(t *testing.T, desc, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %q want %q", desc, got, want)
	}
}

// nth 取账本里的第 i 行。账本比预期短时报失败而不是越界崩溃，
// 这样同包后续用例仍会运行，回归时看到的失败清单才是完整的。
func nth[T any](t *testing.T, xs []T, i int) T {
	t.Helper()
	if i >= len(xs) {
		t.Fatalf("下标 %d 越界：账本只有 %d 行，比预期的短", i, len(xs))
	}
	return xs[i]
}

func fillsAt(res Result) []int64 {
	var out []int64
	for _, f := range res.Fills {
		out = append(out, f.ModeledFillTimeMS)
	}
	return out
}

// ---- 黄金路径：引擎层只断言摘要值与行数，逐格期望在 CLI 层 ----

func TestGoldenExternalSummary(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sig("fixture", "sell-1", 3, "0")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	s := res.Summary
	if len(res.Signals) != 2 || len(res.Orders) != 2 || len(res.Fills) != 2 || len(res.Equity) != 5 {
		t.Fatalf("行数不符: %d/%d/%d/%d", len(res.Signals), len(res.Orders), len(res.Fills), len(res.Equity))
	}
	// 第 8 节的 7 个摘要字面值。
	wantStr(t, "bars_processed", strconv.FormatInt(s.BarsProcessed, 10), "5")
	wantStr(t, "signals_count", strconv.FormatInt(s.SignalsCount, 10), "2")
	wantStr(t, "fills_count", strconv.FormatInt(s.FillsCount, 10), "2")
	wantStr(t, "total_fees", str(s.TotalFees), "2.29900000")
	wantStr(t, "final_equity", str(s.FinalEquity), "1005.40100000")
	wantStr(t, "return_ratio", str(s.ReturnRatio), "0.00540100")
	wantStr(t, "max_drawdown_ratio", str(s.MaxDrawdownRatio), "0.00236954")
	wantStr(t, "final_cash", str(s.FinalCash), "1005.40100000")
	wantStr(t, "final_position", str(s.FinalPosition), "0.00000000")
	wantDD := []string{"0.00000000", "0.00000000", "0.00221100", "0.00000000", "0.00236954"}
	for i, e := range res.Equity {
		wantStr(t, "drawdown["+strconv.Itoa(i)+"]", str(e.Drawdown), wantDD[i])
	}
}

func TestGoldenSMASummary(t *testing.T) {
	bars := goldenBars()
	cfg := smaCfg()
	res := mustRun(t, cfg, smaStrat(t, cfg, "2", "0.01000000"), denseWin(bars), nil, bars)
	s := res.Summary
	if len(res.Signals) != 1 || len(res.Orders) != 1 || len(res.Fills) != 1 || len(res.Equity) != 5 {
		t.Fatalf("行数不符: %d/%d/%d/%d", len(res.Signals), len(res.Orders), len(res.Fills), len(res.Equity))
	}
	// 内置路径的摘要推导值。
	wantStr(t, "total_fees", str(s.TotalFees), "0.00120060")
	wantStr(t, "final_cash", str(s.FinalCash), "998.79819940")
	wantStr(t, "final_position", str(s.FinalPosition), "0.01000000")
	wantStr(t, "final_equity", str(s.FinalEquity), "999.99819940")
	wantStr(t, "return_ratio", str(s.ReturnRatio), "-0.00000180")
	wantStr(t, "max_drawdown_ratio", str(s.MaxDrawdownRatio), "0.00000180")
	wantEq := []string{"1000.00000000", "1000.00000000", "1000.00000000", "999.99819940", "999.99819940"}
	wantDD := []string{"0.00000000", "0.00000000", "0.00000000", "0.00000180", "0.00000180"}
	for i, e := range res.Equity {
		wantStr(t, "equity["+strconv.Itoa(i)+"]", str(e.Equity), wantEq[i])
		wantStr(t, "drawdown["+strconv.Itoa(i)+"]", str(e.Drawdown), wantDD[i])
	}
	// 内置信号的字段与成交的模拟、记录时刻。
	sg := nth(t, res.Signals, 0)
	if sg.Source != "sma-target-v1" || sg.ID != strconv.FormatInt(ms(1), 10) ||
		sg.EventTimeMS != ms(2) || sg.AvailableAtMS != ms(2) || sg.Result != domain.ResultAccepted {
		t.Fatalf("内置信号字段不符: %+v", sg)
	}
	if f := nth(t, res.Fills, 0); f.ModeledFillTimeMS != ms(3) || f.RecordedAtMS != ms(4) {
		t.Fatalf("成交时刻不符: %+v", f)
	}
}

// ---- 时间边界 ----

// 相等排除：开盘时刻必须严格大于 available_at_ms+latency_ms，延迟先加再比较。
func TestEqualInstantExcluded(t *testing.T) {
	cases := []struct {
		desc     string
		availOff int64 // 信号可用时刻相对第 1 根开盘的毫秒偏移
		latency  int64
		wantFill int // 成交所在根的下标
	}{
		{"可用时刻等于开盘，延迟 0：该根排除", 0, 0, 2},
		{"可用时刻早 1 毫秒，延迟 0：该根成交", -1, 0, 1},
		{"可用时刻等于开盘，延迟 1 毫秒：仍被排除", 0, 1, 2},
		{"可用时刻早 1 毫秒，延迟 1 毫秒：仍被排除", -1, 1, 2},
		{"可用时刻等于开盘，延迟 60000：落在之后第 2 根", 0, 60000, 3},
		{"可用时刻早 60000 毫秒，延迟 60000：仍被排除", -60000, 60000, 2},
		// 区间内最早的可用时刻就是区间起点 00:00；再早的信号由加载器判为 outside_window，
		// 未判定的区间外信号会在构造引擎时被拒绝（见 TestNewRejectsUndecidedOutsideWindow）。
		{"可用时刻等于区间起点，延迟 0：下一根成交", -60000, 0, 1},
		{"可用时刻早 1 毫秒，延迟 60000：再等一根", -1, 60000, 2},
	}
	for _, c := range cases {
		bars := flat(5, "100")
		cfg := sigCfg(func(cf *Config) { cf.LatencyMS = c.latency })
		rows := []domain.Signal{sigAt("t", "s", ms(1)+c.availOff, "1")}
		res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
		if len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(c.wantFill) {
			t.Errorf("%s: 成交根不符，得到 %v", c.desc, fillsAt(res))
			continue
		}
		// 成交行的记录时刻是成交所在根的可用时刻。
		if nth(t, res.Fills, 0).RecordedAtMS != ms(c.wantFill+1) {
			t.Errorf("%s: recorded_at 不符 %d", c.desc, nth(t, res.Fills, 0).RecordedAtMS)
		}
	}
}

// 多根等待与直到结束未成交。
func TestWaitAcrossBars(t *testing.T) {
	// 延迟跨过剩余 K 线：直到结束未成交，期末过期。
	bars := flat(5, "100")
	cfg := sigCfg(func(c *Config) { c.LatencyMS = 180000 })
	rows := []domain.Signal{sig("t", "s", 4, "1")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 0 || nth(t, res.Orders, 0).Status != domain.OrderExpired || nth(t, res.Orders, 0).Reason != domain.ReasonExpiredEnd {
		t.Fatalf("延迟跨过剩余 K 线时应期末过期: %+v", res.Orders)
	}
	// 零量拖到结束：时间合格的零量根逐根累加跳过数。
	bars = flat(3, "100")
	for i := 1; i < 3; i++ {
		bars[i] = withVolume(bars[i], "0")
	}
	rows = []domain.Signal{sig("t", "s", 1, "1")}
	res = mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 0 || nth(t, res.Orders, 0).ZeroVolumeSkips != 1 || nth(t, res.Orders, 0).Status != domain.OrderExpired {
		t.Fatalf("零量拖到结束: %+v", res.Orders)
	}
}

// 席位表：新信号相对老意向成交根的开盘时刻分两类判定。
func TestSeatTable(t *testing.T) {
	cases := []struct {
		desc       string
		newAvail   int64
		newTarget  string
		wantResult string
		wantReason string
	}{
		// 第一类：不晚于成交根（00:02）的开盘时刻。信号在前一根第 4 步判定，席位仍被占。
		{"早于开盘且目标相同", ms(1) + 30000, "1", domain.ResultUnchanged, domain.ReasonTargetEqualsPending},
		{"早于开盘且目标不同", ms(1) + 30000, "0", domain.ResultIgnored, domain.ReasonPendingLocked},
		{"恰等于开盘且目标相同", ms(2), "1", domain.ResultUnchanged, domain.ReasonTargetEqualsPending},
		{"恰等于开盘且目标不同", ms(2), "0", domain.ResultIgnored, domain.ReasonPendingLocked},
		// 第二类：落在开盘与可用时刻（00:03）之间。信号在本根第 4 步判定，席位已释放。
		{"开盘后 100 毫秒且目标不同", ms(2) + 100, "0", domain.ResultAccepted, ""},
		{"开盘后 100 毫秒且目标等于成交后的仓位", ms(2) + 100, "1", domain.ResultUnchanged, domain.ReasonTargetEqualsPosition},
		{"恰等于可用时刻且目标不同", ms(3), "0", domain.ResultAccepted, ""},
	}
	for _, c := range cases {
		bars := goldenBars()
		// 老意向在 00:01 可用，00:02 开盘成交。
		rows := []domain.Signal{sig("t", "a", 1, "1"), sigAt("t", "b", c.newAvail, c.newTarget)}
		res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
		b := nth(t, res.Signals, 1)
		if b.Result != c.wantResult || b.Reason != c.wantReason {
			t.Errorf("%s: got %s/%s want %s/%s", c.desc, b.Result, b.Reason, c.wantResult, c.wantReason)
		}
		// 老意向照常在 00:02 开盘成交，不受新信号影响。
		if len(res.Fills) == 0 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(2) {
			t.Errorf("%s: 老意向应在 00:02 成交，得到 %v", c.desc, fillsAt(res))
		}
	}
}

// 固定迟到反例：反向目标 00:02:00.100 才可用，此时老意向已在 00:02 开盘成交、席位已释放。
// 预期是两条 accepted，00:02 买、00:03 卖。它锚定的是第 3 步先于第 4 步。
func TestFixedLateCounterexample(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sigAt("fixture", "reverse", ms(2)+100, "0")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 2 {
		t.Fatalf("应有两次成交: %+v", res.Fills)
	}
	wantStr(t, "买入后现金", str(nth(t, res.Fills, 0).CashAfter), "887.78900000")
	if nth(t, res.Fills, 0).ModeledFillTimeMS != ms(2) {
		t.Errorf("买入应在 00:02 开盘: %v", fillsAt(res))
	}
	wantStr(t, "卖出后现金", str(nth(t, res.Fills, 1).CashAfter), "1005.40100000")
	if nth(t, res.Fills, 1).ModeledFillTimeMS != ms(3) {
		t.Errorf("卖出应在 00:03 开盘: %v", fillsAt(res))
	}
	for i, s := range res.Signals {
		if s.Result != domain.ResultAccepted {
			t.Errorf("第 %d 条信号应被接受，得到 %s/%s", i, s.Result, s.Reason)
		}
	}
	// 最大回撤取各行回撤的最大值：本例回撤只出现在 00:02 那根，末行为 0。
	wantStr(t, "max_drawdown_ratio", str(res.Summary.MaxDrawdownRatio), "0.00221100")
}

// 锁定：反向目标 00:01:00.100 可用，此时席位仍被老意向占着。
// 它被记为 ignored/pending_locked，老意向照常在 00:02 买入，锁定目标不复活。
func TestPendingLockNotRevived(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sigAt("fixture", "reverse", ms(1)+100, "0")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	b := nth(t, res.Signals, 1)
	if b.Result != domain.ResultIgnored || b.Reason != domain.ReasonPendingLocked {
		t.Fatalf("反向目标应被锁定: %s/%s", b.Result, b.Reason)
	}
	if len(res.Orders) != 1 || len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(2) {
		t.Fatalf("老意向应照常在 00:02 买入且只有一张订单: %+v / %+v", res.Orders, res.Fills)
	}
	wantStr(t, "期末持仓", str(res.Summary.FinalPosition), "1.00000000")
}

// 零量：只有时间条件成立的零量根才累加 zero_volume_skips，意向继续等待。
func TestZeroVolumeSkips(t *testing.T) {
	// 成交根 00:02 零量：累加 1 次，意向顺延到 00:03 成交。
	bars := goldenBars()
	bars[2] = withVolume(bars[2], "0")
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if nth(t, res.Orders, 0).ZeroVolumeSkips != 1 || len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(3) {
		t.Fatalf("成交根零量: orders=%+v fills=%v", res.Orders, fillsAt(res))
	}
	wantStr(t, "顺延后的买价", str(nth(t, res.Fills, 0).Price), "121.20000000")
	// 时间条件不成立的零量根（00:01，同刻排除）不计。
	bars = goldenBars()
	bars[1] = withVolume(bars[1], "0")
	res = mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if nth(t, res.Orders, 0).ZeroVolumeSkips != 0 || len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(2) {
		t.Fatalf("不合格零量根: orders=%+v fills=%v", res.Orders, fillsAt(res))
	}
}

// 延迟 60000 的位移：买入落在 00:03 开盘，sell-1 被锁定，期末持仓 1。
func TestLatencyShift(t *testing.T) {
	bars := goldenBars()
	cfg := sigCfg(func(c *Config) { c.LatencyMS = 60000 })
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sig("fixture", "sell-1", 3, "0")}
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	if len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(3) {
		t.Fatalf("应在 00:03 成交: %v", fillsAt(res))
	}
	wantStr(t, "买价", str(nth(t, res.Fills, 0).Price), "121.20000000")
	wantStr(t, "买入后现金", str(nth(t, res.Fills, 0).CashAfter), "877.58800000")
	s := nth(t, res.Signals, 1)
	if s.Result != domain.ResultIgnored || s.Reason != domain.ReasonPendingLocked {
		t.Fatalf("sell-1 应被锁定: %s/%s", s.Result, s.Reason)
	}
	wantStr(t, "期末持仓", str(res.Summary.FinalPosition), "1.00000000")
	wantStr(t, "期末净值", str(res.Summary.FinalEquity), "997.58800000")
}

// 第 3 步先于第 4 步的判别用例：收盘 100、101、110、99、100（每根开盘等于收盘）。
// 00:03 开盘先成交买入，第 4 步收盘 99 低于均值给出目标 0，此时席位已释放，应被接受。
// 顺序颠倒时它会被记成 ignored/pending_locked。
func TestFillBeforeStrategyStep(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "101"), candleAt(2, "110"), candleAt(3, "99"), candleAt(4, "100")}
	cfg := smaCfg()
	res := mustRun(t, cfg, smaStrat(t, cfg, "2", "0.01000000"), denseWin(bars), nil, bars)
	if len(res.Signals) != 3 {
		t.Fatalf("应有 3 条内置信号: %+v", res.Signals)
	}
	if nth(t, res.Signals, 1).Target.String() != "0.00000000" || nth(t, res.Signals, 1).Result != domain.ResultAccepted {
		t.Fatalf("收盘 99 给出的目标 0 应被接受: %+v", nth(t, res.Signals, 1))
	}
	if nth(t, res.Signals, 2).Result != domain.ResultIgnored || nth(t, res.Signals, 2).Reason != domain.ReasonPendingLocked {
		t.Fatalf("收盘 100 给出的目标应被锁定: %+v", nth(t, res.Signals, 2))
	}
	if len(res.Fills) != 1 || nth(t, res.Fills, 0).ModeledFillTimeMS != ms(3) {
		t.Fatalf("买入应在 00:03 开盘: %v", fillsAt(res))
	}
	wantStr(t, "买价", str(nth(t, res.Fills, 0).Price), "99.05000000")
	wantStr(t, "名义额", str(nth(t, res.Fills, 0).Notional), "0.99050000")
	wantStr(t, "手续费", str(nth(t, res.Fills, 0).Fee), "0.00099050")
	wantStr(t, "买入后现金", str(nth(t, res.Fills, 0).CashAfter), "999.00850950")
	if nth(t, res.Orders, 1).Status != domain.OrderExpired || nth(t, res.Orders, 1).Reason != domain.ReasonExpiredEnd {
		t.Fatalf("目标 0 的意向应期末过期: %+v", nth(t, res.Orders, 1))
	}
}

// 信号级判定优先级：目标校验的三条按枚举顺序取前者；等于仓位的信号不进席位。
func TestTargetValidationPriority(t *testing.T) {
	cfg := sigCfg(func(c *Config) { c.QtyStep = fx("0.01") })
	bars := flat(3, "100")
	rows := []domain.Signal{
		sig("t", "neg", 1, "-1"),      // 为负
		sig("t", "limit", 2, "1.015"), // 超限且不合步进：取 target_limit
		sig("t", "step", 2, "0.015"),  // 合法范围内但不合步进
		sig("t", "flat", 2, "0"),      // 等于仓位
	}
	_ = cfg
	res := mustRun(t, cfg, nil, denseWin(bars), rows, bars)
	want := []struct{ result, reason string }{
		{domain.ResultRejected, domain.ReasonTargetNegative},
		{domain.ResultRejected, domain.ReasonTargetLimit},
		{domain.ResultRejected, domain.ReasonQtyStep},
		{domain.ResultUnchanged, domain.ReasonTargetEqualsPosition},
	}
	for i, w := range want {
		if res.Signals[i].Result != w.result || res.Signals[i].Reason != w.reason {
			t.Errorf("第 %d 条: got %s/%s want %s/%s", i, res.Signals[i].Result, res.Signals[i].Reason, w.result, w.reason)
		}
	}
}
