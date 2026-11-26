package domain

import (
	"fmt"
	"strconv"
)

// ParseMS 解析严格十进制整数毫秒文本：拒空串、正负号、前导零与非数字。
// 单独的 "0" 合法（received_at_ms 的 "0" 视同未记录）。
// 数据集 bars.csv 的时间列与上游的 ts 共用这一份实现，两处不各自解析。
func ParseMS(field, s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("%s 为空", field)
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("%s %q 含前导零", field, s)
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("%s %q 含非数字字符", field, s)
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q 溢出 int64", field, s)
	}
	return v, nil
}
