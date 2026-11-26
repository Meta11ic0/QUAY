package domain

import (
	"errors"
	"math/big"
	"testing"
)

// 舍入矩阵（S2 共识第 29 条）：每条计算规则配整除、需向上、需向下三类行。
// 期望值均为手算字面值。

func TestRatioStepPrices(t *testing.T) {
	step := MustFixed("0.01")
	cases := []struct {
		desc string
		open string
		num  int64
		up   bool
		want string
	}{
		{"买价需向上：100.03×1.0005=100.080015", "100.03", 10005, true, "100.09000000"},
		{"卖价需向下：100.03×0.9995=99.979985", "100.03", 9995, false, "99.97000000"},
		{"买价整除：110×1.01=111.10", "110", 10100, true, "111.10000000"},
		{"卖价整除：120×0.99=118.80", "120", 9900, false, "118.80000000"},
		{"买价整除：120×1.0005=120.06", "120", 10005, true, "120.06000000"},
		{"卖价舍成 0：0.01×0.9995=0.0099995", "0.01", 9995, false, "0.00000000"},
	}
	for _, c := range cases {
		open := MustFixed(c.open)
		var got Fixed
		var err error
		if c.up {
			got, err = RatioStepCeil(open, c.num, 10000, step)
		} else {
			got, err = RatioStepFloor(open, c.num, 10000, step)
		}
		if err != nil {
			t.Fatalf("%s: %v", c.desc, err)
		}
		if got.String() != c.want {
			t.Errorf("%s: got %s want %s", c.desc, got, c.want)
		}
	}
}

func TestNotionalAndFee(t *testing.T) {
	qty := MustFixed("0.12345678")
	cases := []struct {
		desc string
		fn   func() (Fixed, error)
		want string
	}{
		{"买入名义需向上：100.09×0.12345678", func() (Fixed, error) { return MulCeil(MustFixed("100.09"), qty) }, "12.35678912"},
		{"卖出名义需向下：99.97×0.12345678", func() (Fixed, error) { return MulFloor(MustFixed("99.97"), qty) }, "12.34197429"},
		{"买入名义整除：111.10×1", func() (Fixed, error) { return MulCeil(MustFixed("111.10"), MustFixed("1")) }, "111.10000000"},
		{"手续费需向上：12.35678912×10/10000", func() (Fixed, error) { return MulRatioCeil(MustFixed("12.35678912"), 10, 10000) }, "0.01235679"},
		{"手续费需向上：12.34197429×10/10000", func() (Fixed, error) { return MulRatioCeil(MustFixed("12.34197429"), 10, 10000) }, "0.01234198"},
		{"手续费整除：111.10×100/10000", func() (Fixed, error) { return MulRatioCeil(MustFixed("111.10"), 100, 10000) }, "1.11100000"},
		{"市值需向下：100.03×0.12345678", func() (Fixed, error) { return MulFloor(MustFixed("100.03"), qty) }, "12.34938170"},
		{"市值整除：120×0.01", func() (Fixed, error) { return MulFloor(MustFixed("120"), MustFixed("0.01")) }, "1.20000000"},
	}
	for _, c := range cases {
		got, err := c.fn()
		if err != nil {
			t.Fatalf("%s: %v", c.desc, err)
		}
		if got.String() != c.want {
			t.Errorf("%s: got %s want %s", c.desc, got, c.want)
		}
	}
}

func TestRatioRoundHalf(t *testing.T) {
	cases := []struct {
		desc string
		num  string
		den  string
		want string
	}{
		// 比值 1.5e-8：四舍五入与银行家舍入同为 0.00000002，截断为 0.00000001。
		{"半值 1.5e-8 进位", "0.00000003", "2.00000000", "0.00000002"},
		// 比值恰为 0.5e-8：四舍五入得 0.00000001，银行家舍入与截断得 0.00000000。
		{"半值 0.5e-8 进位", "0.00000001", "2.00000000", "0.00000001"},
		{"负半值按绝对值进位", "-0.00000001", "2.00000000", "-0.00000001"},
		{"收益率向下：-0.0018006/1000", "-0.00180060", "1000", "-0.00000180"},
		{"回撤：0.0018006/1000", "0.00180060", "1000", "0.00000180"},
		{"回撤整除：2.211/1000", "2.21100000", "1000", "0.00221100"},
		{"回撤需舍入：2.388/1007.789", "2.38800000", "1007.78900000", "0.00236954"},
		{"零不输出负零", "0", "1000", "0.00000000"},
		{"整比：0.5/2", "0.5", "2", "0.25000000"},
	}
	for _, c := range cases {
		got, err := RatioRound(MustFixed(c.num), MustFixed(c.den))
		if err != nil {
			t.Fatalf("%s: %v", c.desc, err)
		}
		if got.String() != c.want {
			t.Errorf("%s: got %s want %s", c.desc, got, c.want)
		}
	}
}

// 一步取整（RatioStep）与两步取整（先比值取整再取步进）等价。
func TestSingleVsTwoStepRounding(t *testing.T) {
	step := MustFixed("0.01")
	for i := 0; i < 400; i++ {
		a := Fixed(int64(i) * 3_000_000) // 每 0.03 一档，覆盖各种小数尾
		for _, num := range []int64{10005, 9995, 10000} {
			oneC, err := RatioStepCeil(a, num, 10000, step)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := MulRatioCeil(a, num, 10000)
			if err != nil {
				t.Fatal(err)
			}
			twoC, err := RoundStepUp(rc, step)
			if err != nil {
				t.Fatal(err)
			}
			oneF, _ := RatioStepFloor(a, num, 10000, step)
			rf, err := MulRatioFloor(a, num, 10000)
			if err != nil {
				t.Fatal(err)
			}
			twoF, err := RoundStepDown(rf, step)
			if err != nil {
				t.Fatal(err)
			}
			if oneC != twoC || oneF != twoF {
				t.Fatalf("a=%s num=%d: 一步与两步不等价 ceil %s/%s floor %s/%s", a, num, oneC, twoC, oneF, twoF)
			}
		}
	}
}

func TestArithOverflowAndDomain(t *testing.T) {
	max := Fixed(9_223_372_036_854_775_807)
	if _, err := FromBig(new(big.Int).Lsh(big.NewInt(1), 63)); !errors.Is(err, ErrOverflow) {
		t.Errorf("FromBig(2^63) 应溢出，得到 %v", err)
	}
	if _, err := MulCeil(max, MustFixed("2")); !errors.Is(err, ErrOverflow) {
		t.Errorf("MulCeil 溢出未报错: %v", err)
	}
	if _, err := Add(max, 1); !errors.Is(err, ErrOverflow) {
		t.Errorf("Add 溢出未报错: %v", err)
	}
	if _, err := Sub(Fixed(-max-1), 1); !errors.Is(err, ErrOverflow) {
		t.Errorf("Sub 下溢未报错: %v", err)
	}
	if _, err := MulFloor(MustFixed("-1"), MustFixed("1")); !errors.Is(err, ErrDomain) {
		t.Errorf("MulFloor 负数入参未拒绝: %v", err)
	}
	if _, err := MulRatioCeil(MustFixed("1"), -1, 10); !errors.Is(err, ErrDomain) {
		t.Errorf("MulRatioCeil 负分子未拒绝: %v", err)
	}
	if _, err := MulRatioCeil(MustFixed("1"), 1, 0); !errors.Is(err, ErrDomain) {
		t.Errorf("MulRatioCeil 零分母未拒绝: %v", err)
	}
	if _, err := RoundStepUp(MustFixed("1"), 0); !errors.Is(err, ErrDomain) {
		t.Errorf("RoundStepUp 零步进未拒绝: %v", err)
	}
	if _, err := RatioRound(MustFixed("1"), 0); !errors.Is(err, ErrDomain) {
		t.Errorf("RatioRound 零分母未拒绝: %v", err)
	}
	// 上限本身可用。
	if got, err := Add(max, 0); err != nil || got != max {
		t.Errorf("上限加零: %s %v", got, err)
	}
}

func TestCheckedAddSubExact(t *testing.T) {
	cases := []struct{ a, b, want string }{
		{"1000.00000000", "1.20060000", "1001.20060000"},
		{"1000.00000000", "-1.20180060", "998.79819940"},
		{"887.78900000", "117.61200000", "1005.40100000"},
	}
	for _, c := range cases {
		got, err := Add(MustFixed(c.a), MustFixed(c.b))
		if err != nil || got.String() != c.want {
			t.Errorf("%s + %s: got %s (%v) want %s", c.a, c.b, got, err, c.want)
		}
		back, err := Sub(got, MustFixed(c.b))
		if err != nil || back.String() != c.a {
			t.Errorf("%s − %s: got %s (%v) want %s", got, c.b, back, err, c.a)
		}
	}
}
