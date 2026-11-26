package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// tryRun 以给定 K 线序列运行引擎并返回账本；出错时返回错误而不是终止测试。
// mk 为 nil 表示 signals 模式；策略模式下 mk 接收本序列的 K 线切片。
func tryRun(cfg *Config, mk func([]domain.Candle) strategy.Strategy, win Window, rows []domain.Signal, bars []domain.Candle) (Result, error) {
	var strat strategy.Strategy
	if mk != nil {
		strat = mk(bars)
	}
	e, err := New(cfg, strat, win, rows)
	if err != nil {
		return Result{}, err
	}
	for _, c := range bars {
		if err := e.OnBar(c); err != nil {
			return Result{}, err
		}
	}
	if err := e.Finish(StopCompleted); err != nil {
		return Result{}, err
	}
	return e.Result()
}

// comparePrefixes 检查「截断到第 n 根的运行」是否等于「完整运行」在截断点之前的部分。
//
// 截断运行沿用完整运行的区间，因此末尾出现一段稀疏空缺，收尾时的处理与完整运行不同。
// 比较时只剔除这类关账阶段才产生的行与终态：
//   - equity：截断运行的 n 行须与完整运行的前 n 行逐字段相同；
//   - fills：截断运行的全部成交须等于完整运行中模拟时刻不晚于末根开盘的成交；
//   - signals：两种模式都只比较可用时刻不晚于末根可用时刻的行，逐字段相同
//     （更晚的行只可能在收尾时被尾段空缺记为 gap_skipped）；
//   - orders：只比较截断运行里已 filled 或 rejected 的订单。
//
// 返回首个差异；没有差异返回 nil。
func comparePrefixes(mode Mode, full, trunc Result, n int, lastOpen, lastAvail int64) error {
	if len(trunc.Equity) != n {
		return fmt.Errorf("被比较的 equity 行数为 %d，应为 %d", len(trunc.Equity), n)
	}
	for i := range trunc.Equity {
		if trunc.Equity[i] != full.Equity[i] {
			return fmt.Errorf("equity 第 %d 行不同: 截断 %+v，完整 %+v", i, trunc.Equity[i], full.Equity[i])
		}
	}
	var wantFills []domain.Fill
	for _, f := range full.Fills {
		if f.ModeledFillTimeMS <= lastOpen {
			wantFills = append(wantFills, f)
		}
	}
	if !reflect.DeepEqual(trunc.Fills, wantFills) {
		return fmt.Errorf("fills 不同: 截断 %d 笔，完整运行至截断点 %d 笔", len(trunc.Fills), len(wantFills))
	}
	if mode == ModeStrategy {
		var want []domain.Signal
		for _, s := range full.Signals {
			if s.AvailableAtMS <= lastAvail {
				want = append(want, s)
			}
		}
		if !reflect.DeepEqual(trunc.Signals, want) {
			return fmt.Errorf("signals 不同: 截断 %d 行，完整运行至截断点 %d 行", len(trunc.Signals), len(want))
		}
	} else if len(trunc.Signals) != len(full.Signals) {
		return fmt.Errorf("signals 行数不同: %d 与 %d", len(trunc.Signals), len(full.Signals))
	} else {
		// 外部信号行与输入逐条对齐。可用时刻不晚于末根可用时刻的行，在截断运行里必然已有判定
		// （加载期已判定的行、缺口内被跳过的行、已进入席位的行都算），须与完整运行逐字段相同；
		// 更晚的行只可能在收尾时被尾段空缺记为 gap_skipped，属关账阶段的产物，不比较。
		for i, s := range trunc.Signals {
			if s.AvailableAtMS > lastAvail {
				continue
			}
			if s != full.Signals[i] {
				return fmt.Errorf("signals 第 %d 行不同: 截断 %s/%s，完整 %s/%s",
					i, s.Result, s.Reason, full.Signals[i].Result, full.Signals[i].Reason)
			}
		}
	}
	for _, o := range trunc.Orders {
		if o.Status != domain.OrderFilled && o.Status != domain.OrderRejected {
			continue
		}
		found := false
		for _, fo := range full.Orders {
			if fo.Source == o.Source && fo.SignalID == o.SignalID {
				found = true
				if fo != o {
					return fmt.Errorf("订单 %s/%s 不同: 截断 %+v，完整 %+v", o.Source, o.SignalID, o, fo)
				}
			}
		}
		if !found {
			return fmt.Errorf("订单 %s/%s 在完整运行中不存在", o.Source, o.SignalID)
		}
	}
	return nil
}

// checkNoLookahead 对一条序列做全部截断点的比较，并要求整条序列上每笔成交至少被比较过一次
// （发生在最后一根开盘的成交除外，没有任何截断点能包含它）。
// 它返回 (首个差异, 是否每笔成交都被比较过)。
func checkNoLookahead(cfg *Config, mk func([]domain.Candle) strategy.Strategy, rows []domain.Signal, bars []domain.Candle) (Result, error) {
	win := Window{FromMS: bars[0].OpenTimeMS, ToMS: bars[len(bars)-1].CloseTimeMS, Sparse: true}
	full, err := tryRun(cfg, mk, win, rows, bars)
	if err != nil {
		return Result{}, err
	}
	compared := map[string]bool{}
	for n := 1; n < len(bars); n++ {
		// 克隆切片，防止 append 写穿共享底层数组。
		prefix := append([]domain.Candle(nil), bars[:n]...)
		trunc, err := tryRun(cfg, mk, win, rows, prefix)
		if err != nil {
			return Result{}, err
		}
		if err := comparePrefixes(cfg.Mode, full, trunc, n, bars[n-1].OpenTimeMS, bars[n-1].AvailableAtMS); err != nil {
			return Result{}, fmt.Errorf("截断到第 %d 根: %v", n, err)
		}
		for _, f := range trunc.Fills {
			compared[f.Source+"/"+f.SignalID] = true
		}
	}
	// 发生在最后一根开盘的成交不可能出现在任何截断运行里，不在此要求之内。
	lastOpen := bars[len(bars)-1].OpenTimeMS
	for _, f := range full.Fills {
		if f.ModeledFillTimeMS == lastOpen {
			continue
		}
		if !compared[f.Source+"/"+f.SignalID] {
			return full, fmt.Errorf("成交 %s/%s 未被任何截断点比较过", f.Source, f.SignalID)
		}
	}
	return full, nil
}

// series 构造收盘价交替涨跌的连续序列，使偷看下一根的桩策略每根都给出不同判断。
func series(closes ...string) []domain.Candle {
	out := make([]domain.Candle, len(closes))
	for i, p := range closes {
		out[i] = candleAt(i, p)
	}
	return out
}

func TestNoLookaheadStrategyMode(t *testing.T) {
	bars := series("100", "101", "99", "102", "98", "103", "97", "104")
	cfg := smaCfg()
	mk := func([]domain.Candle) strategy.Strategy { return smaStrat(t, cfg, "2", "0.01000000") }
	full, err := checkNoLookahead(cfg, mk, nil, bars)
	if err != nil {
		t.Fatalf("防未来前缀检查失败: %v", err)
	}
	if len(full.Fills) == 0 {
		t.Fatal("序列应产生成交，否则前缀比较是空集")
	}
}

func TestNoLookaheadSignalsMode(t *testing.T) {
	bars := series("100", "101", "99", "102", "98", "103")
	rows := []domain.Signal{
		sig("t", "a", 1, "1"), sig("t", "b", 2, "0"), sig("t", "c", 3, "0.5"),
		sig("t", "d", 4, "0"), sig("t", "e", 5, "1"),
	}
	full, err := checkNoLookahead(sigCfg(), nil, rows, bars)
	if err != nil {
		t.Fatalf("防未来前缀检查失败: %v", err)
	}
	// 守卫：序列须产生成交，否则成交与订单的比较是空集。
	if len(full.Fills) == 0 {
		t.Fatal("序列应产生成交，否则前缀比较是空集")
	}
}

// signals 模式的检出力自检：把截断点之前已判定的一行改成别的结果，比较必须报错。
func TestLookaheadSignalsModeDetectsMisclassifiedRow(t *testing.T) {
	bars := series("100", "101", "99", "102", "98", "103")
	rows := []domain.Signal{sig("t", "a", 1, "1"), sig("t", "b", 3, "0")}
	win := Window{FromMS: bars[0].OpenTimeMS, ToMS: bars[len(bars)-1].CloseTimeMS, Sparse: true}
	full, err := tryRun(sigCfg(), nil, win, rows, bars)
	if err != nil {
		t.Fatal(err)
	}
	// 截断到第 4 根：末根可用时刻为 00:04，两条信号都已有判定。
	const n = 4
	prefix := append([]domain.Candle(nil), bars[:n]...)
	trunc, err := tryRun(sigCfg(), nil, win, rows, prefix)
	if err != nil {
		t.Fatal(err)
	}
	last := bars[n-1]
	if err := comparePrefixes(ModeSignals, full, trunc, n, last.OpenTimeMS, last.AvailableAtMS); err != nil {
		t.Fatalf("诚实运行的前缀应一致: %v", err)
	}
	tampered := full
	tampered.Signals = append([]domain.Signal(nil), full.Signals...)
	tampered.Signals[1].Result = domain.ResultGapSkipped
	err = comparePrefixes(ModeSignals, tampered, trunc, n, last.OpenTimeMS, last.AvailableAtMS)
	if err == nil || !strings.Contains(err.Error(), "signals 第 1 行") {
		t.Fatalf("完整运行一侧的行被改成 gap_skipped 后比较应报错，得到 %v", err)
	}
	// 再篡改截断运行一侧的同一行。比较遍历的是截断运行的行，这一步才钉住「按时间比较」本身：
	// 退回「只比较 accepted/unchanged/ignored/rejected 四类结果」的旧逻辑时，被改成 gap_skipped 的行
	// 会被直接跳过而不报错。
	badTrunc := trunc
	badTrunc.Signals = append([]domain.Signal(nil), trunc.Signals...)
	badTrunc.Signals[1].Result = domain.ResultGapSkipped
	err = comparePrefixes(ModeSignals, full, badTrunc, n, last.OpenTimeMS, last.AvailableAtMS)
	if err == nil || !strings.Contains(err.Error(), "signals 第 1 行") {
		t.Fatalf("截断运行一侧的行被错记成 gap_skipped 后比较应报错，得到 %v", err)
	}
}

// 尾部变体：追加、改价、改量、删除后续根。它们必须确实改变未来，而截断点之前的结果不变。
func TestNoLookaheadTailVariants(t *testing.T) {
	orig := series("100", "101", "99", "102", "98", "103")
	cfg := smaCfg()
	mk := func([]domain.Candle) strategy.Strategy { return smaStrat(t, cfg, "2", "0.01000000") }
	base, err := checkNoLookahead(cfg, mk, nil, orig)
	if err != nil {
		t.Fatal(err)
	}
	clone := func(b []domain.Candle) []domain.Candle { return append([]domain.Candle(nil), b...) }
	variants := map[string][]domain.Candle{
		"追加后续根": append(clone(orig), candleAt(6, "200"), candleAt(7, "50")),
		"修改后续根的价格": func() []domain.Candle {
			b := clone(orig)
			b[5] = candleAt(5, "1")
			return b
		}(),
		"修改后续根的成交量": func() []domain.Candle {
			b := clone(orig)
			// 下标 3 是原序列的成交根，把它及其后一根改成零量会改变未来。
			b[3], b[4] = withVolume(b[3], "0"), withVolume(b[4], "0")
			return b
		}(),
		"删除后续根": clone(orig)[:4],
	}
	winOf := func(b []domain.Candle) Window {
		return Window{FromMS: b[0].OpenTimeMS, ToMS: b[len(b)-1].CloseTimeMS, Sparse: true}
	}
	for name, v := range variants {
		fv, err := tryRun(cfg, mk, winOf(v), nil, v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if reflect.DeepEqual(fv.Equity, base.Equity) && reflect.DeepEqual(fv.Fills, base.Fills) {
			t.Errorf("%s: 变体并未改变未来，测试无效", name)
		}
		if _, err := checkNoLookahead(cfg, mk, nil, v); err != nil {
			t.Errorf("%s: 防未来前缀检查失败: %v", name, err)
		}
	}
}

// 稀疏变体：缺口在截断点之后。缺口前的意向不能提前预知缺口而被取消。
func TestNoLookaheadGapAfterTruncation(t *testing.T) {
	bars := []domain.Candle{candleAt(0, "100"), candleAt(1, "101"), candleAt(2, "102"), candleAt(5, "103"), candleAt(6, "104")}
	cfg := smaCfg()
	mk := func([]domain.Candle) strategy.Strategy { return smaStrat(t, cfg, "2", "0.01000000") }
	full, err := checkNoLookahead(cfg, mk, nil, bars)
	if err != nil {
		t.Fatalf("防未来前缀检查失败: %v", err)
	}
	// 对照：完整运行里缺口前的意向确实被取消，说明缺口影响的是缺口之后。
	cancelled := 0
	for _, o := range full.Orders {
		if o.Reason == domain.ReasonGapCancelled {
			cancelled++
		}
	}
	if cancelled == 0 {
		t.Fatal("序列应在缺口处取消待执行意向")
	}
}

// peekStrat 偷看下一根的收盘：给出 0.1×(1 + k mod 16)，下一根不比当前根高时再加大 1.6。
// 相邻两根的候选必然不同，且序列不超过 16 根时不会等于当前仓位或待执行意向，
// 因此只要能偷看，就一定发出一条不被跳过的信号。
type peekStrat struct {
	bars []domain.Candle
	k    int
}

func (p *peekStrat) ID() string { return "peek" }

func (p *peekStrat) OnClose(_ domain.Fixed, _, _ int64, _ domain.Fixed) strategy.Candidate {
	k := p.k
	p.k++
	if k+1 >= len(p.bars) {
		return strategy.Candidate{Maintain: true}
	}
	v := int64(1 + k%16)
	if p.bars[k+1].Close <= p.bars[k].Close {
		v += 16
	}
	return strategy.Candidate{Target: domain.Fixed(v * 10_000_000)}
}

func (p *peekStrat) Reset() {}

func (p *peekStrat) Params() json.RawMessage { return json.RawMessage(`{}`) }

// 自检：注入偷看策略后，每个能偷看的截断点都必须被判为不同；
// 另外对 signals、fills、equity、orders 四类输出各篡改一次，证明比较会失败。
func TestLookaheadHelperDetectsPeeking(t *testing.T) {
	bars := series("100", "101", "99", "102", "98", "103")
	cfg := smaCfg(func(c *Config) { c.MaxPosition = fx("3.2") })
	mk := func(b []domain.Candle) strategy.Strategy { return &peekStrat{bars: b} }
	win := Window{FromMS: bars[0].OpenTimeMS, ToMS: bars[len(bars)-1].CloseTimeMS, Sparse: true}
	full, err := tryRun(cfg, mk, win, nil, bars)
	if err != nil {
		t.Fatal(err)
	}
	// 最后一根无从偷看；其余每根都应留下一条信号行。
	if len(full.Signals) != len(bars)-1 {
		t.Fatalf("偷看策略应在除最后一根外的每根收盘都发出信号: %d", len(full.Signals))
	}
	for n := 1; n < len(bars); n++ {
		prefix := append([]domain.Candle(nil), bars[:n]...)
		trunc, err := tryRun(cfg, mk, win, nil, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if err := comparePrefixes(cfg.Mode, full, trunc, n, bars[n-1].OpenTimeMS, bars[n-1].AvailableAtMS); err == nil {
			t.Errorf("截断到第 %d 根: 注入偷看策略后比较仍通过，helper 没有检出力", n)
		}
	}

	// 四类输出各篡改一次。
	sma := func([]domain.Candle) strategy.Strategy { return smaStrat(t, cfg, "2", "0.01000000") }
	honest, err := tryRun(cfg, sma, win, nil, bars)
	if err != nil {
		t.Fatal(err)
	}
	n := len(bars) - 1
	prefix := append([]domain.Candle(nil), bars[:n]...)
	trunc, err := tryRun(cfg, sma, win, nil, prefix)
	if err != nil {
		t.Fatal(err)
	}
	last := bars[n-1]
	if err := comparePrefixes(cfg.Mode, honest, trunc, n, last.OpenTimeMS, last.AvailableAtMS); err != nil {
		t.Fatalf("诚实策略的前缀应一致: %v", err)
	}
	tamper := func(name string, f func(r *Result)) {
		r := honest
		r.Fills = append([]domain.Fill(nil), honest.Fills...)
		r.Equity = append([]domain.Equity(nil), honest.Equity...)
		r.Signals = append([]domain.Signal(nil), honest.Signals...)
		r.Orders = append([]domain.Order(nil), honest.Orders...)
		f(&r)
		err := comparePrefixes(cfg.Mode, r, trunc, n, last.OpenTimeMS, last.AvailableAtMS)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("篡改 %s 后应报含 %q 的差异，得到 %v", name, name, err)
		}
	}
	if len(honest.Fills) == 0 {
		t.Fatal("序列应产生成交")
	}
	tamper("fills", func(r *Result) { r.Fills[0].Price = fx("1") })
	tamper("equity", func(r *Result) { r.Equity[0].Equity = fx("1") })
	tamper("signals", func(r *Result) { r.Signals[0].Target = fx("0.009") })
	tamper("订单", func(r *Result) {
		for i := range r.Orders {
			if r.Orders[i].Status == domain.OrderFilled {
				r.Orders[i].Qty = fx("0.009")
			}
		}
	})
}

func TestComparePrefixesRejectsWrongRowCount(t *testing.T) {
	if err := comparePrefixes(ModeSignals, Result{}, Result{}, 0, 0, 0); err != nil {
		t.Fatalf("两份空账本比较应通过: %v", err)
	}
	if err := comparePrefixes(ModeSignals, Result{Equity: make([]domain.Equity, 3)}, Result{}, 3, 0, 0); err == nil {
		t.Fatal("equity 行数不符应报错")
	}
}
