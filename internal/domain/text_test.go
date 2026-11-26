package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 片段级净化：只动外来文本里不该显示的字符与过长的部分。
func TestCleanText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"普通文本不动", "code=50011", MaxFragmentBytes, "code=50011"},
		{"终端控制序列被替换", "\x1b[2J", MaxFragmentBytes, "\uFFFD[2J"},
		{"换行与制表符被替换", "a\nb\tc", MaxFragmentBytes, "a\uFFFDb\uFFFDc"},
		{"回车被替换", "a\r\nb", MaxFragmentBytes, "a\uFFFD\uFFFDb"},
		{"非法 UTF-8 被替换", "a\xffb", MaxFragmentBytes, "a\uFFFDb"},
		{"被截断的多字节字符被替换", "中文\xff", MaxFragmentBytes, "中文\uFFFD"},
		{"双向覆盖被替换", "ab\u202Ecd", MaxFragmentBytes, "ab\uFFFDcd"},
		{"零宽字符与零宽空格被替换", "a\u200Bb\u200Dc", MaxFragmentBytes, "a\uFFFDb\uFFFDc"},
		{"行分隔符不属于 Cc 或 Cf，不替换", "a\u2028b\u2029c", MaxFragmentBytes, "a\u2028b\u2029c"},
		{"全角与组合字符不动", "１２３é", MaxFragmentBytes, "１２３é"},
		{"恰到上限不截断", "12345", 5, "12345"},
		{"多一字节就截断并加省略号", "123456", 5, "12…"},
		{"省略号计入上限", strings.Repeat("x", MaxFragmentBytes+1), MaxFragmentBytes, strings.Repeat("x", MaxFragmentBytes-3) + "…"},
		{"不切开多字节字符", "中文字符", 7, "中…"},
		{"空串", "", 4, ""},
		{"上限放不下省略号", "abcdef", 2, ""},
	}
	for _, c := range cases {
		if got := CleanText(c.in, c.max); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if !utf8.ValidString(CleanText(c.in, c.max)) {
			t.Errorf("%s: 结果不是合法 UTF-8", c.name)
		}
	}
}

// 出口级兜底：只截断与保证合法 UTF-8，不替换任何字符。
func TestClipText(t *testing.T) {
	if got := ClipText("第一行\n第二行\tx", 1024); got != "第一行\n第二行\tx" {
		t.Errorf("出口级不应替换换行与制表符: %q", got)
	}
	if got := ClipText("a\xffb\n\x1b", 1024); got != "a\uFFFDb\n\x1b" {
		t.Errorf("出口级只替换非法 UTF-8: %q", got)
	}
	long := strings.Repeat("字", 1000)
	got := ClipText(long, MaxMessageBytes)
	if len(got) > MaxMessageBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, ellipsis) {
		t.Errorf("出口级应按 rune 边界截到 %d 字节: %d 字节", MaxFragmentBytes, len(got))
	}
	if ClipText("短", 1024) != "短" {
		t.Errorf("短消息应原样")
	}
	// 一个 8 MiB 的外来字段：片段级净化后只剩上限之内。
	big := CleanText(strings.Repeat("x", 8<<20), MaxFragmentBytes)
	if len(big) != MaxFragmentBytes || !strings.HasSuffix(big, ellipsis) {
		t.Errorf("超长片段应截到 %d 字节，得到 %d", MaxFragmentBytes, len(big))
	}
}
