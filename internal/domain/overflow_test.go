package domain

import (
	"errors"
	"math/big"
	"strings"
	"testing"
)

func TestOverflowErrorCarriesExactValue(t *testing.T) {
	v := new(big.Int).Add(big.NewInt(1<<62), big.NewInt(1<<62)) // 2^63
	_, err := FromBig(v)
	var oe *OverflowError
	if !errors.As(err, &oe) || !errors.Is(err, ErrOverflow) {
		t.Fatalf("越界应返回可用 errors.Is 识别的 *OverflowError: %v", err)
	}
	if oe.Value.Cmp(v) != 0 {
		t.Fatalf("OverflowError 应带出精确值: %s", oe.Value)
	}
	// 改动返回的错误对象不影响原值；DecimalText 按带符号的 8 位小数格式化。
	oe.Value.Add(oe.Value, big.NewInt(1))
	if v.Cmp(big.NewInt(1<<62)) <= 0 {
		t.Fatal("原值被改动")
	}
	cases := []struct {
		v    *big.Int
		want string
	}{
		{big.NewInt(0), "0.00000000"},
		{big.NewInt(1), "0.00000001"},
		{big.NewInt(123456789), "1.23456789"},
		{big.NewInt(-150000000), "-1.50000000"},
		{v, "92233720368.54775808"},
	}
	for _, c := range cases {
		if got := DecimalText(c.v); got != c.want {
			t.Errorf("DecimalText(%s) = %q, want %q", c.v, got, c.want)
		}
	}
}

func TestFixedOverflowMessageStatesRange(t *testing.T) {
	_, err := ParseFixed("100000000000")
	// 配置解析与账本计算用同一口径说明超出定点范围，而不是只说「溢出」。
	if err == nil || !strings.Contains(err.Error(), "超出 8 位定点范围（约 922 亿）") {
		t.Fatalf("溢出文案应点明范围: %v", err)
	}
	if _, err := ParseFixed("92233720368.54775807"); err != nil {
		t.Errorf("上限本身应可解析: %v", err)
	}
}

func TestFailureReasonsAreClosed(t *testing.T) {
	for _, ok := range []string{ReasonFixedPointOverflow, ReasonEngineInvariant} {
		if !IsFailureReason(ok) {
			t.Errorf("%q 应在清单内", ok)
		}
	}
	// 内部调用点的旧名字不在清单内，写出 failure.json 时会被入口拒绝。
	for _, bad := range []string{"", "arithmetic", "bar_overlap", "engine_failed", "out_exists", "internal_error"} {
		if IsFailureReason(bad) {
			t.Errorf("%q 不应在清单内", bad)
		}
	}
}
