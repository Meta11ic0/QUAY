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
//  1. 没有拿到响应头：超时是 upstream_timeout（重试）；证书校验失败是 upstream_network（不重试）；其余是 upstream_network（重试）。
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
				location: a.loc(), detail: fmt.Sprintf(" %d 秒内未收到完整响应", int(lim.RequestTimeout/time.Second))}, wire.RetryAfter{})
		}
		detail := "在拿到响应头之前失败: " + wire.ErrText(a.transportErr)
		if isCertError(a.transportErr) {
			return failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,
				location: a.loc(), detail: "的 TLS 证书校验失败", fragment: wire.ErrText(a.transportErr)})
		}
		return retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,
			location: a.loc(), detail: detail}, wire.RetryAfter{})
	}
	limitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) > a.limit
	if limitHit && a.limit < lim.MaxBodyBytes {
		return failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget,
			location: a.loc(), detail: "正文的累计字节数达到单次下载上限"})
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
		if !retryableStatus(a.status) || d.fragment != "" && strings.HasPrefix(d.fragment, "Retry-After: ") {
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
			location: a.loc(), detail: fmt.Sprintf("的正文超过单响应上限 %d MiB", lim.MaxBodyBytes>>20)})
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
			draft.fragment = strings.Join(nonEmpty(draft.fragment, "Retry-After: "+strconv.Quote(ra.Echo)), "；")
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
			d.fragment = "Location: " + domain.CleanText(loc, domain.MaxFragmentBytes)
		}
	default:
		d.detail = fmt.Sprintf("返回 HTTP %d", a.status)
	}
	if ra := a.retryAfter(lim); ra.Kind == wire.RetryAfterTooLong {
		d.detail += "，" + tooLongNote(ra, lim)
		if ra.Echo != "" {
			d.fragment = strings.Join(nonEmpty(d.fragment, "Retry-After: "+strconv.Quote(ra.Echo)), "；")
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
		return fmt.Sprintf("Retry-After 要求的等待超出可表示的范围，超过 %d 秒上限，不重试", int(lim.MaxRetryAfter/time.Second))
	}
	return fmt.Sprintf("Retry-After 要求等待 %d 秒，超过 %d 秒上限，不重试", int(ra.Asked/time.Second), int(lim.MaxRetryAfter/time.Second))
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
