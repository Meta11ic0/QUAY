// Package engine 实现唯一处理循环、时间规则与模拟执行模型，
// 并承载回测配置（settings.json）的加载与校验。
package engine

import (
	"encoding/json"
	"errors"
	"strings"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// Mode 是配置的运行模式。
type Mode string

const (
	ModeStrategy Mode = "strategy"
	ModeSignals  Mode = "signals"
)

// Config 是通过全部校验的模拟参数。
type Config struct {
	Mode        Mode
	StrategyID  string
	Strategy    strategy.Strategy // signals 模式下为 nil
	InitialCash domain.Fixed
	MaxPosition domain.Fixed
	QtyStep     domain.Fixed
	PriceStep   domain.Fixed
	MinOrder    domain.Fixed
	FeeBPS      int64
	SlippageBPS int64
	LatencyMS   int64
}

var configSchema = domain.Schema{
	"":         {"mode", "strategy", "initial_cash", "max_position_base", "qty_step_base", "price_step_quote", "min_order_base", "fee_bps", "slippage_bps", "latency_ms"},
	"strategy": {"id", "params"},
}

const (
	maxBPS     = 1000
	maxLatency = 600000
	// basisDen 是基点的分母：1 基点等于万分之一。
	basisDen = 10000
)

// ParseConfig 以严格规则解析并校验 settings.json。它是字节入参的纯函数，
// 所有错误都是 *domain.Fault（输入错误），Location 为 JSON 点路径。
func ParseConfig(raw []byte) (*Config, error) {
	if err := domain.WalkStrict(raw, configSchema.Accept); err != nil {
		return nil, jsonFault(err)
	}
	f, err := domain.Fields(raw)
	if err != nil {
		return nil, domain.NewFault(domain.FaultInput, "bad_config", "", "配置须为 JSON 对象")
	}

	modeRaw, ok := f["mode"]
	if !ok {
		return nil, missingField("mode")
	}
	modeStr, err := domain.DecodeString(modeRaw)
	if err != nil {
		return nil, badField("mode", "%v", err)
	}
	if modeStr != string(ModeStrategy) && modeStr != string(ModeSignals) {
		return nil, badField("mode", "须为 strategy 或 signals，得到 %q", modeStr)
	}
	cfg := &Config{Mode: Mode(modeStr)}

	// strategy 字段的有无须与 mode 一致；其参数语义在账户字段校验之后检查。
	stratRaw, hasStrategy := f["strategy"]
	if cfg.Mode == ModeStrategy && !hasStrategy {
		return nil, missingField("strategy")
	}
	if cfg.Mode == ModeSignals && hasStrategy {
		return nil, badField("strategy", "mode=signals 时不得出现 strategy 字段")
	}
	var stratID string
	var paramsRaw json.RawMessage
	if hasStrategy {
		sf, err := domain.Fields(stratRaw)
		if err != nil {
			return nil, badField("strategy", "须为 JSON 对象")
		}
		idRaw, ok := sf["id"]
		if !ok {
			return nil, missingField("strategy.id")
		}
		if stratID, err = domain.DecodeString(idRaw); err != nil {
			return nil, badField("strategy.id", "%v", err)
		}
		paramsRaw, ok = sf["params"]
		if !ok {
			return nil, missingField("strategy.params")
		}
		if !isJSONObject(paramsRaw) {
			return nil, badField("strategy.params", "须为 JSON 对象")
		}
	}

	// 语法：十进制金额与整数。
	cfg.InitialCash, err = fixedField(f, "initial_cash")
	if err != nil {
		return nil, err
	}
	cfg.MaxPosition, err = fixedField(f, "max_position_base")
	if err != nil {
		return nil, err
	}
	cfg.QtyStep, err = fixedField(f, "qty_step_base")
	if err != nil {
		return nil, err
	}
	cfg.PriceStep, err = fixedField(f, "price_step_quote")
	if err != nil {
		return nil, err
	}
	cfg.MinOrder, err = fixedField(f, "min_order_base")
	if err != nil {
		return nil, err
	}
	if cfg.FeeBPS, err = intField(f, "fee_bps"); err != nil {
		return nil, err
	}
	if cfg.SlippageBPS, err = intField(f, "slippage_bps"); err != nil {
		return nil, err
	}
	if cfg.LatencyMS, err = intField(f, "latency_ms"); err != nil {
		return nil, err
	}

	// 语义：按契约顺序。
	if cfg.InitialCash <= 0 {
		return nil, badField("initial_cash", "须为正数，得到 %s", cfg.InitialCash)
	}
	if cfg.QtyStep <= 0 {
		return nil, badField("qty_step_base", "须为正数，得到 %s", cfg.QtyStep)
	}
	if cfg.PriceStep <= 0 {
		return nil, badField("price_step_quote", "须为正数，得到 %s", cfg.PriceStep)
	}
	if cfg.MinOrder <= 0 {
		return nil, badField("min_order_base", "须为正数，得到 %s", cfg.MinOrder)
	}
	if cfg.MaxPosition < cfg.MinOrder {
		return nil, badField("max_position_base", "须不小于 min_order_base (%s)，得到 %s", cfg.MinOrder, cfg.MaxPosition)
	}
	if int64(cfg.MaxPosition)%int64(cfg.QtyStep) != 0 {
		return nil, badField("max_position_base", "须为 qty_step_base 的整数倍，得到 %s", cfg.MaxPosition)
	}
	if int64(cfg.MinOrder)%int64(cfg.QtyStep) != 0 {
		return nil, badField("min_order_base", "须为 qty_step_base 的整数倍，得到 %s", cfg.MinOrder)
	}
	if cfg.FeeBPS < 0 || cfg.FeeBPS > maxBPS {
		return nil, badField("fee_bps", "须为 0–%d 的整数，得到 %d", maxBPS, cfg.FeeBPS)
	}
	if cfg.SlippageBPS < 0 || cfg.SlippageBPS > maxBPS {
		return nil, badField("slippage_bps", "须为 0–%d 的整数，得到 %d", maxBPS, cfg.SlippageBPS)
	}
	if cfg.LatencyMS < 0 || cfg.LatencyMS > maxLatency {
		return nil, badField("latency_ms", "须为 0–%d 的整数，得到 %d", maxLatency, cfg.LatencyMS)
	}

	if hasStrategy {
		strat, err := strategy.New(stratID, paramsRaw, strategy.Constraints{
			MaxPosition: cfg.MaxPosition,
			QtyStep:     cfg.QtyStep,
			MinOrder:    cfg.MinOrder,
		}, "strategy")
		if err != nil {
			return nil, err
		}
		cfg.StrategyID = stratID
		cfg.Strategy = strat
	}
	return cfg, nil
}

func isJSONObject(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return true
		}
		return false
	}
	return false
}

// missingField 报告必填字段缺失。顶层字段的定位留空、消息写键名（与 S0、S1 只报第一处的做法一致）；
// 嵌套字段的定位写点路径、消息只写末级键名，不重复路径。
func missingField(key string) error {
	path, name := "", key
	if i := strings.LastIndex(key, "."); i >= 0 {
		path, name = key, key[i+1:]
	}
	return domain.NewFault(domain.FaultInput, "missing_field", path, "缺少必填字段 %s", name)
}

func badField(path, format string, a ...any) error {
	return domain.NewFault(domain.FaultInput, "bad_field", path, format, a...)
}

func jsonFault(err error) error {
	var je *domain.JSONError
	if errors.As(err, &je) {
		// 位置由 Location 承载，消息里不再重复路径。
		return domain.NewFault(domain.FaultInput, "bad_json", je.Path, "%s", je.Message)
	}
	return domain.NewFault(domain.FaultInput, "bad_json", "", "%v", err)
}

func fixedField(f map[string]json.RawMessage, key string) (domain.Fixed, error) {
	raw, ok := f[key]
	if !ok {
		return 0, missingField(key)
	}
	s, err := domain.DecodeString(raw)
	if err != nil {
		return 0, badField(key, "%v", err)
	}
	v, err := domain.ParseFixed(s)
	if err != nil {
		return 0, badField(key, "%v", err)
	}
	return v, nil
}

func intField(f map[string]json.RawMessage, key string) (int64, error) {
	raw, ok := f[key]
	if !ok {
		return 0, missingField(key)
	}
	v, err := domain.DecodeInt(raw)
	if err != nil {
		return 0, badField(key, "%v", err)
	}
	return v, nil
}
