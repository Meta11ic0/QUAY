package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 外来文本进入 message、location、stderr 与证据时的字节上限，都按解码后的字符串字节数计。
const (
	// MaxFragmentBytes 是一段外来文本（业务消息、头值、系统错误）的上限。
	MaxFragmentBytes = 256
	// MaxMessageBytes 是一条错误消息的整体上限。
	MaxMessageBytes = 1024
	// MaxShortEchoBytes 是键名、编码名这类短回显的上限。
	MaxShortEchoBytes = 32
	// MaxRetryAfterEchoBytes 是 Retry-After 头值在消息里回显的上限；完整值在证据里。
	MaxRetryAfterEchoBytes = 64
)

// ellipsis 是截断时加在末尾的省略号，计入上限。
const ellipsis = "…"

// CleanText 是片段级的净化，只用于外来文本：上游文本（业务消息、头名与头值、键名、编码名）
// 与系统错误文本。非法 UTF-8、控制字符（Unicode 类别 Cc）与格式字符（类别 Cf，含双向覆盖、零宽字符）
// 都替换成 U+FFFD——它们不可见，却能改变一段文字显示出来的样子；再按 rune 边界截到 max 字节。
// quay 自己的模板文字不能过这个函数：模板里有意的换行也会被替换掉。
func CleanText(s string, max int) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteRune(r)
		}
	}
	return clipRunes(b.String(), max)
}

// ClipText 是出口级的兜底（FailureJSON、stderr、证据写入处）：只保证合法 UTF-8 与总长不超过 max 字节，
// 不替换任何字符，因为消息里可能有 quay 自己的有意的换行。字符替换由片段级的 CleanText 守住。
func ClipText(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, string(utf8.RuneError))
	}
	return clipRunes(s, max)
}

// clipRunes 按 rune 边界把 s 截到不超过 max 字节；截断时末尾换成省略号，省略号计入上限。
func clipRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len(ellipsis)
	if cut < 0 {
		return ""
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}
