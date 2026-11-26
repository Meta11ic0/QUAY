// Package wire 收纳与行情来源无关的线上细节：一次尝试的证据记录、Retry-After 的解析、
// 退避与节流的等待、限长读取、HTTP 客户端的构造。各行情来源（okx、VoyageFeed）共用它，
// 自己只管分页游标、业务码与规范化规则。
package wire

import (
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"example.com/quay/internal/domain"
)

// RetryAfterKind 是 Retry-After 头的识别结果。
type RetryAfterKind int

const (
	// RetryAfterNone 是响应没有这个头。
	RetryAfterNone RetryAfterKind = iota
	// RetryAfterSeconds 是非负十进制整数秒。
	RetryAfterSeconds
	// RetryAfterDate 是 HTTP 日期，已按同一响应的 Date 头折算成秒。
	RetryAfterDate
	// RetryAfterDateNoHeader 是 HTTP 日期，但响应没有可比的 Date 头，按退避等待。
	RetryAfterDateNoHeader
	// RetryAfterUnrecognized 是其余形态，按退避等待。
	RetryAfterUnrecognized
	// RetryAfterTooLong 是要求的等待超过上限，不重试。
	RetryAfterTooLong
)

// RetryAfter 是一次识别的结果。Wait 是采用的等待时长，向上取整到秒；
// None、Unrecognized、DateNoHeader、TooLong 时为 0。Asked 是 TooLong 时上游要求的秒数，
// 数字溢出、无法表示时为 -1。Echo 是头值的净化回显，供消息使用。
type RetryAfter struct {
	Kind  RetryAfterKind
	Wait  time.Duration
	Asked time.Duration
	Echo  string
}

// ParseRetryAfter 解析 Retry-After。只看第一条头值（不按逗号切分，日期形态自带逗号），
// 先去掉首尾的空格与制表符再判。合法形态有两种：非负十进制整数秒（007 当 7 秒），
// 以及三种 HTTP 日期：RFC1123、RFC850 的时区记号必须是字面的 GMT 或 UTC，asctime 没有时区。
// 别的缩写不能要：RFC850 带别的缩写时，标准库按机器时区给出不同的偏移。日期相对同一响应的 Date 头折算，不涉及本机时钟；
// 过去的日期按 0。全是数字但溢出的值按超过上限处理。max 是采用的上限。
func ParseRetryAfter(values []string, date time.Time, hasDate bool, max time.Duration) RetryAfter {
	if len(values) == 0 {
		return RetryAfter{}
	}
	raw := trimSpaceTab(values[0])
	out := RetryAfter{Kind: RetryAfterUnrecognized, Echo: domain.CleanText(raw, domain.MaxRetryAfterEchoBytes)}
	if raw == "" {
		return out
	}
	if isDigits(raw) {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			out.Kind, out.Asked = RetryAfterTooLong, -1
			return out
		}
		return adoptSeconds(n, max, &out)
	}
	if !isHTTPDate(raw) {
		return out
	}
	t, err := http.ParseTime(raw)
	if _, off := t.Zone(); err != nil || off != 0 {
		return out
	}
	if !hasDate || date.IsZero() {
		out.Kind = RetryAfterDateNoHeader
		return out
	}
	d := t.Sub(date) // 相差太远时饱和成最大时长，仍大于任何上限
	if d <= 0 {
		out.Kind = RetryAfterDate
		return out
	}
	// 向上取整到秒。不用「先加一秒再减一纳秒」的写法：d 饱和时会加成负数。
	secs := uint64(d / time.Second)
	if d%time.Second != 0 {
		secs++
	}
	out.Kind = RetryAfterDate
	return adoptSeconds(secs, max, &out)
}

// isHTTPDate 判断文本是不是认得的 HTTP 日期形态：带时区的两种形态（RFC1123、RFC850）的时区记号
// 必须是字面的 GMT 或 UTC，或者是没有时区的 asctime。别的缩写不能要：RFC850 带别的缩写时，
// 标准库会按机器时区给出不同的偏移。
func isHTTPDate(raw string) bool {
	if i := strings.LastIndexByte(raw, ' '); i >= 0 {
		switch raw[i+1:] {
		case "GMT", "UTC":
			return true
		}
	}
	_, err := time.Parse(time.ANSIC, raw)
	return err == nil
}

func adoptSeconds(secs uint64, max time.Duration, out *RetryAfter) RetryAfter {
	if secs > uint64(math.MaxInt64/time.Second) {
		out.Kind, out.Asked = RetryAfterTooLong, -1
		return *out
	}
	asked := time.Duration(secs) * time.Second
	if asked > max {
		out.Kind, out.Asked = RetryAfterTooLong, asked
		return *out
	}
	if out.Kind == RetryAfterUnrecognized {
		out.Kind = RetryAfterSeconds
	}
	out.Wait = asked
	return *out
}

// trimSpaceTab 只去掉首尾的空格与制表符（HTTP/2 不替客户端修剪头值，HTTP/1.1 会）。
func trimSpaceTab(s string) string {
	return strings.Trim(s, " \t")
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// WaitForRetry 给出重试前的一次等待：退避、Retry-After 的秒数、剩余节流间隔三者的最大值，不为负。
// 没有要等的时候返回 0，调用方据此不调用 Sleep。
func WaitForRetry(backoff, retryAfter, throttleRemaining time.Duration) time.Duration {
	w := backoff
	if retryAfter > w {
		w = retryAfter
	}
	if throttleRemaining > w {
		w = throttleRemaining
	}
	if w < 0 {
		return 0
	}
	return w
}

// ReadBounded 读到 EOF，或读到第 limit+1 个字节为止。返回读到的字节与读的错误；
// 调用方按字节数大于 limit 判断超限。超限后调用方应关闭正文，不再读。
func ReadBounded(r io.Reader, limit int64) ([]byte, error) {
	if limit < 0 || limit == math.MaxInt64 {
		limit = math.MaxInt64 - 1
	}
	return io.ReadAll(io.LimitReader(r, limit+1))
}

// 证据里响应头的上限：条数、键长、值长。
const (
	MaxHeaders          = 64
	MaxHeaderNameBytes  = domain.MaxFragmentBytes
	MaxHeaderValueBytes = 512
)

// NormalizeHeaders 把响应头整理成证据里的样子：键小写并按字母排序，同名的各值保持接收顺序；
// 丢弃 set-cookie 与 set-cookie2；键与值都是外来文本，净化并截断；超过 MaxHeaders 条时只留前几条并标记。
func NormalizeHeaders(h http.Header) (pairs [][2]string, truncated bool) {
	type entry struct{ lower, key string }
	entries := make([]entry, 0, len(h))
	for key := range h {
		lower := strings.ToLower(key)
		if lower == "set-cookie" || lower == "set-cookie2" {
			continue
		}
		entries = append(entries, entry{lower: lower, key: key})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].lower < entries[j].lower })
	for _, e := range entries {
		for _, value := range h.Values(e.key) {
			if len(pairs) == MaxHeaders {
				return pairs, true
			}
			pairs = append(pairs, [2]string{
				domain.CleanText(e.lower, MaxHeaderNameBytes),
				domain.CleanText(value, MaxHeaderValueBytes),
			})
		}
	}
	return pairs, false
}
