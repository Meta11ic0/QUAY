package okx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// faultDraft 是一次判定里「出了什么错」的部分：类别、原因码、位置与说明。
// 请求区间、重试说明与证据指向由下载循环在定案时补上。kind 的零值是 FaultUsage，上游与数据类都必须显式给出。
// fragment 是要回显的上游片段（原值、业务码、Location），定案时排在证据指向之后，截断也只截到它。
type faultDraft struct {
	kind     domain.FaultKind
	reason   string
	category string
	location string
	detail   string
	fragment string
	// omitNote 为真时定案不加重试说明（按次数触发的预算错误把说明并进了自己的文字）。
	omitNote bool
}

// attempt 是一次尝试留下的事实。判定只看它，不碰网络；client.go 负责把它填好。
type attempt struct {
	seq        int   // 尝试序号，也是证据序号
	page       int   // 页序号
	inPage     int   // 该页的尝试序号，从 1 起
	cursor     int64 // 这次请求的 after
	gotHeaders bool
	status     int
	header     http.Header
	body       []byte // 读到的正文，至多 limit+1 字节
	// limit 是这次读取用的上限：min(单响应上限, 累计剩余)。
	limit int64
	// transportErr 是没有拿到响应头时的错误。
	transportErr error
	// readErr 是拿到响应头之后读正文的错误（已排除超时）；readTimeout 表示读正文超时。
	readErr     error
	readTimeout bool
	// verified 表示这次尝试之前，本次运行里该主机已经成功完成过 TLS 握手。
	verified bool
}

// decision 是一次尝试的判定：接受、重试（带着要等多久），或失败。
type decision struct {
	accept     bool
	retry      bool
	page       *Page
	draft      *faultDraft
	retryAfter wire.RetryAfter
}

// judge 按冻结的顺序判定一次尝试（v4.2 第一节）：
//
//  1. 没有拿到响应头：超时是 upstream_timeout（重试）；其余是 upstream_network（重试）。
//     其中证书校验失败，在本次运行里该主机还没有成功握手过时不重试（多半是 --base-url 写错或系统根证书缺），
//     已经成功握手过之后按普通网络错误重试（多半是个别节点或证书轮换的瞬时问题）；耗尽仍是 upstream_network。
//  2. 累计上限被触及（读上限小于单响应上限，而读到了「上限加一字节」）：upstream_budget_exceeded，不看状态，不重试。
//  3. 读正文超时：状态是 200 或会被重试的状态（429、5xx）时是 upstream_timeout（重试）；其余状态仍按状态归类，不重试。
//  4. 状态不是 200：429 是 upstream_rate_limited，5xx 是 upstream_http，都重试且不看正文；其余按状态归 upstream_http，不重试。
//     Retry-After 超过上限时不重试。
//  5. 状态是 200：读正文出错是传输层截断，upstream_body_truncated（重试）；其后依次是 Content-Encoding
//     （任一编码不是 identity 是 upstream_bad_response）、单响应上限（upstream_body_too_large）、JSON、信封、行数、逐行校验。
func judge(a *attempt, lim Limits) decision {
	if !a.gotHeaders {
		if isTimeout(a.transportErr) {
			return retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,
				location: a.loc(), detail: "在 " + budgetText(lim.RequestTimeout) + "内未收到完整响应"}, wire.RetryAfter{})
		}
		if isCertError(a.transportErr) {
			d := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,
				location: a.loc(), detail: "的 TLS 证书校验失败", fragment: systemErrText(a.transportErr)}
			if a.verified {
				d.detail = "的 TLS 证书校验失败（本次运行里此前已成功握手过）"
				return retrying(d, wire.RetryAfter{})
			}
			return failing(d)
		}
		// 连不上代理时点名是代理：只写「连接被拒」分不清是代理环境变量、基址还是上游的问题。
		// 系统错误的原文是对手方控制的文本（证书、代理的理由行），过净化并排在证据指向之后，免得它挤掉重试说明与证据指向。
		where := "在拿到响应头之前失败"
		if wire.ViaProxy(a.transportErr) {
			where = "连接代理失败"
		}
		return retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,
			location: a.loc(), detail: where, fragment: systemErrText(a.transportErr)}, wire.RetryAfter{})
	}
	limitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) > a.limit
	if limitHit && a.limit < lim.MaxBodyBytes {
		return failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget,
			location: a.loc(), detail: "正文的累计字节数达到单次下载上限 " + limitText(lim.MaxTotalBytes)})
	}
	if a.readTimeout {
		if a.status == http.StatusOK || retryableStatus(a.status) {
			return retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,
				location: a.loc(), detail: "读正文时超出时间预算"}, wire.RetryAfter{})
		}
		return failing(statusDraft(a, lim))
	}
	if a.status != http.StatusOK {
		d := statusDraft(a, lim)
		// Retry-After 超过上限时不重试：看解析结果的类别，不看消息片段。
		if !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {
			return failing(d)
		}
		return retrying(d, a.retryAfter(lim))
	}
	if a.readErr != nil {
		return retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTruncated, category: catTruncated,
			location: a.loc(), detail: fmt.Sprintf("的正文传输中断，已收到 %d 字节", len(a.body))}, wire.RetryAfter{})
	}
	if ce := a.header.Values("Content-Encoding"); !allIdentity(ce) {
		return failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBadResponse, category: catBadResponse,
			location: a.loc(), detail: "的 Content-Encoding 不是 identity", fragment: "Content-Encoding: " + echoShort(strings.Join(ce, ", "))})
	}
	if limitHit {
		return failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTooLarge, category: catTooLarge,
			location: a.loc(), detail: "的正文超过单响应上限 " + limitText(lim.MaxBodyBytes)})
	}
	page, draft := parsePage(a.body, a.seq, lim.PageLimit)
	if draft == nil {
		return decision{accept: true, page: page}
	}
	if draft.location == "" {
		draft.location = a.loc()
	}
	if draft.kind == domain.FaultUsage {
		draft.kind = domain.FaultUpstream
	}
	if draft.reason == domain.ReasonUpstreamRateLimited {
		ra := a.retryAfter(lim)
		if ra.Kind == wire.RetryAfterTooLong {
			draft.detail += "，" + tooLongNote(ra, lim)
			draft.fragment = strings.Join(nonEmpty(draft.fragment, raEcho(ra)), "；")
			return failing(draft)
		}
		return retrying(draft, ra)
	}
	if draft.reason == domain.ReasonDataBadRow {
		draft.kind = domain.FaultInput
	}
	return failing(draft)
}

// statusDraft 是按状态归类的草稿：429 是限流，5xx 是上游 HTTP 错误，都会重试；
// 其余（3xx、其余 4xx、非 200 的 2xx）也是 upstream_http，不重试。非 200 不看正文，也就不看业务码。
// 说明里不带位置与「不重试」，这两样由下载循环在定案时补。
func statusDraft(a *attempt, lim Limits) *faultDraft {
	d := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamHTTP,
		category: fmt.Sprintf("上游返回 HTTP %d", a.status), location: a.loc()}
	switch {
	case a.status == http.StatusTooManyRequests:
		d.reason, d.category, d.detail = domain.ReasonUpstreamRateLimited, catRateLimited, "收到 HTTP 429"
	case a.status >= 300 && a.status <= 399:
		d.category, d.detail = fmt.Sprintf("上游返回重定向 HTTP %d", a.status), "返回重定向，quay 不跟随重定向"
		if loc := a.header.Get("Location"); loc != "" {
			d.fragment = "Location: " + domain.CleanText(stripUserinfo(loc), domain.MaxFragmentBytes)
		}
	default:
		d.detail = fmt.Sprintf("返回 HTTP %d", a.status)
	}
	if ra := a.retryAfter(lim); ra.Kind == wire.RetryAfterTooLong {
		d.detail += "，" + tooLongNote(ra, lim)
		if e := raEcho(ra); e != "" {
			d.fragment = strings.Join(nonEmpty(d.fragment, e), "；")
		}
	}
	return d
}

// retryAfter 解析这次响应的 Retry-After：日期相对同一响应的 Date 头折算。
func (a *attempt) retryAfter(lim Limits) wire.RetryAfter {
	date, err := http.ParseTime(a.header.Get("Date"))
	if err != nil {
		date = time.Time{}
	}
	return wire.ParseRetryAfter(a.header.Values("Retry-After"), date, err == nil, lim.MaxRetryAfter)
}

// loc 是这次尝试的位置，如 request 6。
func (a *attempt) loc() string { return fmt.Sprintf("request %d", a.seq) }

// retryableStatus 报告这个状态是否会被重试：429 与 5xx。
func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

// allIdentity 报告 Content-Encoding 的全部编码是不是都是 identity（逐行、按逗号拆开、去空白、不分大小写）；没有这个头也算。
func allIdentity(values []string) bool {
	for _, line := range values {
		for _, coding := range strings.Split(line, ",") {
			if !strings.EqualFold(strings.TrimSpace(coding), "identity") {
				return false
			}
		}
	}
	return true
}

// isTimeout 报告错误是不是超时：http.Client.Timeout 与上下文的截止时间都算。
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// isCertError 报告错误是不是 TLS 证书校验失败（未知签发机构、过期、尚未生效、域名不符）。
// 必须用指针类型：Go 1.25 里这个类型的 Error 方法是指针接收者。
func isCertError(err error) bool {
	var cve *tls.CertificateVerificationError
	return errors.As(err, &cve)
}

// fault 把草稿变成结构化错误。这里只有类别、原因码、位置与「出了什么错」；
// 请求区间、重试说明与证据指向由下载循环在定案时补上。
func (d *faultDraft) fault() *domain.Fault {
	kind := d.kind
	if kind == domain.FaultUsage {
		kind = domain.FaultInternal
	}
	return domain.NewFault(kind, d.reason, d.location, "%s", d.detail)
}

// tooLongNote 是 Retry-After 超过上限时的说明：写出要求的秒数与上限。
func tooLongNote(ra wire.RetryAfter, lim Limits) string {
	if ra.Asked < 0 {
		return fmt.Sprintf("Retry-After 的值过大，quay 无法表示，也超过 %d 秒上限", int(lim.MaxRetryAfter/time.Second))
	}
	return fmt.Sprintf("Retry-After 要求等待 %d 秒，超过 %d 秒上限", int(ra.Asked/time.Second), int(lim.MaxRetryAfter/time.Second))
}

// budgetText 是每次尝试的时间预算；整秒写秒，否则写毫秒。
func budgetText(d time.Duration) string {
	if sec := d / time.Second; sec > 0 && sec*time.Second == d {
		return fmt.Sprintf("%d 秒", sec)
	}
	return fmt.Sprintf("%d 毫秒", d.Milliseconds())
}

// limitText 是字节上限的写法：恰为整 MiB 写 MiB，否则写字节。
func limitText(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d 字节", n)
}

func nonEmpty(parts ...string) []string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func retrying(d *faultDraft, ra wire.RetryAfter) decision {
	return decision{retry: true, draft: d, retryAfter: ra}
}
func failing(d *faultDraft) decision { return decision{draft: d} }

// isDigits 报告文本是否全是十进制数字（且非空）。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// systemErrText 是进入消息的系统错误原文：取最内层的说明，净化并截到 256 字节。
func systemErrText(err error) string {
	return domain.CleanText(wire.ErrText(err), domain.MaxFragmentBytes)
}

// raEcho 是消息末尾回显的 Retry-After 原值：整数秒的值前文已经写了秒数，不再重复；日期形态与无法表示的值才附上。
func raEcho(ra wire.RetryAfter) string {
	if ra.Echo == "" || (isDigits(ra.Echo) && ra.Asked >= 0) {
		return ""
	}
	return "Retry-After: " + strconv.Quote(ra.Echo)
}

// stripUserinfo 去掉地址里协议与主机之间的用户信息（第一个 @ 之前的部分）；@ 出现在路径、查询、片段里时不动。
func stripUserinfo(loc string) string {
	i := strings.Index(loc, "://")
	if i < 0 {
		return loc
	}
	rest := loc[i+3:]
	j := strings.IndexAny(rest, "/?#")
	if j < 0 {
		j = len(rest)
	}
	if k := strings.IndexByte(rest[:j], '@'); k >= 0 {
		return loc[:i+3] + rest[k+1:]
	}
	return loc
}
