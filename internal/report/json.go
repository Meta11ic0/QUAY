package report

import (
	"encoding/json"
	"fmt"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// 版本与枚举。
const (
	// SchemaVersion 是三个 JSON 文件的 schema_version。
	SchemaVersion = 1

	// RunModeReplay 表示按保存的数据回放，RunModeLive 表示实时会话。
	RunModeReplay = "replay"
	RunModeLive   = "live"

	// summary.json 的 status。
	StatusCompleted   = "completed"
	StatusFailed      = "failed"
	StatusInterrupted = "interrupted"

	// summary.json 的 stop_reason，取值见设计书第 6 节。
	StopCompleted           = "completed"
	StopMaxBarsReached      = "max_bars_reached"
	StopUserInterrupted     = "user_interrupted"
	StopUpstreamInterrupted = "upstream_interrupted"
	StopDataError           = "data_error"
	StopIOError             = "io_error"
	StopInternalError       = "internal_error"
)

// stopStatus 是 stop_reason 到 status 的全函数。
var stopStatus = map[string]string{
	StopCompleted:           StatusCompleted,
	StopMaxBarsReached:      StatusCompleted,
	StopUserInterrupted:     StatusInterrupted,
	StopUpstreamInterrupted: StatusInterrupted,
	StopDataError:           StatusFailed,
	StopIOError:             StatusFailed,
	StopInternalError:       StatusFailed,
}

// StatusForStop 把 stop_reason 映射为 status；未知的 stop_reason 报错而不猜。
func StatusForStop(stop string) (string, error) {
	s, ok := stopStatus[stop]
	if !ok {
		return "", fmt.Errorf("未知的 stop_reason %q", stop)
	}
	return s, nil
}

// RunDoc 是 run.json，键序即字段序。回放时不写机器时间、路径与主机名，重复运行逐字节一致。
// 金额不会出现在这里：配置里的金额由 ConfigJSON 以字符串生成。
type RunDoc struct {
	SchemaVersion int             `json:"schema_version"`
	AppVersion    string          `json:"app_version"`
	RunMode       string          `json:"run_mode"`
	Source        string          `json:"source"`
	Market        string          `json:"market"`
	Instrument    string          `json:"instrument"`
	BaseUnit      string          `json:"base_unit"`
	QuoteUnit     string          `json:"quote_unit"`
	BarsSHA256    string          `json:"bars_sha256"`
	SignalsSHA256 string          `json:"signals_sha256"`
	ConfigSHA256  string          `json:"config_sha256"`
	Dataset       DatasetDoc      `json:"dataset"`
	Config        json.RawMessage `json:"config"`
}

// DatasetDoc 是 run.json 里的数据集子对象，各键逐键等于 dataset.json 的值。
type DatasetDoc struct {
	FromMS             int64  `json:"from_ms"`
	ToMS               int64  `json:"to_ms"`
	RowCount           int64  `json:"row_count"`
	MissingCount       int64  `json:"missing_count"`
	DuplicatesIgnored  int64  `json:"duplicates_ignored"`
	UnconfirmedSkipped int64  `json:"unconfirmed_skipped"`
	GapPolicy          string `json:"gap_policy"`
	TimeMode           string `json:"time_mode"`
}

// DatasetDocOf 由数据集元数据生成 run.json 的子对象。
func DatasetDocOf(m dataset.Metadata) DatasetDoc {
	return DatasetDoc{
		FromMS: m.FromMS, ToMS: m.ToMS, RowCount: m.RowCount, MissingCount: m.MissingCount,
		DuplicatesIgnored: m.DuplicatesIgnored, UnconfirmedSkipped: m.UnconfirmedSkipped,
		GapPolicy: m.GapPolicy, TimeMode: m.TimeMode,
	}
}

// configDoc 是规范化后的有效配置：键名与键序同 settings.json，金额为 8 位小数字符串，
// 整数为 JSON 整数。它本身就是一份合法的 settings.json，能被 ParseConfig 原样解析。
type configDoc struct {
	Mode            string       `json:"mode"`
	Strategy        *strategyDoc `json:"strategy,omitempty"`
	InitialCash     string       `json:"initial_cash"`
	MaxPositionBase string       `json:"max_position_base"`
	QtyStepBase     string       `json:"qty_step_base"`
	PriceStepQuote  string       `json:"price_step_quote"`
	MinOrderBase    string       `json:"min_order_base"`
	FeeBPS          int64        `json:"fee_bps"`
	SlippageBPS     int64        `json:"slippage_bps"`
	LatencyMS       int64        `json:"latency_ms"`
}

// strategyDoc 的参数由策略实例给出，键序固定，与校验同源。
type strategyDoc struct {
	ID     string          `json:"id"`
	Params json.RawMessage `json:"params"`
}

// ConfigJSON 由通过校验的配置生成快照。signals 模式省略 strategy 键（不写 null）。
func ConfigJSON(cfg *engine.Config) (json.RawMessage, error) {
	doc := configDoc{
		Mode:            string(cfg.Mode),
		InitialCash:     cfg.InitialCash.String(),
		MaxPositionBase: cfg.MaxPosition.String(),
		QtyStepBase:     cfg.QtyStep.String(),
		PriceStepQuote:  cfg.PriceStep.String(),
		MinOrderBase:    cfg.MinOrder.String(),
		FeeBPS:          cfg.FeeBPS,
		SlippageBPS:     cfg.SlippageBPS,
		LatencyMS:       cfg.LatencyMS,
	}
	if cfg.Strategy != nil {
		doc.Strategy = &strategyDoc{ID: cfg.StrategyID, Params: cfg.Strategy.Params()}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("生成配置快照失败: %w", err)
	}
	return raw, nil
}

// SummaryDoc 是 summary.json，键与类型按设计书第 6 节：计数与末根时刻是 JSON 整数，
// 金额、持仓与比例是字符串。它由账本算出的摘要填充，不经过任何浮点数。
type SummaryDoc struct {
	SchemaVersion     int    `json:"schema_version"`
	Status            string `json:"status"`
	BarsProcessed     int64  `json:"bars_processed"`
	SignalsCount      int64  `json:"signals_count"`
	FillsCount        int64  `json:"fills_count"`
	InitialCash       string `json:"initial_cash"`
	FinalCash         string `json:"final_cash"`
	FinalPosition     string `json:"final_position"`
	FinalEquity       string `json:"final_equity"`
	TotalFees         string `json:"total_fees"`
	ReturnRatio       string `json:"return_ratio"`
	MaxDrawdownRatio  string `json:"max_drawdown_ratio"`
	LastBarOpenTimeMS int64  `json:"last_bar_open_time_ms"`
	StopReason        string `json:"stop_reason"`
}

// SummaryFrom 由引擎的摘要与收尾原因生成 summary.json 的内容；status 由 stop_reason 查全函数得到。
func SummaryFrom(s engine.Summary, stopReason string) (SummaryDoc, error) {
	status, err := StatusForStop(stopReason)
	if err != nil {
		return SummaryDoc{}, err
	}
	return SummaryDoc{
		SchemaVersion:     SchemaVersion,
		Status:            status,
		BarsProcessed:     s.BarsProcessed,
		SignalsCount:      s.SignalsCount,
		FillsCount:        s.FillsCount,
		InitialCash:       s.InitialCash.String(),
		FinalCash:         s.FinalCash.String(),
		FinalPosition:     s.FinalPosition.String(),
		FinalEquity:       s.FinalEquity.String(),
		TotalFees:         s.TotalFees.String(),
		ReturnRatio:       s.ReturnRatio.String(),
		MaxDrawdownRatio:  s.MaxDrawdownRatio.String(),
		LastBarOpenTimeMS: s.LastBarOpenTimeMS,
		StopReason:        stopReason,
	}, nil
}

// FailureDoc 是 failure.json，最小字段见设计书第 6 节。
type FailureDoc struct {
	SchemaVersion int    `json:"schema_version"`
	Command       string `json:"command"`
	Source        string `json:"source"`
	ExitCode      int    `json:"exit_code"`
	Location      string `json:"location"`
	Reason        string `json:"reason"`
	Message       string `json:"message"`
}

// FailureJSON 由结构化错误生成 failure.json。它只接受 *domain.Fault，
// 并校验原因码在封闭清单内：不在清单内时报错，不替换成别的码。
// stderr 与 failure.json 出自同一个错误值，不会漂移。
func FailureJSON(f *domain.Fault, command, source string, exitCode int) ([]byte, error) {
	if f == nil {
		return nil, fmt.Errorf("没有可记录的错误")
	}
	if !domain.IsFailureReason(f.Reason) {
		return nil, fmt.Errorf("原因码 %q 不在 failure.json 的封闭清单内", f.Reason)
	}
	return encodeJSON(FailureDoc{
		SchemaVersion: SchemaVersion,
		Command:       command,
		Source:        source,
		ExitCode:      exitCode,
		Location:      f.Location,
		Reason:        f.Reason,
		Message:       f.Message,
	})
}

// RunJSON 序列化 run.json。
func RunJSON(doc RunDoc) ([]byte, error) { return encodeJSON(doc) }

// SummaryJSON 序列化 summary.json。
func SummaryJSON(doc SummaryDoc) ([]byte, error) { return encodeJSON(doc) }

// encodeJSON 用两空格缩进、LF 与末尾换行写出，与 dataset.json 的风格一致。
func encodeJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
