package dataset

import (
	"errors"
	"strings"
	"testing"
)

// mutateLines 对嵌入样本的行序列做变换，返回新原始字节。
func mutateLines(t *testing.T, f func(lines []string) []string) []byte {
	t.Helper()
	text := strings.TrimSuffix(string(embeddedSample), "\n")
	out := f(strings.Split(text, "\n"))
	return []byte(strings.Join(out, "\n") + "\n")
}

func TestParseBarsLineLevel(t *testing.T) {
	cases := []struct {
		desc   string
		mutate func(lines []string) []string
		want   string // 错误信息须包含的子串
	}{
		{"时间反向（交换两行）", func(l []string) []string {
			l[2], l[3] = l[3], l[2]
			return l
		}, "升序"},
		{"同键异值（重复末行改成交量）", func(l []string) []string {
			dup := strings.Replace(l[5], ",10.00000000", ",11.00000000", 1)
			return append(l, dup)
		}, "相同键不同值"},
		{"同键同值（原样重复末行）", func(l []string) []string {
			return append(l, l[5])
		}, "同键同值"},
		{"高低价不合法（high 低于 close）", func(l []string) []string {
			l[3] = strings.Replace(l[3], ",110.00000000,110.00000000,", ",110.00000000,109.00000000,", 1)
			return l
		}, "high"},
		{"周期 59999（close_time 字段）", func(l []string) []string {
			l[1] = strings.Replace(l[1], "1735689600000,1735689660000", "1735689600000,1735689659999", 1)
			return l
		}, "close_time_ms"},
		{"available 早于 close（未来函数）", func(l []string) []string {
			l[2] = strings.Replace(l[2], "1735689720000,1735689720000,", "1735689720000,1735689719999,", 1)
			return l
		}, "available_at_ms"},
		{"仅表头零行", func(l []string) []string { return l[:1] }, "至少一根"},
		{"中间空行", func(l []string) []string {
			return append(l[:3], append([]string{""}, l[3:]...)...)
		}, "9 个字段"},
		{"字段数不足", func(l []string) []string {
			l[1] = strings.TrimSuffix(l[1], ",10.00000000")
			return l
		}, "9 个字段"},
		{"表头字段名错", func(l []string) []string {
			l[0] = strings.Replace(l[0], "volume", "vol", 1)
			return l
		}, "表头"},
		{"前导零时刻", func(l []string) []string {
			l[1] = strings.Replace(l[1], "1735689660000", "01735689660000", 1)
			return l
		}, "前导零"},
		{"正号金额", func(l []string) []string {
			l[1] = strings.Replace(l[1], ",100.00000000,100.00000000,100.00000000,100.00000000,", ",+100.00000000,100.00000000,100.00000000,100.00000000,", 1)
			return l
		}, "非数字"},
		{"9 位小数", func(l []string) []string {
			l[1] = strings.Replace(l[1], ",10.00000000", ",10.000000001", 1)
			return l
		}, "小数超过"},
		{"科学计数法", func(l []string) []string {
			l[1] = strings.Replace(l[1], ",10.00000000", ",1e1", 1)
			return l
		}, "非数字"},
		{"负 volume", func(l []string) []string {
			l[1] = strings.Replace(l[1], ",10.00000000", ",-10.00000000", 1)
			return l
		}, "为负"},
		{"零价格", func(l []string) []string {
			l[1] = strings.Replace(l[1], ",,100.00000000,", ",,0.00000000,", 1)
			return l
		}, "正数"},
	}
	for _, c := range cases {
		raw := mutateLines(t, c.mutate)
		_, err := parseBarsLines(raw)
		if err == nil {
			t.Errorf("%s: 意外通过", c.desc)
			continue
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 错误 %q 不含 %q", c.desc, err.Error(), c.want)
		}
	}
}

// 零成交量的行合法：S2 的零量开盘语义依赖这一点。
func TestZeroVolumeRowAccepted(t *testing.T) {
	raw := mutateLines(t, func(l []string) []string {
		l[1] = strings.Replace(l[1], ",10.00000000", ",0.00000000", 1)
		return l
	})
	bars, err := parseBarsLines(raw)
	if err != nil {
		t.Fatalf("零成交量行应合法: %v", err)
	}
	if bars[0].Volume != 0 {
		t.Fatalf("首根成交量应为 0: %s", bars[0].Volume)
	}
}

func TestParseBarsByteLevel(t *testing.T) {
	if _, err := parseBarsLines([]byte("\xef\xbb\xbf" + string(embeddedSample))); err == nil || !strings.Contains(err.Error(), "BOM") {
		t.Errorf("BOM 应被拒: %v", err)
	}
	crlf := []byte(strings.ReplaceAll(string(embeddedSample), "\n", "\r\n"))
	if _, err := parseBarsLines(crlf); err == nil || !strings.Contains(err.Error(), "CR") {
		t.Errorf("CRLF 应被拒: %v", err)
	}
	if _, err := parseBarsLines(nil); err == nil {
		t.Error("空文件应被拒")
	}
}

func TestParseMSErrors(t *testing.T) {
	for _, s := range []string{"", "+5", "-5", "0x10", " 5", "007", "abc", "99999999999999999999"} {
		if _, err := parseMS("open_time_ms", s); err == nil {
			t.Errorf("parseMS(%q) 应报错", s)
		}
	}
	if v, err := parseMS("received_at_ms", "0"); err != nil || v != 0 {
		t.Errorf("received_at_ms 的 \"0\" 应合法且为 0: %v", err)
	}
}

func TestErrorTypes(t *testing.T) {
	var ie *InputError
	var oe *IOError
	if !errors.As(inputErrorf("x"), &ie) {
		t.Fatal("inputErrorf 应产生 *InputError")
	}
	if !errors.As(ioErrorf("x"), &oe) {
		t.Fatal("ioErrorf 应产生 *IOError")
	}
}
