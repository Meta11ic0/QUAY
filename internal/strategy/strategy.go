// Package strategy 维护策略注册表、参数校验与内置策略实现。
package strategy

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"example.com/quay/internal/domain"
)

// Candidate 是策略在一根收盘 K 线之后给出的目标仓位候选。
// Maintain 为 true 表示不产生候选，维持已有意向或仓位。
type Candidate struct {
	Maintain bool
	Target   domain.Fixed
}

// Constraints 是策略参数校验所需的账户约束，由配置加载器从已校验的配置传入。
// 三项都必须为正：MinOrder 为零会让「目标不小于最小下单量」的约束静默失效。
type Constraints struct {
	MaxPosition domain.Fixed
	QtyStep     domain.Fixed
	MinOrder    domain.Fixed
}

// Strategy 是内置策略接口。实现只能依据当前及过去的收盘数据做判断，
// 当前意向由引擎管理。引擎在稀疏缺口处调用 Reset 清空窗口。
type Strategy interface {
	ID() string
	OnClose(close domain.Fixed, closeTimeMS, availableAtMS int64, position domain.Fixed) Candidate
	Reset()
	// Params 返回规范化后的参数：键序固定、金额为 8 位小数字符串，供运行记录的配置快照使用。
	Params() json.RawMessage
}

// Factory 按参数构造策略实例；path 为该策略对象在配置中的 JSON 点路径，
// 参数字段的定位以其下的 params 为准。
type Factory func(params json.RawMessage, c Constraints, path string) (Strategy, error)

var registry = map[string]Factory{}

// Register 登记 ID 到构造函数；重复登记视为编程错误。
func Register(id string, f Factory) {
	if _, dup := registry[id]; dup {
		panic("strategy: 重复登记 " + id)
	}
	registry[id] = f
}

// IDs 按字典序列出已注册的策略 ID。
func IDs() []string {
	ids := make([]string, 0, len(registry))
	for id := range registry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// New 按 ID 与参数构造策略，校验失败返回 *domain.Fault（输入错误）。
// 出错位置由 Location 承载，消息里不再重复路径。
func New(id string, params json.RawMessage, c Constraints, path string) (Strategy, error) {
	if c.MaxPosition <= 0 || c.QtyStep <= 0 || c.MinOrder <= 0 {
		return nil, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"策略约束须全为正数（max_position=%s qty_step=%s min_order=%s）", c.MaxPosition, c.QtyStep, c.MinOrder)
	}
	f, ok := registry[id]
	if !ok {
		return nil, domain.NewFault(domain.FaultInput, "unknown_strategy", join(path, "id"),
			"未知策略 %q，已注册的策略: %s", id, strings.Join(IDs(), ", "))
	}
	return f(params, c, path)
}

func join(path, key string) string {
	if path == "" || key == "" {
		return path + key
	}
	return path + "." + key
}

func missingParam(key, path string) error {
	return domain.NewFault(domain.FaultInput, "missing_field", join(path, key), "缺少必填字段 %s", key)
}

func badParam(key, path, format string, a ...any) error {
	return domain.NewFault(domain.FaultInput, "bad_field", join(path, key), format, a...)
}

// fixedParam 解析一个必填的十进制定点字符串参数。
func fixedParam(fields map[string]json.RawMessage, key, path string) (domain.Fixed, error) {
	raw, ok := fields[key]
	if !ok {
		return 0, missingParam(key, path)
	}
	s, err := domain.DecodeString(raw)
	if err != nil {
		return 0, badParam(key, path, "%v", err)
	}
	v, err := domain.ParseFixed(s)
	if err != nil {
		return 0, badParam(key, path, "%v", err)
	}
	return v, nil
}

// intParam 解析一个必填的整数参数。
func intParam(fields map[string]json.RawMessage, key, path string) (int64, error) {
	raw, ok := fields[key]
	if !ok {
		return 0, missingParam(key, path)
	}
	v, err := domain.DecodeInt(raw)
	if err != nil {
		return 0, badParam(key, path, "%v", err)
	}
	return v, nil
}

// parseParams 以严格 JSON 规则解析参数对象，拒绝未知字段；
// path 为参数对象在完整配置中的点路径。
func parseParams(params json.RawMessage, keys []string, path string) (map[string]json.RawMessage, error) {
	schema := domain.Schema{"": keys}
	if err := domain.WalkStrict(params, schema.Accept); err != nil {
		var je *domain.JSONError
		if errors.As(err, &je) {
			return nil, domain.NewFault(domain.FaultInput, "bad_params", join(path, je.Path), "%s", je.Message)
		}
		return nil, domain.NewFault(domain.FaultInput, "bad_params", path, "%v", err)
	}
	fields, err := domain.Fields(params)
	if err != nil {
		return nil, domain.NewFault(domain.FaultInput, "bad_params", path, "须为 JSON 对象")
	}
	return fields, nil
}
