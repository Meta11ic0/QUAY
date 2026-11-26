package okx

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// Input 是一次下载的全部注入。Base 须经过 ParseBaseURL，Client 须由 wire.NewClient 构造。
type Input struct {
	Base   *url.URL
	FromMS int64
	ToMS   int64
	Limits Limits
	Client *http.Client
	Clock  clock.Clock
	// Evidence 把每次尝试的证据写到 OutDir 的 raw/ 下。
	Evidence *wire.Recorder
	// OutDir 是输出目录，只用于在消息里指明证据文件的位置。
	OutDir string
}

// Result 是一次成功下载的产出与统计。
type Result struct {
	// Bars 是 Merge 的结果：升序、每键一行、三列时间已生成。
	Bars  []domain.Candle
	Stats dataset.MergeStats
	// Pages 是翻过的页数；Attempts 是发出的尝试次数，等于证据 meta 的份数；Retries 是 Attempts 减 Pages。
	Pages, Attempts, Retries int
	// BodyBytes 是读到的正文累计字节数，含被重试的尝试。
	BodyBytes int64
	// MinOpenMS 是已取得的最早一根的开盘时刻；一根都没有时为 0。
	MinOpenMS int64
}

// download 是一次下载进行中的状态。
type download struct {
	in        Input
	pages     int       // 当前页序号，从 1 起
	attempts  int       // 已发出的尝试次数
	total     int64     // 读到的正文累计字节数
	lastStart time.Time // 上一次尝试的开始时刻；还没有发过请求时是零值
	minOpenMS int64     // 已取得的最早一根的开盘时刻；0 表示还没有
	last      *attempt  // 最近一次尝试
}

// Download 下载 [FromMS, ToMS) 的已确认 1m K 线：对每页全部行取最小开盘时刻，不超过 FromMS 即停，其后不发请求。
// 每页由 getPage 负责节流、发请求、限长读、存证、判定与重试；页与数据的问题在这里判（空页、游标停滞、同键冲突）。
// 成功时返回合并后的 K 线与统计。每个失败出口都返回 *domain.Fault：上游类、数据类，或存证失败的本地类。
func Download(in Input) (*Result, *domain.Fault) {
	if in.Base == nil || in.Client == nil || in.Clock == nil || in.Evidence == nil {
		return nil, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "下载的注入不完整")
	}
	d := &download{in: in, pages: 1}
	var rows []dataset.Row
	cursor := in.ToMS
	for {
		page, trail, fault := d.getPage(cursor)
		if fault != nil {
			return nil, fault
		}
		if len(page.Rows) == 0 {
			// 空页只能是响应层的异常：按终止规则，「已覆盖 FromMS 之后的空页」不可达。
			draft := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamEmptyPage, category: catEmptyPage,
				detail: "返回 0 条"}
			if d.minOpenMS == 0 {
				draft.detail += "，区间内没有取到任何 K 线"
			} else {
				draft.detail += fmt.Sprintf("，未能到达 --from %s；已取得的最早一根开盘于 %s，还差 %d 分钟",
					utcSecond(in.FromMS), utcSecond(d.minOpenMS), (d.minOpenMS-in.FromMS)/domain.BarMs)
			}
			return nil, d.finalize(draft, trail)
		}
		rows = append(rows, page.Rows...)
		d.pages++
		if d.minOpenMS == 0 || page.MinTS < d.minOpenMS {
			d.minOpenMS = page.MinTS
		}
		if page.MinTS <= in.FromMS {
			break
		}
		if page.MinTS >= cursor {
			return nil, d.finalize(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamPageStalled, category: catStalled,
				detail: fmt.Sprintf("返回的最早一根开盘于 %s，不早于游标，无法继续翻页", utcSecond(page.MinTS))}, trail)
		}
		cursor = page.MinTS
	}
	bars, stats, conflict := dataset.Merge(rows, in.FromMS, in.ToMS)
	res := &Result{Bars: bars, Stats: stats, Pages: d.pages - 1, Attempts: d.attempts, BodyBytes: d.total, MinOpenMS: d.minOpenMS}
	res.Retries = d.attempts - res.Pages
	if conflict != nil {
		return res, d.conflictFault(conflict)
	}
	return res, nil
}

// getPage 取到一页通过判定的响应，或以失败告终。每次尝试之前先判尝试次数的上限（重试也计入，不发第 MaxAttempts+1 次）；
// 相邻两次尝试的开始时刻至少相隔 MinInterval；重试前的等待是退避、Retry-After 秒数、剩余节流间隔三者的最大值，一次 Sleep。
// 重试耗尽时取最后一次尝试的类别与位置。返回的 trail 是这一页的重试经过，定案时写进消息。
func (d *download) getPage(cursor int64) (page *Page, trail retryTrail, fault *domain.Fault) {
	trail = retryTrail{}
	for n := 0; ; n++ {
		if d.attempts >= d.in.Limits.MaxAttempts {
			return nil, trail, d.budgetFault(trail)
		}
		if wait := d.throttleWait(); wait > 0 {
			d.in.Clock.Sleep(wait)
		}
		a, saveErr := d.doAttempt(cursor, n+1)
		if saveErr != nil {
			return nil, trail, saveErr
		}
		dec := judge(a, d.in.Limits)
		if dec.accept {
			return dec.page, trail, nil
		}
		if !dec.retry || trail.retries >= d.in.Limits.MaxRetries {
			if dec.draft.reason == domain.ReasonUpstreamHTTP && trail.retries > 0 && a.status >= 500 && a.status <= 599 {
				dec.draft.detail = fmt.Sprintf("仍是 HTTP %d", a.status)
			}
			return nil, trail, d.finalize(dec.draft, trail)
		}
		backoff := d.backoff(trail.retries)
		wait := wire.WaitForRetry(backoff, dec.retryAfter.Wait, d.throttleWait())
		trail.record(dec.retryAfter, backoff, wait)
		if wait > 0 {
			d.in.Clock.Sleep(wait)
		}
	}
}

// doAttempt 发一次请求并留下事实与证据。证据先写正文（读到了字节才写）、再写 meta；
// 存证失败是本地读写错误，返回后不再发请求。
func (d *download) doAttempt(cursor int64, inPage int) (*attempt, *domain.Fault) {
	lim := d.in.Limits
	a := &attempt{seq: d.in.Evidence.Next(), page: d.pages, inPage: inPage, cursor: cursor}
	meta := wire.Meta{SchemaVersion: wire.MetaSchemaVersion, Sequence: a.seq, Page: a.page, Attempt: inPage,
		Method: http.MethodGet, URL: RequestURL(d.in.Base, cursor, lim.PageLimit)}
	meta.SentAt = wire.Stamp(d.in.Clock.Now())
	d.lastStart = d.in.Clock.Now()
	d.attempts++
	d.last = a
	req, err := http.NewRequest(http.MethodGet, meta.URL, nil)
	if err != nil {
		return nil, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "构造请求失败: %v", err)
	}
	// 只带 Accept-Encoding: identity（加 Go 默认的 Host 与 User-Agent），不带 Cookie 与 Authorization。
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := d.in.Client.Do(req)
	if err != nil {
		a.transportErr = err
		meta.Error = domain.CleanText(wire.ErrText(err), domain.MaxFragmentBytes)
		meta.ReceivedAt = wire.Stamp(d.in.Clock.Now())
		if f := d.save(meta, nil); f != nil {
			return nil, f
		}
		return a, nil
	}
	defer resp.Body.Close()
	a.gotHeaders, a.status, a.header = true, resp.StatusCode, resp.Header
	meta.Proto, meta.Status = resp.Proto, resp.StatusCode
	meta.Headers, meta.HeadersTruncated = wire.NormalizeHeaders(resp.Header)
	// 读上限取单响应上限与累计剩余的小者；读到「上限加一字节」即停并关闭正文，不再读。
	a.limit = min(lim.MaxBodyBytes, max(lim.MaxTotalBytes-d.total, 0))
	body, rerr := wire.ReadBounded(resp.Body, a.limit)
	if rerr == nil && int64(len(body)) > a.limit {
		resp.Body.Close()
	}
	d.total += int64(len(body))
	a.body = body
	switch {
	case rerr == nil:
	case isTimeout(rerr):
		a.readTimeout = true
	default:
		a.readErr = rerr
	}
	if rerr != nil {
		meta.Error = domain.CleanText(wire.ErrText(rerr), domain.MaxFragmentBytes)
	}
	meta.BodyBytes, meta.BodySHA256 = int64(len(body)), wire.BodySHA(body)
	meta.BodyComplete = rerr == nil && int64(len(body)) <= a.limit
	meta.ReceivedAt = wire.Stamp(d.in.Clock.Now())
	if f := d.save(meta, body); f != nil {
		return nil, f
	}
	return a, nil
}

// save 落盘证据；失败时返回本地读写错误，之后不再发请求。
func (d *download) save(meta wire.Meta, body []byte) *domain.Fault {
	var fault *domain.Fault
	if err := d.in.Evidence.Save(meta, body); errors.As(err, &fault) {
		fault.Message = strings.ReplaceAll(fault.Message, "\n", "；")
		return fault
	} else if err != nil {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "%v", err)
	}
	return nil
}

// throttleWait 给出距下一次尝试开始还要等多久：与上一次尝试的开始时刻至少相隔 MinInterval。首个请求前不睡。
func (d *download) throttleWait() time.Duration {
	if d.lastStart.IsZero() {
		return 0
	}
	return max(d.in.Limits.MinInterval-d.in.Clock.Now().Sub(d.lastStart), 0)
}

func (d *download) backoff(retry int) time.Duration {
	b := d.in.Limits.Backoff
	if len(b) == 0 {
		return 0
	}
	return b[min(retry, len(b)-1)]
}

// budgetFault 是发请求之前发现尝试次数已到上限：第 MaxAttempts 次本身不是失败点，只是不再发下一次。
func (d *download) budgetFault(trail retryTrail) *domain.Fault {
	draft := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget,
		detail: fmt.Sprintf("已发出 %d 次尝试", d.attempts)}
	if d.last != nil {
		draft.location = fmt.Sprintf("request %d", d.last.seq)
	}
	switch {
	case d.minOpenMS == 0:
		draft.detail += "，还没有取到任何 K 线"
	case d.minOpenMS <= d.in.FromMS:
		draft.detail += fmt.Sprintf("，已取到的数据覆盖到 --from %s，但还有请求没有成功", utcSecond(d.in.FromMS))
	default:
		draft.detail += fmt.Sprintf("，最早一根开盘于 %s，仍未到达 --from %s", utcSecond(d.minOpenMS), utcSecond(d.in.FromMS))
	}
	return d.finalize(draft, trail)
}

// conflictFault 是同一根 K 线出现了两个不同的版本。两个版本出自同一次尝试时只点名一份正文。
func (d *download) conflictFault(c *dataset.Conflict) *domain.Fault {
	heads := fmt.Sprintf("%s（区间 %s 至 %s）: 开盘 %s 的 K 线有两个版本，出自第 %d、%d 次尝试",
		catConflict, utcSecond(d.in.FromMS), utcSecond(d.in.ToMS), utcSecond(c.OpenMS), c.First.Attempt, c.Second.Attempt)
	first, second := d.bodyPath(c.First.Attempt), d.bodyPath(c.Second.Attempt)
	pointer := "原文见 " + first
	if second != first {
		pointer += "、" + second
	}
	values := func(r dataset.Row) string {
		return fmt.Sprintf("[%s %s %s %s %s]", r.Open, r.High, r.Low, r.Close, r.Volume)
	}
	return domain.NewFault(domain.FaultInput, domain.ReasonDataConflict, fmt.Sprint(c.OpenMS), "%s",
		strings.Join([]string{heads, "不重试", pointer, "两版的 o,h,l,c,vol 分别为 " + values(c.First) + " 与 " + values(c.Second)}, "；"))
}

func (d *download) bodyPath(seq int) string {
	return d.in.OutDir + "/raw/" + wire.BodyName(seq)
}

func utcSecond(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }
