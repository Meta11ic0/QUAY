package domain

import (
	"strings"
	"testing"
)

// 严格十进制毫秒：与数据集的 bars.csv、上游的 ts 共用同一份实现。
func TestParseMS(t *testing.T) {
	ok := map[string]int64{"0": 0, "1735689600000": 1735689600000, "9223372036854775807": 9223372036854775807}
	for in, want := range ok {
		if v, err := ParseMS("ts", in); err != nil || v != want {
			t.Errorf("ParseMS(%q) = %d, %v；应为 %d", in, v, err, want)
		}
	}
	bad := []string{"", "007", "0123", "+123", "-0", "-1", "1e3", "1_000", " 123", "123 ", "12 3", "0x10",
		"１２３", "1,000", "9223372036854775808", strings.Repeat("9", 30)}
	for _, in := range bad {
		if _, err := ParseMS("ts", in); err == nil {
			t.Errorf("ParseMS(%q) 应报错", in)
		} else if !strings.HasPrefix(err.Error(), "ts ") {
			t.Errorf("ParseMS(%q) 的错误应带字段名: %v", in, err)
		}
	}
}
