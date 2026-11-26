package domain

import (
	"fmt"
	"strings"
)

// Fixed 是 8 位小数定点金额，底层 int64，1 单位 = 1e-8。
// 仅提供解析、格式化与比较；算术禁止对底层 int64 直接相乘
// （price×qty 的中间值必然溢出 int64），S2 的成交计算须用 big.Int。
type Fixed int64

// scale 是小数位数；8 位小数下 int64 可表达约 ±922 亿。
const fixedScale = 8

// fixedPow10 为 10 的 fixedScale 次幂。
const fixedPow10 = 100_000_000

// ParseFixed 解析 8 位小数以内的十进制文本。
// 文法为 -?[0-9]+(\.[0-9]{1,8})?：拒收 .5、5.、+5、00.5 等前导零、
// 空串、科学计数法、前后空白与超过 8 位的小数；负号在类型层面允许，
// 价格非负等域约束由 Candle.Validate 承担。
func ParseFixed(s string) (Fixed, error) {
	body := s
	neg := false
	if body != "" && body[0] == '-' {
		neg = true
		body = body[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(body, ".")
	if intPart == "" {
		return 0, fmt.Errorf("金额 %q 缺少整数部分", s)
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return 0, fmt.Errorf("金额 %q 含前导零", s)
	}
	if hasDot {
		if fracPart == "" {
			return 0, fmt.Errorf("金额 %q 小数点后无数字", s)
		}
		if len(fracPart) > fixedScale {
			return 0, fmt.Errorf("金额 %q 小数超过 %d 位", s, fixedScale)
		}
	}
	var v int64
	for _, c := range []byte(intPart) {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("金额 %q 含非数字字符", s)
		}
		n := v*10 + int64(c-'0')
		if n/10 != v {
			return 0, fmt.Errorf("金额 %q 超出 8 位定点范围（约 922 亿）", s)
		}
		v = n
	}
	for i := 0; i < len(fracPart); i++ {
		c := fracPart[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("金额 %q 含非数字字符", s)
		}
		n := v*10 + int64(c-'0')
		if n/10 != v {
			return 0, fmt.Errorf("金额 %q 超出 8 位定点范围（约 922 亿）", s)
		}
		v = n
	}
	// 小数位补齐到 8 位，同样受溢出约束。
	for i := len(fracPart); i < fixedScale && hasDot; i++ {
		n := v * 10
		if n/10 != v {
			return 0, fmt.Errorf("金额 %q 超出 8 位定点范围（约 922 亿）", s)
		}
		v = n
	}
	if !hasDot {
		n := v * fixedPow10
		if n/fixedPow10 != v {
			return 0, fmt.Errorf("金额 %q 超出 8 位定点范围（约 922 亿）", s)
		}
		v = n
	}
	if neg {
		v = -v
	}
	return Fixed(v), nil
}

// String 按统一 8 位小数格式输出。
func (f Fixed) String() string {
	v := int64(f)
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	return fmt.Sprintf("%s%d.%08d", sign, v/fixedPow10, v%fixedPow10)
}
