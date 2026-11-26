package dataset

import (
	"fmt"
	"strconv"

	"example.com/quay/internal/domain"
)

// barsHeader 是 bars.csv 固定表头的 9 个字段名。
var barsHeader = []string{
	"open_time_ms", "close_time_ms", "available_at_ms", "received_at_ms",
	"open", "high", "low", "close", "volume",
}

// parseMS 解析严格十进制整数毫秒文本：拒空串、正负号、前导零与非数字。
// 单独的 "0" 合法（received_at_ms 的 "0" 视同未记录）。
func parseMS(field, s string) (int64, error) {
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

// parseBarsLines 解析 bars.csv 原始字节（不含指纹与元数据交叉核对）。
// 返回按行序的 K 线；行号从 1 计（表头为第 1 行）。
// 物理格式的严格检查由 strictLines 与 headerMismatch 承担，与信号文件共用。
func parseBarsLines(raw []byte) ([]domain.Candle, error) {
	lines, err := strictLines(raw)
	if err != nil {
		return nil, fmt.Errorf("bars.csv: %v", err)
	}
	if msg := headerMismatch(lines[0], barsHeader); msg != "" {
		return nil, fmt.Errorf("bars.csv:1: %s", msg)
	}
	if len(lines) == 1 {
		return nil, fmt.Errorf("bars.csv: 无数据行（至少一根）")
	}
	bars := make([]domain.Candle, 0, len(lines)-1)
	var prev domain.Candle
	for i, line := range lines[1:] {
		lineNo := i + 2
		fields := splitFields(line)
		if len(fields) != 9 {
			return nil, fmt.Errorf("bars.csv:%d: 须为 9 个字段，得到 %d", lineNo, len(fields))
		}
		c, err := parseCandleFields(fields)
		if err != nil {
			return nil, fmt.Errorf("bars.csv:%d: %w", lineNo, err)
		}
		if err := c.Validate(); err != nil {
			return nil, fmt.Errorf("bars.csv:%d: %w", lineNo, err)
		}
		if i > 0 {
			switch {
			case c.OpenTimeMS == prev.OpenTimeMS:
				if candleEqual(c, prev) {
					return nil, fmt.Errorf("bars.csv:%d: 同键同值重复行（open_time_ms=%d 与第 %d 行相同），数据集须每键恰一行",
						lineNo, c.OpenTimeMS, lineNo-1)
				}
				return nil, fmt.Errorf("bars.csv:%d: 相同键不同值（open_time_ms=%d 与第 %d 行冲突）", lineNo, c.OpenTimeMS, lineNo-1)
			case c.OpenTimeMS < prev.OpenTimeMS:
				return nil, fmt.Errorf("bars.csv:%d: open_time_ms %d 小于第 %d 行的 %d（须升序）",
					lineNo, c.OpenTimeMS, lineNo-1, prev.OpenTimeMS)
			}
		}
		bars = append(bars, c)
		prev = c
	}
	return bars, nil
}

// parseCandleFields 把 9 个 CSV 字段解析为 Candle（不含行级顺序检查）。
func parseCandleFields(f []string) (domain.Candle, error) {
	var c domain.Candle
	var err error
	if c.OpenTimeMS, err = parseMS("open_time_ms", f[0]); err != nil {
		return c, err
	}
	if c.CloseTimeMS, err = parseMS("close_time_ms", f[1]); err != nil {
		return c, err
	}
	if c.AvailableAtMS, err = parseMS("available_at_ms", f[2]); err != nil {
		return c, err
	}
	// received_at_ms 允许空串（历史与样本留空），"0" 视同未记录。
	if f[3] != "" {
		if c.ReceivedAtMS, err = parseMS("received_at_ms", f[3]); err != nil {
			return c, err
		}
	}
	parse := func(field, s string) (domain.Fixed, error) {
		v, e := domain.ParseFixed(s)
		if e != nil {
			return 0, fmt.Errorf("%s: %w", field, e)
		}
		return v, nil
	}
	if c.Open, err = parse("open", f[4]); err != nil {
		return c, err
	}
	if c.High, err = parse("high", f[5]); err != nil {
		return c, err
	}
	if c.Low, err = parse("low", f[6]); err != nil {
		return c, err
	}
	if c.Close, err = parse("close", f[7]); err != nil {
		return c, err
	}
	if c.Volume, err = parse("volume", f[8]); err != nil {
		return c, err
	}
	return c, nil
}

func candleEqual(a, b domain.Candle) bool {
	return a.OpenTimeMS == b.OpenTimeMS && a.CloseTimeMS == b.CloseTimeMS &&
		a.AvailableAtMS == b.AvailableAtMS && a.ReceivedAtMS == b.ReceivedAtMS &&
		a.Open == b.Open && a.High == b.High && a.Low == b.Low &&
		a.Close == b.Close && a.Volume == b.Volume
}

func splitLines(text string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(text); i++ {
		if i == len(text) || text[i] == '\n' {
			out = append(out, text[start:i])
			start = i + 1
		}
	}
	return out
}

func splitFields(line string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(line); i++ {
		if i == len(line) || line[i] == ',' {
			out = append(out, line[start:i])
			start = i + 1
		}
	}
	return out
}
