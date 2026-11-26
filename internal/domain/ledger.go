package domain

// 账本行类型与枚举，对应设计书第 6 节的四个 CSV。

// signals.csv 的 result。
const (
	ResultAccepted      = "accepted"
	ResultUnchanged     = "unchanged"
	ResultDuplicate     = "duplicate"
	ResultRejected      = "rejected"
	ResultIgnored       = "ignored"
	ResultOutsideWindow = "outside_window"
	ResultGapSkipped    = "gap_skipped"
)

// signals.csv 的 reason。accepted、duplicate、outside_window、gap_skipped 留空。
const (
	ReasonTargetEqualsPending  = "target_equals_pending"
	ReasonTargetEqualsPosition = "target_equals_position"
	ReasonPendingLocked        = "pending_locked"
	ReasonTargetNegative       = "target_negative"
	ReasonTargetLimit          = "target_limit"
	ReasonQtyStep              = "qty_step"
)

// orders.csv 的 status。
const (
	OrderFilled    = "filled"
	OrderRejected  = "rejected"
	OrderCancelled = "cancelled"
	OrderExpired   = "expired"
)

// orders.csv 的 reason。filled 留空。
const (
	ReasonBelowMinOrder        = "below_min_order"
	ReasonInsufficientPosition = "insufficient_position"
	ReasonPriceZero            = "price_zero"
	ReasonNotionalZero         = "notional_zero"
	ReasonInsufficientCash     = "insufficient_cash"
	ReasonNegativeNetProceeds  = "negative_net_proceeds"
	ReasonGapCancelled         = "gap_cancelled"
	ReasonSessionInterrupted   = "session_interrupted"
	ReasonExpiredEnd           = "expired_end"
)

// 方向。
const (
	SideBuy  = "buy"
	SideSell = "sell"
)

// Signal 是 signals.csv 的一行。
type Signal struct {
	Source        string
	ID            string
	EventTimeMS   int64
	AvailableAtMS int64
	Target        Fixed
	Result        string
	Reason        string
}

// Order 是 orders.csv 的一行，记录每个进入待执行席位的意向及其终态。
type Order struct {
	Source          string
	SignalID        string
	Target          Fixed
	Side            string // buy 或 sell，进入席位时确定
	Qty             Fixed  // 进入席位时的 |目标−持仓|
	Status          string
	Reason          string
	ZeroVolumeSkips int64
}

// Fill 是 fills.csv 的一行。
type Fill struct {
	Source            string
	SignalID          string
	Side              string
	Qty               Fixed
	Price             Fixed
	Notional          Fixed
	Fee               Fixed
	ModeledFillTimeMS int64
	RecordedAtMS      int64
	CashAfter         Fixed
	PositionAfter     Fixed
}

// Equity 是 equity.csv 的一行，同一根 K 线只写一条。
type Equity struct {
	BarOpenTimeMS int64
	AvailableAtMS int64
	Close         Fixed
	Cash          Fixed
	Position      Fixed
	Equity        Fixed
	Drawdown      Fixed
}
