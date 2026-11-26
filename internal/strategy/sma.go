package strategy

import (
	"encoding/json"
	"math/big"

	"example.com/quay/internal/domain"
)

// SMAID 是简单均线目标策略的注册 ID。
const SMAID = "sma-target-v1"

func init() {
	Register(SMAID, newSMA)
}

// sma 保留最近 period 根收盘价。达到周期后用 close×period 与含当前价的
// 滚动和比较：大于则目标为 long_target_base，小于则目标为 0，相等时维持。
// 比较在大整数域进行，收盘价很高且周期很长时 close×period 会超出 int64。
type sma struct {
	period int
	target domain.Fixed
	closes []*big.Int
	sum    *big.Int
}

func newSMA(params json.RawMessage, c Constraints, path string) (Strategy, error) {
	// 参数字段的定位路径是 strategy.params，与 strategy.id、strategy 下直接出现的键区分开。
	pp := join(path, "params")
	fields, err := parseParams(params, []string{"period", "long_target_base"}, pp)
	if err != nil {
		return nil, err
	}
	period, err := intParam(fields, "period", pp)
	if err != nil {
		return nil, err
	}
	if period < 2 || period > 1000 {
		return nil, badParam("period", pp, "须为 2–1000 的整数，得到 %d", period)
	}
	target, err := fixedParam(fields, "long_target_base", pp)
	if err != nil {
		return nil, err
	}
	if target <= 0 {
		return nil, badParam("long_target_base", pp, "须为正数，得到 %s", target)
	}
	if int64(target)%int64(c.QtyStep) != 0 {
		return nil, badParam("long_target_base", pp, "须为 qty_step_base 的整数倍，得到 %s", target)
	}
	if target > c.MaxPosition {
		return nil, badParam("long_target_base", pp, "不得超过 max_position_base (%s)，得到 %s", c.MaxPosition, target)
	}
	// 该策略的目标只有 0 与 long_target_base 两种，没有部分成交，拒单、取消、过期都不改仓位，
	// 所以每张订单的数量都等于 long_target_base；小于最小下单量时每笔买入都会被整单拒绝。
	// 等于最小下单量放行。这是本策略自己的参数约束，不是通用账本规则。
	if target < c.MinOrder {
		return nil, badParam("long_target_base", pp,
			"不得小于 min_order_base (%s)，得到 %s；买入数量小于最小下单量会被整单拒绝，该策略无法建仓", c.MinOrder, target)
	}
	return &sma{period: int(period), target: target, sum: new(big.Int)}, nil
}

func (s *sma) ID() string { return SMAID }

// Params 返回规范化后的参数，键序固定。
func (s *sma) Params() json.RawMessage {
	b, err := json.Marshal(struct {
		Period         int    `json:"period"`
		LongTargetBase string `json:"long_target_base"`
	}{Period: s.period, LongTargetBase: s.target.String()})
	if err != nil {
		panic(err) // 两个基础类型的序列化不会失败
	}
	return b
}

func (s *sma) OnClose(close domain.Fixed, _, _ int64, _ domain.Fixed) Candidate {
	v := close.ToBig()
	if len(s.closes) < s.period {
		s.closes = append(s.closes, v)
		s.sum.Add(s.sum, v)
		if len(s.closes) < s.period {
			return Candidate{Maintain: true}
		}
	} else {
		oldest := s.closes[0]
		s.sum.Sub(s.sum, oldest)
		s.sum.Add(s.sum, v)
		s.closes = append(s.closes[1:], v)
	}
	scaled := new(big.Int).Mul(v, big.NewInt(int64(s.period)))
	switch scaled.Cmp(s.sum) {
	case 1:
		return Candidate{Target: s.target}
	case -1:
		return Candidate{Target: 0}
	}
	return Candidate{Maintain: true}
}

func (s *sma) Reset() {
	s.closes = nil
	s.sum = new(big.Int)
}
