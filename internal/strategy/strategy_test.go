package strategy

import (
	"errors"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
)

func smaFor(t *testing.T, params string, c Constraints) Strategy {
	t.Helper()
	s, err := New(SMAID, []byte(params), c, "strategy")
	if err != nil {
		t.Fatalf("New(%s): %v", params, err)
	}
	return s
}

var defaultConstraints = Constraints{
	MaxPosition: domain.MustFixed("0.01000000"),
	QtyStep:     domain.MustFixed("0.00000001"),
	MinOrder:    domain.MustFixed("0.00000001"),
}

const goldenParams = `{"period":2,"long_target_base":"0.01000000"}`

func TestSMATriState(t *testing.T) {
	type step struct {
		close string
		want  string // "maintain" 或目标仓位
	}
	cases := []struct {
		desc  string
		steps []step
	}{
		{"黄金路径：暖机后持续高于均值，末根相等维持", []step{
			{"100", "maintain"}, {"101", "0.01000000"}, {"110", "0.01000000"},
			{"120", "0.01000000"}, {"120", "maintain"},
		}},
		{"收盘低于均值给出目标 0；随后收盘重新高于均值给出目标", []step{
			{"100", "maintain"}, {"101", "0.01000000"}, {"110", "0.01000000"},
			{"99", "0.00000000"}, {"100", "0.01000000"},
		}},
		{"相等时维持：不产生候选", []step{
			{"100", "maintain"}, {"101", "0.01000000"}, {"101", "maintain"},
		}},
	}
	for _, c := range cases {
		s := smaFor(t, goldenParams, defaultConstraints)
		for i, st := range c.steps {
			got := s.OnClose(domain.MustFixed(st.close), int64(i)*60000, int64(i+1)*60000, 0)
			if st.want == "maintain" {
				if !got.Maintain {
					t.Errorf("%s 第 %d 步: 应维持，得到目标 %s", c.desc, i, got.Target)
				}
			} else if got.Maintain || got.Target.String() != st.want {
				t.Errorf("%s 第 %d 步: got %v want %s", c.desc, i, got, st.want)
			}
		}
	}
}

func TestSMAWarmupAndReset(t *testing.T) {
	s := smaFor(t, `{"period":1000,"long_target_base":"0.01000000"}`, defaultConstraints)
	for i := 0; i < 999; i++ {
		if got := s.OnClose(domain.MustFixed("100"), int64(i)*60000, int64(i+1)*60000, 0); !got.Maintain {
			t.Fatalf("第 %d 根仍在暖机，不应产生候选", i)
		}
	}
	s2 := smaFor(t, goldenParams, defaultConstraints)
	s2.OnClose(domain.MustFixed("100"), 0, 60000, 0)
	s2.OnClose(domain.MustFixed("101"), 60000, 120000, 0)
	s2.Reset()
	// 缺口后重新暖机：第一根只更新状态。
	if got := s2.OnClose(domain.MustFixed("200"), 300000, 360000, 0); !got.Maintain {
		t.Fatalf("Reset 后第一根应处于暖机，得到目标 %s", got.Target)
	}
	if got := s2.OnClose(domain.MustFixed("300"), 360000, 420000, 0); got.Maintain || got.Target.String() != "0.01000000" {
		t.Fatalf("Reset 后第二根应给出目标，得到 %v", got)
	}
}

// close×period 超出 int64：精确算术下后者更大，应给出目标；
// 若用 int64 直乘，乘积回绕为负、判断翻转为 0。
func TestSMAProductBeyondInt64(t *testing.T) {
	s := smaFor(t, goldenParams, defaultConstraints)
	s.OnClose(domain.MustFixed("46116860184.27387903"), 0, 60000, 0)
	got := s.OnClose(domain.MustFixed("46116860184.27387904"), 60000, 120000, 0)
	if got.Maintain || got.Target.String() != "0.01000000" {
		t.Fatalf("应给出目标 0.01000000，得到 %v", got)
	}
}

func TestSMAParamsValid(t *testing.T) {
	for _, p := range []string{
		goldenParams,
		`{"period":1000,"long_target_base":"1.00000000"}`,
		`{"long_target_base":"0.01","period":2}`,
	} {
		c := Constraints{MaxPosition: domain.MustFixed("1"), QtyStep: domain.MustFixed("0.01"), MinOrder: domain.MustFixed("0.01")}
		if _, err := New(SMAID, []byte(p), c, "strategy"); err != nil {
			t.Errorf("合法参数 %s 被拒: %v", p, err)
		}
	}
}

func TestSMAParamsInvalid(t *testing.T) {
	// 参数字段的定位路径须含 params 一层，与 strategy.id 以及 strategy 下直接出现的键区分开。
	cons := Constraints{MaxPosition: domain.MustFixed("0.01"), QtyStep: domain.MustFixed("0.01"), MinOrder: domain.MustFixed("0.01")}
	cases := []struct{ desc, params, loc string }{
		{"缺 period", `{"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"缺 long_target_base", `{"period":2}`, "strategy.params.long_target_base"},
		{"未知字段", `{"period":2,"long_target_base":"0.01000000","periodd":1}`, "strategy.params.periodd"},
		{"键名大小写变体", `{"Period":2,"long_target_base":"0.01000000"}`, "strategy.params.Period"},
		{"重复键", `{"period":2,"period":3,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"null", `{"period":null,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"尾随垃圾", `{"period":2,"long_target_base":"0.01000000"} x`, "strategy.params"},
		{"period 为 1", `{"period":1,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"period 为 1001", `{"period":1001,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"period 带小数", `{"period":2.5,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"period 为字符串", `{"period":"2","long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"period 带指数", `{"period":1e1,"long_target_base":"0.01000000"}`, "strategy.params.period"},
		{"目标为零", `{"period":2,"long_target_base":"0.00000000"}`, "strategy.params.long_target_base"},
		{"目标为负", `{"period":2,"long_target_base":"-0.01000000"}`, "strategy.params.long_target_base"},
		{"目标不是数字字符串", `{"period":2,"long_target_base":0.01}`, "strategy.params.long_target_base"},
		{"目标不合步进", `{"period":2,"long_target_base":"0.01500000"}`, "strategy.params.long_target_base"},
		{"目标超上限", `{"period":2,"long_target_base":"0.02000000"}`, "strategy.params.long_target_base"},
	}
	for _, c := range cases {
		_, err := New(SMAID, []byte(c.params), cons, "strategy")
		var f *domain.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: 应报 *domain.Fault，得到 %T %v", c.desc, err, err)
			continue
		}
		if f.Kind != domain.FaultInput || f.Location != c.loc {
			t.Errorf("%s: kind=%d loc=%q，want kind=Input loc=%q（%v）", c.desc, f.Kind, f.Location, c.loc, err)
		}
		// 定位已由 Location 承载，消息里不应再重复路径。
		if strings.Contains(f.Message, c.loc) {
			t.Errorf("%s: 消息不应重复定位路径: %q", c.desc, f.Message)
		}
	}
}

func TestUnknownStrategy(t *testing.T) {
	_, err := New("no-such", []byte(`{}`), defaultConstraints, "strategy")
	var f *domain.Fault
	if !errors.As(err, &f) || f.Reason != "unknown_strategy" || f.Location != "strategy.id" {
		t.Fatalf("未知策略应报输入错误并定位到 strategy.id: %v", err)
	}
	if ids := IDs(); len(ids) != 1 || ids[0] != SMAID {
		t.Fatalf("IDs() = %v", ids)
	}
}

// 目标不得小于最小下单量：该策略每张订单的数量都等于 long_target_base，
// 小于最小下单量时每笔买入都会被整单拒绝。等于最小下单量放行。
func TestSMAMinOrderConstraint(t *testing.T) {
	cons := Constraints{MaxPosition: domain.MustFixed("0.05"), QtyStep: domain.MustFixed("0.01"), MinOrder: domain.MustFixed("0.02")}
	mk := func(target string) (Strategy, error) {
		return New(SMAID, []byte(`{"period":2,"long_target_base":"`+target+`"}`), cons, "strategy")
	}
	// 等于最小下单量与大于最小下单量都放行。
	for _, target := range []string{"0.02000000", "0.03000000"} {
		if _, err := mk(target); err != nil {
			t.Errorf("目标 %s 不小于最小下单量，应放行: %v", target, err)
		}
	}
	// 小于最小下单量：输入错误，定位在参数上，消息含两个值。
	_, err := mk("0.01000000")
	var f *domain.Fault
	if !errors.As(err, &f) || f.Kind != domain.FaultInput || f.Location != "strategy.params.long_target_base" {
		t.Fatalf("目标小于最小下单量应报输入错误: %v", err)
	}
	for _, want := range []string{"不得小于 min_order_base (0.02000000)", "得到 0.01000000", "无法建仓"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("消息应含 %q: %q", want, f.Message)
		}
	}
	// 检查次序：同时不合步进且小于最小下单量时，先报步进那条。
	_, err = mk("0.01500000")
	if !errors.As(err, &f) || !strings.Contains(f.Message, "qty_step_base 的整数倍") {
		t.Fatalf("不合步进应先于最小下单量报出: %v", err)
	}
}

// 约束本身不全为正数是编程错误：按内部错误处理，不让「目标不小于最小下单量」静默失效。
func TestBadConstraintsIsInternalError(t *testing.T) {
	for _, c := range []Constraints{
		{MaxPosition: 1, QtyStep: 1, MinOrder: 0},
		{MaxPosition: 0, QtyStep: 1, MinOrder: 1},
		{MaxPosition: 1, QtyStep: 0, MinOrder: 1},
	} {
		_, err := New(SMAID, []byte(goldenParams), c, "strategy")
		var f *domain.Fault
		if !errors.As(err, &f) || f.Kind != domain.FaultInternal || f.Reason != domain.ReasonEngineInvariant {
			t.Errorf("约束 %+v 应报内部错误，得到 %v", c, err)
		}
	}
}
