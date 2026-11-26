package okx

import (
	"fmt"
	"strings"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// retryTrail 是一页之内的重试经过，定案时写进消息。
type retryTrail struct {
	retries int
	// waits 是每次重试前实际 Sleep 的时长，记录的就是那一次 Sleep。
	waits []time.Duration
	// extended 说明各次等待里哪些被 Retry-After 延长；notes 是「无法识别」「缺少 Date 头」这类备注。
	extended []bool
	notes    []string
}

// record 记下一次重试：实际等待的时长，以及它是不是被 Retry-After 延长（相对退避而言）。
func (t *retryTrail) record(ra wire.RetryAfter, backoff, waited time.Duration) {
	t.retries++
	t.waits = append(t.waits, waited)
	switch ra.Kind {
	case wire.RetryAfterSeconds, wire.RetryAfterDate:
		t.extended = append(t.extended, ra.Wait > backoff)
	case wire.RetryAfterUnrecognized:
		t.notes = append(t.notes, "Retry-After 无法识别，已按退避等待")
	case wire.RetryAfterDateNoHeader:
		t.notes = append(t.notes, "Retry-After 的日期缺少可比的 Date 头，已按退避等待")
	default:
		t.extended = append(t.extended, false)
	}
}

// note 是消息里的重试说明：没有重试过写「不重试」；否则写重试了几次、各等了多久，哪几次是被 Retry-After 延长的。
func (t retryTrail) note() string {
	if t.retries == 0 {
		return "不重试"
	}
	waits := make([]string, len(t.waits))
	for i, w := range t.waits {
		waits[i] = formatWait(w)
	}
	s := fmt.Sprintf("已重试 %d 次（等待 %s）", t.retries, strings.Join(waits, "、"))
	for i, ext := range t.extended {
		if ext {
			s += fmt.Sprintf("，其中第 %d 次按 Retry-After 延长", i+1)
		}
	}
	for _, n := range t.notes {
		s += "，" + n
	}
	return s
}

// formatWait 写等待时长：整秒写「N 秒」，否则写「N 毫秒」。
func formatWait(d time.Duration) string {
	if sec := d / time.Second; sec > 0 && sec*time.Second == d {
		return fmt.Sprintf("%d 秒", sec)
	}
	return fmt.Sprintf("%d 毫秒", d.Milliseconds())
}

// finalize 把草稿补成完整的结构化错误。消息的次序固定：类别与请求区间、位置与出了什么错、重试说明、证据指向，
// 最后才是上游片段。兜底截断只截尾部，所以前面的内容不会被吃掉。
func (d *download) finalize(dr *faultDraft, trail retryTrail) *domain.Fault {
	parts := []string{d.describe(dr), trail.note(), d.evidencePointer(dr)}
	if dr.fragment != "" {
		parts = append(parts, dr.fragment)
	}
	kind := dr.kind
	if kind == domain.FaultUsage {
		kind = domain.FaultInternal
	}
	location := dr.location
	if location == "" && d.last != nil {
		location = d.last.loc()
	}
	return domain.NewFault(kind, dr.reason, location, "%s", strings.Join(parts, "；"))
}

// describe 写消息的第一段：类别、请求区间、位置与出了什么错。
func (d *download) describe(dr *faultDraft) string {
	head := dr.category + "（区间 " + utcSecond(d.in.FromMS) + " 至 " + utcSecond(d.in.ToMS) + "）: "
	// 尝试次数的上限是在发请求之前触发的，没有对应的那一次请求。
	if dr.reason == domain.ReasonUpstreamBudgetExceeded && d.last != nil && d.last.seq != d.attempts {
		return head + dr.detail
	}
	if dr.reason == domain.ReasonUpstreamBudgetExceeded && strings.HasPrefix(dr.detail, "已发出") {
		return head + dr.detail
	}
	where := fmt.Sprintf("第 %d 次请求", d.last.seq)
	var paren []string
	if d.last.inPage > 1 {
		paren = append(paren, fmt.Sprintf("第 %d 页的第 %d 次尝试", d.last.page, d.last.inPage))
	}
	// 空页与停滞要看得出请求用的是哪个游标。
	if dr.reason == domain.ReasonUpstreamEmptyPage || dr.reason == domain.ReasonUpstreamPageStalled {
		paren = append(paren, fmt.Sprintf("after=%d", d.last.cursor))
	}
	if len(paren) > 0 {
		where += "（" + strings.Join(paren, "，") + "）"
	}
	if dr.reason == domain.ReasonDataBadRow {
		return head + where + "的" + dr.detail
	}
	return head + where + dr.detail
}

// evidencePointer 点名证据文件，按实际写出的文件说：正文完整写「原文见」，不完整写「已收到的部分见」，
// 没有正文写「记录见 meta」。尝试次数的上限不是某一次请求造成的，指向整个 raw/ 目录。
func (d *download) evidencePointer(dr *faultDraft) string {
	dir := d.in.OutDir + "/raw/"
	if dr.reason == domain.ReasonUpstreamBudgetExceeded && strings.HasPrefix(dr.detail, "已发出") {
		return "全部响应见 " + dir
	}
	a := d.last
	if a == nil || !a.gotHeaders || len(a.body) == 0 {
		return "记录见 " + dir + wire.MetaName(a.seq)
	}
	if a.readErr == nil && !a.readTimeout && int64(len(a.body)) <= a.limit {
		return "原文见 " + dir + wire.BodyName(a.seq)
	}
	return "已收到的部分见 " + dir + wire.BodyName(a.seq)
}
