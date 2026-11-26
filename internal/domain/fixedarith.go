package domain

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// 定点算术错误。溢出与越出非负域都不得静默回绕。
var (
	ErrOverflow = errors.New("定点数溢出 int64")
	ErrDomain   = errors.New("算术入参越出允许范围")
)

var bigScale = big.NewInt(fixedPow10)

// ToBig 返回以 1e-8 为单位的整数表示。
func (f Fixed) ToBig() *big.Int { return big.NewInt(int64(f)) }

// FromBig 把以 1e-8 为单位的整数转回 Fixed，越界返回 *OverflowError 而不回绕。
func FromBig(b *big.Int) (Fixed, error) {
	if b.IsInt64() {
		return Fixed(b.Int64()), nil
	}
	return 0, &OverflowError{Value: new(big.Int).Set(b)}
}

// OverflowError 报告一个超出 8 位定点范围的中间值，可用 errors.Is(err, ErrOverflow) 识别。
// Value 是以 1e-8 为单位的精确值：报错时按 8 位小数格式化，不从错误文本反解。
type OverflowError struct{ Value *big.Int }

func (e *OverflowError) Error() string { return ErrOverflow.Error() + ": " + e.Value.String() }

func (e *OverflowError) Unwrap() error { return ErrOverflow }

// FixedRangeLimit 是 8 位定点能表示的最大金额，用于报错文案。
const FixedRangeLimit = "92233720368.54775807"

// DecimalText 把以 1e-8 为单位的任意整数写成带符号的 8 位小数文本。
func DecimalText(v *big.Int) string {
	q, r := new(big.Int).QuoRem(new(big.Int).Abs(v), big.NewInt(fixedPow10), new(big.Int))
	rs := r.String()
	sign := ""
	if v.Sign() < 0 {
		sign = "-"
	}
	return sign + q.String() + "." + strings.Repeat("0", fixedScale-len(rs)) + rs
}

// checkNonNeg 拒绝乘法与取整类函数的负数入参。
func checkNonNeg(name string, vals ...Fixed) error {
	for _, v := range vals {
		if v < 0 {
			return fmt.Errorf("%w: %s 的入参 %s 为负", ErrDomain, name, v)
		}
	}
	return nil
}

func checkRatio(name string, a Fixed, num, den int64) error {
	if err := checkNonNeg(name, a); err != nil {
		return err
	}
	if num < 0 || den <= 0 {
		return fmt.Errorf("%w: %s 须满足 num>=0 且 den>0，得到 %d/%d", ErrDomain, name, num, den)
	}
	return nil
}

// MulFloor 返回 a×b，向下取 8 位小数。
func MulFloor(a, b Fixed) (Fixed, error) { return mulRounded(a, b, false) }

// MulCeil 返回 a×b，向上取 8 位小数。
func MulCeil(a, b Fixed) (Fixed, error) { return mulRounded(a, b, true) }

func mulRounded(a, b Fixed, up bool) (Fixed, error) {
	if err := checkNonNeg("Mul", a, b); err != nil {
		return 0, err
	}
	p := new(big.Int).Mul(a.ToBig(), b.ToBig())
	q, m := new(big.Int).QuoRem(p, bigScale, new(big.Int))
	if up && m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return FromBig(q)
}

// MulRatioFloor 返回 a×num/den，向下取 8 位小数。
func MulRatioFloor(a Fixed, num, den int64) (Fixed, error) { return mulRatio(a, num, den, false) }

// MulRatioCeil 返回 a×num/den，向上取 8 位小数。
func MulRatioCeil(a Fixed, num, den int64) (Fixed, error) { return mulRatio(a, num, den, true) }

func mulRatio(a Fixed, num, den int64, up bool) (Fixed, error) {
	if err := checkRatio("MulRatio", a, num, den); err != nil {
		return 0, err
	}
	p := new(big.Int).Mul(a.ToBig(), big.NewInt(num))
	q, m := new(big.Int).QuoRem(p, big.NewInt(den), new(big.Int))
	if up && m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return FromBig(q)
}

// RatioStepCeil 返回 a×num/den 向上取到 step 整数倍的值，取整与步进在单次除法内完成。
func RatioStepCeil(a Fixed, num, den int64, step Fixed) (Fixed, error) {
	return ratioStep(a, num, den, step, true)
}

// RatioStepFloor 返回 a×num/den 向下取到 step 整数倍的值，取整与步进在单次除法内完成。
func RatioStepFloor(a Fixed, num, den int64, step Fixed) (Fixed, error) {
	return ratioStep(a, num, den, step, false)
}

func ratioStep(a Fixed, num, den int64, step Fixed, up bool) (Fixed, error) {
	if err := checkRatio("RatioStep", a, num, den); err != nil {
		return 0, err
	}
	if step <= 0 {
		return 0, fmt.Errorf("%w: RatioStep 的步进须为正，得到 %s", ErrDomain, step)
	}
	p := new(big.Int).Mul(a.ToBig(), big.NewInt(num))
	d := new(big.Int).Mul(big.NewInt(den), step.ToBig())
	q, m := new(big.Int).QuoRem(p, d, new(big.Int))
	if up && m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	q.Mul(q, step.ToBig())
	return FromBig(q)
}

// RoundStepDown 返回不大于 a 的 step 整数倍中最大的一个。
func RoundStepDown(a, step Fixed) (Fixed, error) { return roundStep(a, step, false) }

// RoundStepUp 返回不小于 a 的 step 整数倍中最小的一个。
func RoundStepUp(a, step Fixed) (Fixed, error) { return roundStep(a, step, true) }

func roundStep(a, step Fixed, up bool) (Fixed, error) {
	if err := checkNonNeg("RoundStep", a); err != nil {
		return 0, err
	}
	if step <= 0 {
		return 0, fmt.Errorf("%w: RoundStep 的步进须为正，得到 %s", ErrDomain, step)
	}
	q, m := new(big.Int).QuoRem(a.ToBig(), step.ToBig(), new(big.Int))
	if up && m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	q.Mul(q, step.ToBig())
	return FromBig(q)
}

// Add 返回 a+b，越界报错而不回绕。
func Add(a, b Fixed) (Fixed, error) {
	return FromBig(new(big.Int).Add(a.ToBig(), b.ToBig()))
}

// Sub 返回 a−b，越界报错而不回绕。
func Sub(a, b Fixed) (Fixed, error) {
	return FromBig(new(big.Int).Sub(a.ToBig(), b.ToBig()))
}

// RatioRound 返回 num/den 四舍五入到 8 位小数的定点值，半数按绝对值进位，
// 结果为 0 时输出 0.00000000 而非负零。
func RatioRound(num, den Fixed) (Fixed, error) {
	if den <= 0 {
		return 0, fmt.Errorf("%w: RatioRound 的分母须为正，得到 %s", ErrDomain, den)
	}
	n := num.ToBig()
	neg := n.Sign() < 0
	n.Abs(n).Mul(n, bigScale)
	q, r := new(big.Int).QuoRem(n, den.ToBig(), new(big.Int))
	if new(big.Int).Lsh(r, 1).Cmp(den.ToBig()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return FromBig(q)
}

// MustFixed 仅供测试与嵌入样本构造使用；实现代码必须显式处理解析错误。
func MustFixed(s string) Fixed {
	v, err := ParseFixed(s)
	if err != nil {
		panic(err)
	}
	return v
}
