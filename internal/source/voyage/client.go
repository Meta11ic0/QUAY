package voyage

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

const (
	maxSegmentMS  = int64(24 * time.Hour / time.Millisecond)
	maxRangeMS    = 31 * maxSegmentMS
	maxRequest    = 10 * time.Second
	maxBodyBytes  = int64(8 << 20)
	maxTotalBytes = int64(100 << 20)
)

// Input 是一次 VoyageFeed 历史下载所需的参数。LastMinutes 为零时使用明确的半开区间。
type Input struct {
	Base               *url.URL
	Market, Instrument string
	FromMS, ToMS       int64
	LastMinutes        int
	Client             *http.Client
	Clock              clock.Clock
	Evidence           *wire.Recorder
	OutDir             string
}

// Result 是已解析的请求区间、已确认行及其合并统计。
type Result struct {
	FromMS, ToMS int64
	Bars         []domain.Candle
	Stats        dataset.MergeStats
	Attempts     int
}

type download struct {
	in        Input
	bodyBytes int64
	result    Result
}

// Download 先冻结模拟时钟，再按最多一天的区间查行情。单段空响应不影响其他段。
func Download(in Input) (Result, *domain.Fault) {
	d := download{in: in, result: Result{FromMS: in.FromMS, ToMS: in.ToMS}}
	fault := d.run()
	return d.result, fault
}

func (d *download) run() *domain.Fault {
	if d.in.Base == nil || d.in.Client == nil || d.in.Clock == nil || d.in.Evidence == nil {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "VoyageFeed 下载缺少基址、客户端、时钟或证据记录器")
	}
	if err := ValidateIDs(d.in.Market, d.in.Instrument); err != nil {
		return domain.NewFault(domain.FaultInput, domain.ReasonDataWindow, "", "%v", err)
	}
	prefix := "/v1/markets/" + d.in.Market
	if fault := d.status(prefix + "/status"); fault != nil {
		return fault
	}
	var rows []dataset.Row
	for from := d.result.FromMS; from < d.result.ToMS; {
		to := min(from+maxSegmentMS, d.result.ToMS)
		part, fault := d.bars(prefix+"/bars", from, to)
		if fault != nil {
			return fault
		}
		rows = append(rows, part...)
		from = to
	}
	var conflict *dataset.Conflict
	d.result.Bars, d.result.Stats, conflict = dataset.Merge(rows, d.result.FromMS, d.result.ToMS)
	if conflict != nil {
		return domain.NewFault(domain.FaultInput, domain.ReasonDataConflict, strconv.FormatInt(conflict.OpenMS, 10),
			"VoyageFeed %s 开盘的 K 线有两个不同版本；原文见 %s 和 %s",
			when(conflict.OpenMS), d.bodyPath(conflict.First.Attempt), d.bodyPath(conflict.Second.Attempt))
	}
	if len(d.result.Bars) == 0 {
		return domain.NewFault(domain.FaultInput, domain.ReasonDataGap, strconv.FormatInt(d.result.FromMS, 10),
			"VoyageFeed 区间 %s 至 %s 内没有已确认的 K 线；原始响应见 %s",
			when(d.result.FromMS), when(d.result.ToMS), filepath.Join(d.in.OutDir, "raw"))
	}
	return nil
}

func (d *download) status(path string) *domain.Fault {
	return d.request(path, nil, func(body []byte, meta *wire.Meta) *domain.Fault {
		fields, err := object(body)
		if err != nil {
			return d.badResponse(meta, err)
		}
		eventTime, err := parseStatus(fields, d.in.Market)
		if err != nil {
			return d.badResponse(meta, err)
		}
		limit := eventTime.Truncate(time.Minute).UnixMilli()
		if d.in.LastMinutes != 0 {
			if d.in.LastMinutes < 1 || d.in.LastMinutes > 1440 {
				return d.fault(meta, domain.FaultInput, domain.ReasonDataWindow, "最近分钟数须在 1–1440 内")
			}
			d.result.ToMS = limit
			d.result.FromMS = limit - int64(d.in.LastMinutes)*domain.BarMs
		}
		from, to := d.result.FromMS, d.result.ToMS
		if from < 0 || to <= from || from%domain.BarMs != 0 || to%domain.BarMs != 0 || to-from > maxRangeMS {
			return d.fault(meta, domain.FaultInput, domain.ReasonDataWindow, "所请求区间须为非负、对齐分钟、长度不超过 31 天的时间段")
		}
		if to > limit {
			return d.fault(meta, domain.FaultInput, domain.ReasonDataWindow,
				"结束时刻 "+when(to)+" 晚于模拟时钟的已结束分钟 "+when(limit))
		}
		return nil
	})
}

func (d *download) bars(path string, from, to int64) ([]dataset.Row, *domain.Fault) {
	params := url.Values{
		"symbol":   {d.in.Instrument},
		"interval": {"1m"},
		"from":     {when(from)},
		"to":       {when(to)},
	}
	var rows []dataset.Row
	fault := d.request(path, params, func(body []byte, meta *wire.Meta) *domain.Fault {
		fields, err := object(body)
		if err != nil {
			return d.badResponse(meta, err)
		}
		seq, items, err := parseBars(fields)
		meta.AsOfSeq = seq
		if err != nil {
			return d.badResponse(meta, err)
		}
		if len(items) > maxRows {
			return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamRowsOverLimit,
				fmt.Sprintf("bars 的 items 有 %d 条，超过上限 %d", len(items), maxRows))
		}
		rows = make([]dataset.Row, 0, len(items))
		for i, raw := range items {
			row, inWindow, err := parseRow(raw, from, to, meta.Sequence)
			if err != nil {
				f := d.fault(meta, domain.FaultInput, domain.ReasonDataBadRow, fmt.Sprintf("bars 的 items 第 %d 项无效：%v", i+1, err))
				f.Location += fmt.Sprintf(" row %d", i+1)
				return f
			}
			if inWindow {
				rows = append(rows, row)
			}
		}
		return nil
	})
	return rows, fault
}

func (d *download) request(path string, params url.Values, parse func([]byte, *wire.Meta) *domain.Fault) *domain.Fault {
	target := *d.in.Base
	target.Path = path
	target.RawQuery = params.Encode()
	req, err := http.NewRequest(http.MethodGet, target.String(), nil)
	if err != nil {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "无法构造 VoyageFeed 的 GET 请求")
	}
	ctx, cancel := context.WithTimeout(req.Context(), maxRequest)
	defer cancel()
	req = req.WithContext(ctx)
	req.Header.Set("Accept-Encoding", "identity")
	d.result.Attempts++
	meta := wire.Meta{
		SchemaVersion: wire.MetaSchemaVersion, Sequence: d.in.Evidence.Next(),
		Page: d.result.Attempts, Attempt: 1, Method: http.MethodGet, URL: req.URL.String(),
		SentAt: wire.Stamp(d.in.Clock.Now()),
	}
	resp, err := d.in.Client.Do(req)
	if err != nil {
		meta.ReceivedAt = wire.Stamp(d.in.Clock.Now())
		meta.Error = domain.CleanText(wire.TransportText(err), domain.MaxFragmentBytes)
		return d.save(meta, nil, d.transportFault(&meta, err))
	}
	defer resp.Body.Close()
	meta.Proto, meta.Status = resp.Proto, resp.StatusCode
	meta.Headers, meta.HeadersTruncated = wire.NormalizeHeaders(resp.Header)
	limit := min(maxBodyBytes, maxTotalBytes-d.bodyBytes)
	body, readErr := wire.ReadBounded(resp.Body, limit)
	if readErr == nil && int64(len(body)) <= limit {
		readErr = ctx.Err()
	}
	meta.ReceivedAt = wire.Stamp(d.in.Clock.Now())
	meta.BodyBytes, meta.BodySHA256 = int64(len(body)), wire.BodySHA(body)
	meta.BodyComplete = readErr == nil && int64(len(body)) <= limit
	if readErr != nil {
		meta.Error = domain.CleanText(wire.ErrText(readErr), domain.MaxFragmentBytes)
	}
	d.bodyBytes += meta.BodyBytes
	fault := d.responseFault(&meta, limit, resp.Header, readErr)
	if fault == nil {
		fault = parse(body, &meta)
	}
	return d.save(meta, body, fault)
}

func (d *download) responseFault(meta *wire.Meta, limit int64, headers http.Header, readErr error) *domain.Fault {
	switch {
	case meta.BodyBytes > limit && limit < maxBodyBytes:
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamBudgetExceeded, "响应正文累计超过 100 MiB")
	case meta.BodyBytes > limit:
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamBodyTooLarge, "响应正文超过 8 MiB")
	case meta.Status == http.StatusTooManyRequests:
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamRateLimited, "上游返回 HTTP 429")
	case meta.Status != http.StatusOK:
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamHTTP, fmt.Sprintf("上游返回 HTTP %d", meta.Status))
	case isTimeout(readErr):
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamTimeout, "读取响应正文超过 10 秒总预算")
	case readErr != nil:
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamBodyTruncated, "响应正文传输中断")
	}
	for _, value := range headers.Values("Content-Encoding") {
		if !strings.EqualFold(strings.TrimSpace(value), "identity") {
			return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamBadResponse, "响应的 Content-Encoding 不是 identity")
		}
	}
	return nil
}

func (d *download) save(meta wire.Meta, body []byte, fault *domain.Fault) *domain.Fault {
	if err := d.in.Evidence.Save(meta, body); err != nil {
		var saved *domain.Fault
		if errors.As(err, &saved) {
			return domain.NewFault(saved.Kind, saved.Reason, saved.Location, "VoyageFeed：%s", saved.Message)
		}
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "VoyageFeed 保存证据失败")
	}
	return fault
}

func (d *download) fault(meta *wire.Meta, kind domain.FaultKind, reason, detail string) *domain.Fault {
	evidence := filepath.Join(d.in.OutDir, "raw", wire.MetaName(meta.Sequence))
	if meta.BodyBytes > 0 {
		evidence = d.bodyPath(meta.Sequence)
	}
	location := fmt.Sprintf("request %d", meta.Sequence)
	return domain.NewFault(kind, reason, location, "VoyageFeed 第 %d 次请求：%s；原文见 %s",
		meta.Sequence, domain.CleanText(detail, domain.MaxFragmentBytes), evidence)
}

func (d *download) badResponse(meta *wire.Meta, err error) *domain.Fault {
	reason := domain.ReasonUpstreamBadResponse
	var je *domain.JSONError
	if errors.As(err, &je) && je.Kind == domain.JSONTruncated {
		reason = domain.ReasonUpstreamBodyTruncated
	}
	return d.fault(meta, domain.FaultUpstream, reason, err.Error())
}

func (d *download) transportFault(meta *wire.Meta, err error) *domain.Fault {
	if isTimeout(err) {
		return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamTimeout, "请求超过 10 秒总预算")
	}
	return d.fault(meta, domain.FaultUpstream, domain.ReasonUpstreamNetwork, "未收到响应："+meta.Error)
}

func (d *download) bodyPath(sequence int) string {
	return filepath.Join(d.in.OutDir, "raw", wire.BodyName(sequence))
}

func isTimeout(err error) bool {
	var te net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &te) && te.Timeout()
}

func when(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }
