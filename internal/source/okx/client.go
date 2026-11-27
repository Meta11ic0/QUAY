package okx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"time"

	"sync/atomic"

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
	// Client 须由 wire.NewClient 构造；测试可以替换它的 Transport，造出网络里只能偶发出现的尝试。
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
	rows      []dataset.Row // 各页交来的行，失败时也用来算「已取得多少根」
	in        Input
	pages     int       // 当前页序号，从 1 起
	attempts  int       // 已发出的尝试次数
	total     int64     // 读到的正文累计字节数
	lastStart time.Time // 上一次尝试的开始时刻；还没有发过请求时是零值
	minOpenMS int64     // 已取得的最早一根的开盘时刻；rows 为空时无有效值
	last      *attempt  // 最近一次尝试
	// retries 是安排过的重试次数（每页各自计，这里累计）。
	retries int
	// handshaked 记录本次运行里该主机有没有成功完成过 TLS 握手。握手完成的回调跑在传输层的 goroutine 上，
	// 所以用原子量；判定时读的是这次尝试之前的值。
	handshaked atomic.Bool
}

// Download 下载 [FromMS, ToMS) 的已确认 1m K 线：对每页全部行取最小开盘时刻，不超过 FromMS 即停，其后不发请求。
// 每页由 getPage 负责节流、发请求、限长读、存证、判定与重试；页与数据的问题在这里判（空页、游标停滞、同键冲突）。
// 成功时返回合并后的 K 线与统计。每个失败出口都返回 *domain.Fault：上游类、数据类，或存证失败的本地类。
func Download(in Input) (*Result, *domain.Fault) {
	if in.Base == nil || in.Client == nil || in.Clock == nil || in.Evidence == nil {
		return &Result{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "下载的注入不完整")
	}
	d := &download{in: in, pages: 1}
	res, fault := d.run()
	if fault != nil && res == nil {
		// 失败时也带回已取得的进度：命令层要向用户说明证据目录里有什么。
		res = d.progress()
	}
	return res, fault
}

func (d *download) run() (*Result, *domain.Fault) {
	in := d.in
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
			if len(d.rows) == 0 {
				draft.detail += "，区间内没有取到任何 K 线"
			} else {
				draft.detail += fmt.Sprintf("，未能到达 --from %s；已取得的最早一根开盘于 %s，还差 %d 分钟",
					utcSecond(in.FromMS), utcSecond(d.minOpenMS), (d.minOpenMS-in.FromMS)/domain.BarMs)
			}
			// 空页属于不重试的类：说明里照实写「这一次不再重试」。
			trail.finalNoRetry = true
			return nil, d.finalize(draft, trail)
		}
		if len(d.rows) == 0 || page.MinTS < d.minOpenMS {
			d.minOpenMS = page.MinTS
		}
		d.rows = append(d.rows, page.Rows...)
		d.pages++
		if page.MinTS <= in.FromMS {
			break
		}
		if page.MinTS >= cursor {
			trail.finalNoRetry = true
			return nil, d.finalize(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamPageStalled, category: catStalled,
				detail: fmt.Sprintf("返回的最早一根开盘于 %s，不早于游标，无法继续翻页", utcSecond(page.MinTS))}, trail)
		}
		cursor = page.MinTS
	}
	bars, stats, conflict := dataset.Merge(d.rows, in.FromMS, in.ToMS)
	res := &Result{Bars: bars, Stats: stats, Pages: d.pages - 1, Attempts: d.attempts, BodyBytes: d.total, MinOpenMS: d.minOpenMS}
	res.Retries = d.retries
	if conflict != nil {
		return res, d.conflictFault(conflict)
	}
	return res, nil
}

// progress 是失败时的部分结果：已合并的 K 线与各项计数。
func (d *download) progress() *Result {
	bars, stats, _ := dataset.Merge(d.rows, d.in.FromMS, d.in.ToMS)
	pages := max(d.pages-1, 0)
	// 失败时已成功的页数与重试次数分开记：失败那页的首次尝试不是重试。
	return &Result{Bars: bars, Stats: stats, Pages: pages, Attempts: d.attempts, Retries: d.retries,
		BodyBytes: d.total, MinOpenMS: d.minOpenMS}
}

// getPage 取到一页通过判定的响应，或以失败告终。每次尝试之前先判尝试次数的上限（重试也计入，不发第 MaxAttempts+1 次；
// 上一次失败本该重试而次数已到上限时，在循环末尾立刻报预算错误，不先等退避）；相邻两次尝试的开始时刻至少相隔 MinInterval；
// 重试前的等待是退避、Retry-After 秒数、剩余节流间隔三者的最大值，一次 Sleep。
// 重试耗尽时取最后一次尝试的类别与位置。返回的 trail 是这一页的重试经过，定案时写进消息。
func (d *download) getPage(cursor int64) (page *Page, trail retryTrail, fault *domain.Fault) {
	trail = retryTrail{}
	for n := 0; ; n++ {
		// 翻到新页（或首页）时次数已满。重试路径在循环末尾先判，不会睡一轮才到这里。
		if d.attempts >= d.in.Limits.MaxAttempts {
			return nil, trail, d.budgetFault(trail, nil)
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
		if dec.draft.reason == domain.ReasonUpstreamHTTP && a.status >= 500 && a.status <= 599 {
			trail.statuses = append(trail.statuses, a.status)
		}
		if !dec.retry || trail.retries >= d.in.Limits.MaxRetries {
			// 按状态归类的 5xx 且重试过：这一页的每一次失败都是同一个 5xx 写「仍是」；中途变过状态，或中间夹着别的失败，
			// 写「最后一次为」。只换说明的开头（「返回 HTTP 503」），其后的部分（过长的 Retry-After 等）保留；
			// 读正文超时、累计上限这些不是按状态归类的草稿不在此列。
			if dec.draft.reason == domain.ReasonUpstreamHTTP && a.status >= 500 && a.status <= 599 && trail.retries > 0 {
				rest := strings.TrimPrefix(dec.draft.detail, fmt.Sprintf("返回 HTTP %d", a.status))
				if len(trail.statuses) == trail.retries+1 && trail.sameStatus() {
					dec.draft.detail = fmt.Sprintf("仍是 HTTP %d", a.status) + rest
				} else {
					dec.draft.detail = fmt.Sprintf("最后一次为 HTTP %d", a.status) + rest
				}
			}
			trail.finalNoRetry = !dec.retry
			return nil, trail, d.finalize(dec.draft, trail)
		}
		if d.attempts >= d.in.Limits.MaxAttempts {
			// 这一次失败本该重试，但尝试次数已到上限：不再等，也不再发，消息里带上这一次的结果。
			return nil, trail, d.budgetFault(trail, dec.draft)
		}
		backoff := d.backoff(trail.retries)
		wait := wire.WaitForRetry(backoff, dec.retryAfter.Wait, d.throttleWait())
		trail.record(dec.retryAfter, backoff, wait)
		d.retries++
		if wait > 0 {
			d.in.Clock.Sleep(wait)
		}
	}
}

// doAttempt 发一次请求并留下事实与证据。证据先写正文（读到了字节才写）、再写 meta；
// 存证失败是本地读写错误，返回后不再发请求。
func (d *download) doAttempt(cursor int64, inPage int) (*attempt, *domain.Fault) {
	lim := d.in.Limits
	a := &attempt{seq: d.in.Evidence.Next(), page: d.pages, inPage: inPage, cursor: cursor, verified: d.handshaked.Load()}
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
	// 每次尝试的时间预算由调用方自己再设一次（与 Client.Timeout 同一个预算）：Client.Timeout 的截止时间挂在标准库
	// 内部的请求副本上，这里看不到。读正文没报错而自己的预算已耗尽时按读正文超时处理——标准库在超时后先发 TLS
	// 关闭通知再关连接，对端若在这之间送来了结尾，只看读的错误值会把一次超时当成「正文已收齐」。
	ctx, cancel := context.WithTimeout(req.Context(), lim.RequestTimeout)
	defer cancel()
	// 只记握手成功：拿到响应头不是同一个意思（握手成功后对端也可能一个字节都不回）。
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(cs tls.ConnectionState, err error) {
			if err == nil && cs.HandshakeComplete {
				d.handshaked.Store(true)
			}
		},
	}))
	// 只带 Accept-Encoding: identity（加 Go 默认的 Host 与 User-Agent），不带 Cookie 与 Authorization。
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := d.in.Client.Do(req)
	if err != nil {
		a.transportErr = err
		meta.Error = domain.CleanText(wire.TransportText(err), domain.MaxFragmentBytes)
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
	// v4.2 冻结的顺序是上限在前：读到了「上限加一字节」就由上限判定，不看预算。
	if rerr == nil && ctx.Err() != nil && int64(len(body)) <= a.limit {
		rerr = ctx.Err()
	}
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

// budgetFault 是尝试次数到了上限：第 MaxAttempts 次本身不是失败点，只是不再发下一次，消息里说明上限与「第 N+1 次没有发出」。
// pending 是最后一次尝试的草稿：它本该重试而没发成时非空，消息里带上它的结果；翻到新页时才发现次数已满则为空。
// 重试说明并进了这条消息，不另加。
func (d *download) budgetFault(trail retryTrail, pending *faultDraft) *domain.Fault {
	draft := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget, omitNote: true,
		detail: fmt.Sprintf("已发出 %d 次尝试，达到单次下载的尝试次数上限，第 %d 次没有发出", d.attempts, d.attempts+1)}
	if d.last != nil {
		draft.location = fmt.Sprintf("request %d", d.last.seq)
	}
	switch {
	case len(d.rows) == 0:
		draft.detail += "；还没有取到任何 K 线"
	case d.minOpenMS <= d.in.FromMS:
		draft.detail += fmt.Sprintf("；已取到的数据覆盖到 --from %s，但还有请求没有成功", utcSecond(d.in.FromMS))
	default:
		draft.detail += fmt.Sprintf("；最早一根开盘于 %s，仍未到达 --from %s", utcSecond(d.minOpenMS), utcSecond(d.in.FromMS))
	}
	if pending != nil {
		draft.detail += fmt.Sprintf("；第 %d 次请求的结果是%s，因达到尝试次数上限没有再重试", d.attempts, resultText(pending))
		if trail.retries > 0 {
			waits := make([]string, len(trail.waits))
			for i, w := range trail.waits {
				waits[i] = formatWait(w)
			}
			draft.detail += fmt.Sprintf("（此前这一页已重试 %d 次，等待 %s）", trail.retries, strings.Join(waits, "、"))
		}
	}
	return d.finalize(draft, trail)
}

// resultText 是一次尝试的结果在预算消息里的写法：按状态归类时类别里已经带着状态码，其余是「类别: 说明」。
func resultText(dr *faultDraft) string {
	if dr.reason == domain.ReasonUpstreamHTTP {
		return dr.category
	}
	return dr.category + ": " + strings.TrimPrefix(dr.detail, "的")
}

// conflictFault 是同一根 K 线出现了两个不同的版本。两个版本出自同一次尝试时只点名一份正文。
func (d *download) conflictFault(c *dataset.Conflict) *domain.Fault {
	heads := fmt.Sprintf("%s（区间 %s 至 %s）: 开盘 %s 的 K 线有两个版本", catConflict,
		utcSecond(d.in.FromMS), utcSecond(d.in.ToMS), utcSecond(c.OpenMS))
	first, second := d.bodyPath(c.First.Attempt), d.bodyPath(c.Second.Attempt)
	pointer := "原文见 " + first
	if second != first {
		heads += fmt.Sprintf("，出自第 %d、%d 次尝试", c.First.Attempt, c.Second.Attempt)
		pointer += "、" + second
	} else {
		heads += fmt.Sprintf("，出自同一次尝试（第 %d 次）", c.First.Attempt)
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
