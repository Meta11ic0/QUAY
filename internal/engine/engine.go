package engine

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// Window 是回放区间，由数据集元数据显式传入，引擎不从 K 线推断。
type Window struct {
	FromMS int64
	ToMS   int64
	Sparse bool
}

// StopKind 是收尾方式。
type StopKind int

const (
	// StopCompleted 正常结束：待执行意向记 expired/expired_end。
	StopCompleted StopKind = iota
	// StopInterrupted 中断收尾：待执行意向记 cancelled/session_interrupted。
	StopInterrupted
)

// intent 是占用唯一席位的待执行意向。
type intent struct {
	order     int
	target    domain.Fixed
	available int64
}

// Engine 是唯一处理循环。它不持有 I/O、goroutine 与时钟：
// K 线由调用方逐根推入，回测循环与实时会话共用同一入口。
type Engine struct {
	cfg   *Config
	strat strategy.Strategy
	win   Window
	live  bool

	// rows 在 signals 模式下与输入信号逐条对齐（Result 非空者已在加载期判定），
	// 在 strategy 模式下按发出顺序追加。
	rows []domain.Signal
	next int // 只前进的信号游标

	cash     domain.Fixed
	position domain.Fixed
	peak     domain.Fixed
	fees     domain.Fixed

	pending *intent
	orders  []domain.Order
	fills   []domain.Fill
	equity  []domain.Equity

	bars      int64
	havePrev  bool
	prevClose int64
	finished  bool
	// failed 在任一步出错后置位：此时账本可能不一致（例如含本根成交却缺净值行），
	// 之后不得再喂入 K 线、收尾或取结果。实时会话出错后若仍收尾写报告，会写出不一致的账本。
	failed bool
}

// New 构造引擎。signals 模式须给出按可用时刻升序的信号行且 strat 为 nil；
// strategy 模式须给出策略实例。输入切片会被复制，引擎不改写调用方的入参。
func New(cfg *Config, strat strategy.Strategy, win Window, signals []domain.Signal) (*Engine, error) {
	if cfg == nil {
		return nil, internalFault("引擎缺少配置")
	}
	if cfg.Mode == ModeStrategy && strat == nil {
		return nil, internalFault("strategy 模式缺少策略实例")
	}
	if cfg.Mode == ModeSignals && strat != nil {
		return nil, internalFault("signals 模式不应带有策略实例")
	}
	if win.FromMS < 0 || win.ToMS <= win.FromMS {
		return nil, internalFault("回放区间非法: [%d,%d)", win.FromMS, win.ToMS)
	}
	rows := append([]domain.Signal(nil), signals...)
	for i := 1; i < len(rows); i++ {
		if rows[i].AvailableAtMS < rows[i-1].AvailableAtMS {
			return nil, internalFault("外部信号未按可用时刻升序")
		}
	}
	// 区间外的行须由加载器预先判定（outside_window 或 duplicate）。结果为空却落在区间外，
	// 说明调用方跳过了加载器；按引擎不变量错误处理，使「开盘前那一步取不到信号」成为结构保证。
	for i := range rows {
		r := &rows[i]
		if r.Result == "" && (r.AvailableAtMS < win.FromMS || r.AvailableAtMS > win.ToMS) {
			return nil, internalFault(
				"第 %d 条信号 %s/%s 的可用时刻 %d 落在区间 [%d,%d] 之外且未判定",
				i+1, r.Source, r.ID, r.AvailableAtMS, win.FromMS, win.ToMS)
		}
	}
	return &Engine{
		cfg: cfg, strat: strat, win: win, rows: rows,
		cash: cfg.InitialCash, peak: cfg.InitialCash,
	}, nil
}

// NewLive starts a dense strategy session at its first accepted minute.
func NewLive(cfg *Config, openMS int64) (*Engine, error) {
	if cfg == nil || cfg.Mode != ModeStrategy {
		return nil, internalFault("实时会话须使用 strategy 配置")
	}
	e, err := New(cfg, cfg.Strategy, Window{FromMS: openMS, ToMS: openMS + domain.BarMs}, nil)
	if err == nil {
		e.live = true
	}
	return e, err
}

// OnBar 处理一根已确认 K 线，顺序固定为设计书 5.1 的五步。
// 返回错误后引擎进入失败态，之后不得再喂入 K 线、收尾或取结果。
func (e *Engine) OnBar(c domain.Candle) error {
	if e.failed {
		return internalFault("引擎已出错，不得继续处理")
	}
	if e.finished {
		return internalFault("收尾后不得再喂入 K 线")
	}
	if err := e.onBar(c); err != nil {
		e.failed = true
		return e.locate(err, c)
	}
	if e.live {
		e.win.ToMS = c.CloseTimeMS
	}
	return nil
}

// locate 给 K 线处理中返回的错误补上出错位置：Location 为空时写本根开盘毫秒，
// 消息末尾注明是第几根与开盘的 UTC 时刻。只在 OnBar 这一处补，保证不会被内层包装丢掉。
func (e *Engine) locate(err error, c domain.Candle) error {
	var f *domain.Fault
	if !errors.As(err, &f) {
		f = domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "%v", err)
	}
	if f.Location == "" {
		f.Location = strconv.FormatInt(c.OpenTimeMS, 10)
	}
	f.Message += fmt.Sprintf("（第 %d 根，开盘 %s）", e.bars+1,
		time.UnixMilli(c.OpenTimeMS).UTC().Format("2006-01-02T15:04:05Z"))
	return f
}

func (e *Engine) onBar(c domain.Candle) error {
	// 第 1 步：缺口。
	if e.havePrev {
		if c.OpenTimeMS < e.prevClose {
			return internalFault("K 线开盘 %d 早于上一根收盘 %d", c.OpenTimeMS, e.prevClose)
		}
		if c.OpenTimeMS > e.prevClose {
			if err := e.enterGap(e.prevClose, c.OpenTimeMS); err != nil {
				return err
			}
		}
	} else if c.OpenTimeMS > e.win.FromMS {
		if err := e.enterGap(e.win.FromMS, c.OpenTimeMS); err != nil {
			return err
		}
	} else if c.OpenTimeMS < e.win.FromMS {
		return dataFault("bar_before_window", strconv.FormatInt(c.OpenTimeMS, 10),
			"K 线开盘 %d 早于区间起点 %d", c.OpenTimeMS, e.win.FromMS)
	}
	// 第 2 步：可用时刻严格早于本根开盘的外部信号。
	if e.cfg.Mode == ModeSignals {
		e.takeSignals(c.OpenTimeMS, false)
	}
	// 第 3 步：开盘模拟成交。用减法比较，避免 available_at_ms+latency_ms 回绕。
	if e.pending != nil && c.OpenTimeMS-e.cfg.LatencyMS > e.pending.available {
		if c.Volume > 0 {
			if err := e.execute(c.Open, c.OpenTimeMS, c.AvailableAtMS); err != nil {
				return err
			}
		} else {
			e.orders[e.pending.order].ZeroVolumeSkips++
		}
	}
	// 第 4 步：推进到本根可用时刻。
	if e.cfg.Mode == ModeStrategy {
		cand := e.strat.OnClose(c.Close, c.CloseTimeMS, c.AvailableAtMS, e.position)
		// 两种跳过情况不向 signals.csv 写入 unchanged 行：候选等于待执行意向，
		// 或没有待执行意向且候选等于仓位。
		skip := cand.Maintain ||
			(e.pending != nil && cand.Target == e.pending.target) ||
			(e.pending == nil && cand.Target == e.position)
		if !skip {
			e.rows = append(e.rows, domain.Signal{
				Source:        e.strat.ID(),
				ID:            strconv.FormatInt(c.OpenTimeMS, 10),
				EventTimeMS:   c.CloseTimeMS,
				AvailableAtMS: c.AvailableAtMS,
				Target:        cand.Target,
			})
			e.offer(len(e.rows) - 1)
		}
	} else {
		e.takeSignals(c.AvailableAtMS, true)
	}
	// 第 5 步：以本根收盘价估值。
	mv, err := domain.MulFloor(c.Close, e.position)
	if err != nil {
		return arithmeticFault("持仓市值", err)
	}
	equity, err := domain.Add(e.cash, mv)
	if err != nil {
		return arithmeticFault("净值", err)
	}
	var drawdown domain.Fixed
	if equity < e.peak {
		diff, err := domain.Sub(e.peak, equity)
		if err != nil {
			return arithmeticFault("净值差额", err)
		}
		if drawdown, err = domain.RatioRound(diff, e.peak); err != nil {
			return arithmeticFault("回撤", err)
		}
	} else {
		e.peak = equity
	}
	e.equity = append(e.equity, domain.Equity{
		BarOpenTimeMS: c.OpenTimeMS,
		AvailableAtMS: c.AvailableAtMS,
		Close:         c.Close,
		Cash:          e.cash,
		Position:      e.position,
		Equity:        equity,
		Drawdown:      drawdown,
	})
	e.prevClose = c.CloseTimeMS
	e.havePrev = true
	e.bars++
	return nil
}

// enterGap 处理进入缺口时仍待执行的意向与落在缺口区间内的外部信号。
// 区间为 [from,to)；可用时刻恰等于 from 的信号已在上一根第 4 步进入意向，
// 因此只以 gap_cancelled 取消该意向，不再记 gap_skipped。
func (e *Engine) enterGap(from, to int64) error {
	if !e.win.Sparse {
		return dataFault("dense_gap", strconv.FormatInt(to, 10),
			"dense 数据集在 %d 与 %d 之间缺根", from, to)
	}
	if e.cfg.Mode == ModeSignals {
		for e.next < len(e.rows) && e.rows[e.next].AvailableAtMS < to {
			r := &e.rows[e.next]
			e.next++
			if r.Result == "" {
				r.Result = domain.ResultGapSkipped
			}
		}
	}
	if e.pending != nil {
		e.cancel(domain.ReasonGapCancelled)
	}
	if e.cfg.Mode == ModeStrategy {
		e.strat.Reset()
	}
	return nil
}

// takeSignals 按游标顺序把尚未处理的外部信号交给意向入口：
// inclusive 为 false 时取可用时刻严格早于 limit 的，为 true 时取不晚于 limit 的。
// 在 v0.1 的时序下第 2 步恒取不到信号，保留该步以保证 5.1 的顺序完整。
func (e *Engine) takeSignals(limit int64, inclusive bool) {
	for e.next < len(e.rows) {
		r := &e.rows[e.next]
		av := r.AvailableAtMS
		if (inclusive && av > limit) || (!inclusive && av >= limit) {
			return
		}
		e.next++
		if r.Result == "" {
			e.offer(e.next - 1)
		}
	}
}

// offer 是意向入口：先按第 6 节的优先级校验目标，再与席位和当前仓位比对。
func (e *Engine) offer(i int) {
	r := &e.rows[i]
	switch {
	case r.Target < 0:
		r.Result, r.Reason = domain.ResultRejected, domain.ReasonTargetNegative
		return
	case r.Target > e.cfg.MaxPosition:
		r.Result, r.Reason = domain.ResultRejected, domain.ReasonTargetLimit
		return
	case int64(r.Target)%int64(e.cfg.QtyStep) != 0:
		r.Result, r.Reason = domain.ResultRejected, domain.ReasonQtyStep
		return
	}
	if e.pending != nil {
		if r.Target == e.pending.target {
			r.Result, r.Reason = domain.ResultUnchanged, domain.ReasonTargetEqualsPending
		} else {
			r.Result, r.Reason = domain.ResultIgnored, domain.ReasonPendingLocked
		}
		return
	}
	if r.Target == e.position {
		r.Result, r.Reason = domain.ResultUnchanged, domain.ReasonTargetEqualsPosition
		return
	}
	side, qty := domain.SideBuy, r.Target-e.position
	if r.Target < e.position {
		side, qty = domain.SideSell, e.position-r.Target
	}
	// 方向与数量在进入席位时确定；席位唯一，持仓只会被该意向自己的成交改变。
	e.orders = append(e.orders, domain.Order{
		Source:   r.Source,
		SignalID: r.ID,
		Target:   r.Target,
		Side:     side,
		Qty:      qty,
	})
	e.pending = &intent{order: len(e.orders) - 1, target: r.Target, available: r.AvailableAtMS}
	r.Result = domain.ResultAccepted
}

func (e *Engine) cancel(reason string) {
	o := &e.orders[e.pending.order]
	o.Status, o.Reason = domain.OrderCancelled, reason
	e.pending = nil
}

func (e *Engine) execute(open domain.Fixed, barOpen, recordedAt int64) error {
	p := e.pending
	o := &e.orders[p.order]
	out, err := attempt(e.cfg, e.cash, e.position, o.Qty, o.Side, open)
	if err != nil {
		return err
	}
	if !out.ok {
		o.Status, o.Reason = domain.OrderRejected, out.reason
		e.pending = nil
		return nil
	}
	fees, err := domain.Add(e.fees, out.fee)
	if err != nil {
		return arithmeticFault("手续费合计", err)
	}
	e.fees = fees
	e.cash, e.position = out.cashAfter, out.positionAfter
	e.fills = append(e.fills, domain.Fill{
		Source:            o.Source,
		SignalID:          o.SignalID,
		Side:              o.Side,
		Qty:               o.Qty,
		Price:             out.price,
		Notional:          out.notional,
		Fee:               out.fee,
		ModeledFillTimeMS: barOpen,
		RecordedAtMS:      recordedAt,
		CashAfter:         out.cashAfter,
		PositionAfter:     out.positionAfter,
	})
	o.Status = domain.OrderFilled
	e.pending = nil
	return nil
}

type outcome struct {
	ok                       bool
	reason                   string
	price, notional, fee     domain.Fixed
	cashAfter, positionAfter domain.Fixed
}

// attempt 是执行计算的纯函数：按第 6 节的枚举顺序判定拒单原因，
// 全部校验通过后才给出记账结果。中间值溢出报内部错误，不回绕。
func attempt(cfg *Config, cash, position, qty domain.Fixed, side string, open domain.Fixed) (outcome, error) {
	reject := func(reason string) (outcome, error) { return outcome{reason: reason}, nil }
	if qty < cfg.MinOrder {
		return reject(domain.ReasonBelowMinOrder)
	}
	// 目标在入口已校验非负且席位唯一，卖出量不会超过持仓；保留为防御分支。
	if side == domain.SideSell && qty > position {
		return reject(domain.ReasonInsufficientPosition)
	}
	priceWhat := "买价"
	if side == domain.SideSell {
		priceWhat = "卖价"
	}
	var price domain.Fixed
	var err error
	if side == domain.SideBuy {
		price, err = domain.RatioStepCeil(open, basisDen+cfg.SlippageBPS, basisDen, cfg.PriceStep)
	} else {
		price, err = domain.RatioStepFloor(open, basisDen-cfg.SlippageBPS, basisDen, cfg.PriceStep)
	}
	if err != nil {
		return outcome{}, arithmeticFault(priceWhat, err)
	}
	if price == 0 {
		return reject(domain.ReasonPriceZero)
	}
	var notional domain.Fixed
	if side == domain.SideBuy {
		notional, err = domain.MulCeil(price, qty)
	} else {
		notional, err = domain.MulFloor(price, qty)
	}
	if err != nil {
		return outcome{}, arithmeticFault("名义成交额", err)
	}
	if notional == 0 {
		return reject(domain.ReasonNotionalZero)
	}
	fee, err := domain.MulRatioCeil(notional, cfg.FeeBPS, basisDen)
	if err != nil {
		return outcome{}, arithmeticFault("手续费", err)
	}
	if side == domain.SideBuy {
		need, err := domain.Add(notional, fee)
		if err != nil {
			return outcome{}, arithmeticFault("买入所需现金", err)
		}
		if need > cash {
			return reject(domain.ReasonInsufficientCash)
		}
		cashAfter, err := domain.Sub(cash, need)
		if err != nil {
			return outcome{}, arithmeticFault("买入后现金", err)
		}
		posAfter, err := domain.Add(position, qty)
		if err != nil {
			return outcome{}, arithmeticFault("买入后持仓", err)
		}
		return outcome{ok: true, price: price, notional: notional, fee: fee, cashAfter: cashAfter, positionAfter: posAfter}, nil
	}
	// fee_bps 不超过 1000 时手续费不会超过名义额；保留为防御分支。
	net, err := domain.Sub(notional, fee)
	if err != nil {
		return outcome{}, arithmeticFault("卖出净收入", err)
	}
	if net < 0 {
		return reject(domain.ReasonNegativeNetProceeds)
	}
	cashAfter, err := domain.Add(cash, net)
	if err != nil {
		return outcome{}, arithmeticFault("卖出后现金", err)
	}
	posAfter, err := domain.Sub(position, qty)
	if err != nil {
		return outcome{}, arithmeticFault("卖出后持仓", err)
	}
	return outcome{ok: true, price: price, notional: notional, fee: fee, cashAfter: cashAfter, positionAfter: posAfter}, nil
}

// Finish 收尾。正常结束前，若区间尾部存在空段，先按缺口规则处理。
// 引擎处于失败态时拒绝收尾。
func (e *Engine) Finish(kind StopKind) error {
	if e.failed {
		return internalFault("引擎已出错，不得收尾")
	}
	if e.finished {
		return internalFault("不得重复收尾")
	}
	if kind == StopCompleted {
		if e.havePrev && e.win.ToMS > e.prevClose {
			if !e.win.Sparse {
				e.failed = true
				return dataFault("dense_tail_gap", strconv.FormatInt(e.win.ToMS, 10),
					"dense 数据集在末根收盘 %d 与区间终点 %d 之间缺根", e.prevClose, e.win.ToMS)
			}
			for e.next < len(e.rows) && e.rows[e.next].AvailableAtMS <= e.win.ToMS {
				r := &e.rows[e.next]
				e.next++
				if r.Result == "" {
					r.Result = domain.ResultGapSkipped
				}
			}
			if e.pending != nil {
				e.cancel(domain.ReasonGapCancelled)
			}
		}
		if e.pending != nil {
			o := &e.orders[e.pending.order]
			o.Status, o.Reason = domain.OrderExpired, domain.ReasonExpiredEnd
			e.pending = nil
		}
	} else if e.pending != nil {
		e.cancel(domain.ReasonSessionInterrupted)
	}
	e.finished = true
	return nil
}

// Summary 是运行摘要值，S2 由引擎算出，S3 只做序列化。
type Summary struct {
	BarsProcessed    int64
	SignalsCount     int64
	FillsCount       int64
	InitialCash      domain.Fixed
	FinalCash        domain.Fixed
	FinalPosition    domain.Fixed
	FinalEquity      domain.Fixed
	TotalFees        domain.Fixed
	ReturnRatio      domain.Fixed
	MaxDrawdownRatio domain.Fixed
	// LastBarOpenTimeMS 是最后一根完整处理的 K 线的开盘毫秒，没有完整 K 线时为 0。
	LastBarOpenTimeMS int64
}

// Result 是一次运行的完整账本，返回的是副本。
type Result struct {
	Signals []domain.Signal
	Orders  []domain.Order
	Fills   []domain.Fill
	Equity  []domain.Equity
	Summary Summary
}

// Result 返回到目前为止的账本与摘要，返回的是副本；引擎处于失败态时拒绝返回。
func (e *Engine) Result() (Result, error) {
	if e.failed {
		return Result{}, internalFault("引擎已出错，账本不可信")
	}
	res, err := e.result()
	if err != nil {
		e.failed = true
	}
	return res, err
}

func (e *Engine) result() (Result, error) {
	res := Result{
		Signals: append([]domain.Signal(nil), e.rows...),
		Orders:  append([]domain.Order(nil), e.orders...),
		Fills:   append([]domain.Fill(nil), e.fills...),
		Equity:  append([]domain.Equity(nil), e.equity...),
	}
	s := &res.Summary
	s.BarsProcessed = e.bars
	s.SignalsCount = int64(len(e.rows))
	s.FillsCount = int64(len(e.fills))
	s.InitialCash = e.cfg.InitialCash
	s.FinalCash = e.cash
	s.FinalPosition = e.position
	s.FinalEquity = e.cfg.InitialCash
	if n := len(e.equity); n > 0 {
		s.FinalEquity = e.equity[n-1].Equity
		s.LastBarOpenTimeMS = e.equity[n-1].BarOpenTimeMS
	}
	s.TotalFees = e.fees
	for _, p := range e.equity {
		if p.Drawdown > s.MaxDrawdownRatio {
			s.MaxDrawdownRatio = p.Drawdown
		}
	}
	diff, err := domain.Sub(s.FinalEquity, s.InitialCash)
	if err != nil {
		return Result{}, arithmeticFault("收益率分子", err)
	}
	if s.ReturnRatio, err = domain.RatioRound(diff, s.InitialCash); err != nil {
		return Result{}, arithmeticFault("收益率", err)
	}
	return res, nil
}

// internalFault 构造引擎内部错误。原因码恒为 engine_invariant，调用点的细节只写在消息里，
// 这样对外原因码在构造处就是封闭的。
func internalFault(format string, a ...any) error {
	return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", format, a...)
}

func dataFault(reason, location, format string, a ...any) error {
	return domain.NewFault(domain.FaultInput, reason, location, format, a...)
}

// arithmeticFault 把算术错误报告为内部错误。what 是出错量的名称，由调用点必填。
// 溢出单独成码 fixed_point_overflow，并按 8 位小数写出越界的值；其余归 engine_invariant。
func arithmeticFault(what string, err error) error {
	var oe *domain.OverflowError
	if errors.As(err, &oe) {
		return domain.NewFault(domain.FaultInternal, domain.ReasonFixedPointOverflow, "",
			"%s %s 超出 8 位定点范围（约 922 亿）", what, domain.DecimalText(oe.Value))
	}
	return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
		"计算%s时出错: %v", what, err)
}
