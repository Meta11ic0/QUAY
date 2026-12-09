package okx

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

func m(i int) int64 { return ts0 + int64(i)*60000 }

func runBoth(t *testing.T, f func(t *testing.T, h2 bool)) {
	for _, h2 := range []bool{false, true} {
		name := "HTTP1.1"
		if h2 {
			name = "HTTP2"
		}
		t.Run(name, func(t *testing.T) { f(t, h2) })
	}
}

func wantOK(t *testing.T, res *Result, fault *domain.Fault, bars, pages int) {
	t.Helper()
	if fault != nil {
		t.Fatalf("应成功，得到: %s | %s", fault.Reason, fault.Message)
	}
	if len(res.Bars) != bars || res.Pages != pages || res.Attempts != pages || res.Retries != 0 ||
		res.Stats.DuplicatesIgnored != 0 || res.Stats.UnconfirmedSkipped != 0 || len(res.Stats.UnconfirmedAt) != 0 {
		t.Fatalf("结果不符: 根 %d、页 %d、尝试 %d、重试 %d、计数 %+v", len(res.Bars), res.Pages, res.Attempts, res.Retries, res.Stats)
	}
	for i, b := range res.Bars {
		if b.OpenTimeMS != m(i) || b.CloseTimeMS != m(i+1) || b.AvailableAtMS != m(i+1) || b.ReceivedAtMS != 0 {
			t.Fatalf("第 %d 根的时间不符: %+v", i, b)
		}
	}
}

func wantFault(t *testing.T, res *Result, fault *domain.Fault, reason string, code int) *domain.Fault {
	t.Helper()
	if fault == nil {
		// 调用方可以不给结果（只关心失败的用例传 nil），这时不能解引用。
		if res == nil {
			t.Fatalf("应以 %s 失败，却成功了", reason)
		}
		t.Fatalf("应以 %s 失败，却成功了（%d 根）", reason, len(res.Bars))
	}
	if fault.Reason != reason || domain.ExitCodeOf(fault) != code || !domain.IsFailureReason(fault.Reason) {
		t.Fatalf("应得 %s（退 %d）: %s | %s", reason, code, fault.Reason, fault.Message)
	}
	return fault
}

// 两页以上成功：请求日志是字面值（首个 after 是 to_ms，其后是上一页全部行的最小开盘），末页带着 from 之前的一行，
// 覆盖 from 之后不再发请求；首个请求前不睡，其后每次尝试前补足 250 毫秒；证据每次尝试一对文件。
func TestDownloadPages(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		lim := DefaultLimits()
		lim.PageLimit = 3
		r := newRig(t, h2, series(m(-1), 9), lim)
		res, fault := r.run(t, m(0), m(8))
		wantOK(t, res, fault, 8, 3)
		want := []string{fmt.Sprint(m(8)), fmt.Sprint(m(5)), fmt.Sprint(m(2))}
		if got := r.ex.Afters(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("请求日志不符:\n got %v\nwant %v", got, want)
		}
		if slept := r.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint([]time.Duration{250 * time.Millisecond, 250 * time.Millisecond}) {
			t.Errorf("睡眠记录不符: %v", slept)
		}
		starts := r.ex.Starts()
		if len(starts) != 3 || !starts[0].Equal(baseTime) {
			t.Errorf("应有 3 次请求，首个请求前不应推进时钟: %v", starts)
		}
		for i := 1; i < len(starts); i++ {
			if starts[i].Sub(starts[i-1]) < 250*time.Millisecond {
				t.Errorf("相邻请求的间隔小于 250 毫秒: %v", starts[i].Sub(starts[i-1]))
			}
		}
		metas := r.metas(t)
		if len(metas) != 3 || len(r.fs.data) != 6 {
			t.Fatalf("应有 3 份 meta 与 3 份正文: %d %d", len(metas), len(r.fs.data))
		}
		for i, mt := range metas {
			proto := "HTTP/1.1"
			if h2 {
				proto = "HTTP/2.0"
			}
			if mt.Sequence != i+1 || mt.Page != i+1 || mt.Attempt != 1 || mt.Status != 200 || mt.Proto != proto ||
				!mt.BodyComplete || mt.Error != "" || mt.URL != r.srv.URL+"/api/v5/market/history-candles?instId=BTC-USDT&bar=1m&limit=3&after="+want[i] {
				t.Errorf("第 %d 份 meta 不符: %+v", i+1, mt)
			}
			body := r.fs.data[fmt.Sprintf("/o/ds/raw/%04d.body", i+1)]
			if mt.BodyBytes != int64(len(body)) || mt.BodySHA256 != wire.BodySHA(body) {
				t.Errorf("第 %d 份 meta 的正文指纹不符", i+1)
			}
		}
		// 末页的正文里有 from 之前的那一行。
		if !strings.Contains(string(r.fs.data["/o/ds/raw/0003.body"]), fmt.Sprint(m(-1))) {
			t.Errorf("末页应带着 from 之前的一行")
		}
		noBadRequests(t, r)
	})
}

// 页内全排列：输出与请求日志都不变。
func TestDownloadInPagePermutations(t *testing.T) {
	bars := series(m(0), 6)
	var want string
	var wantLog []string
	perms := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	for i, p := range perms {
		lim := DefaultLimits()
		lim.PageLimit = 3
		r := newRig(t, false, bars, lim)
		r.ex.Perm = p
		res, fault := r.run(t, m(0), m(6))
		wantOK(t, res, fault, 6, 2)
		got := fmt.Sprint(res.Bars)
		if i == 0 {
			want, wantLog = got, r.ex.Afters()
		} else if got != want || strings.Join(r.ex.Afters(), ",") != strings.Join(wantLog, ",") {
			t.Errorf("排列 %v 的结果或请求日志不同", p)
		}
	}
}

func TestDownloadEpochPage(t *testing.T) {
	for _, perm := range [][]int{{2, 1, 0}, {1, 2, 0}, {0, 1, 2}} {
		t.Run(fmt.Sprint(perm), func(t *testing.T) {
			r := newRig(t, false, series(0, 3), DefaultLimits())
			r.ex.Perm = perm
			res, fault := r.run(t, 0, 180000)
			if fault != nil || res.Attempts != 1 || res.MinOpenMS != 0 || len(res.Bars) != 3 ||
				res.Bars[0].OpenTimeMS != 0 || res.Bars[2].CloseTimeMS != 180000 {
				t.Fatalf("纪元开盘应在一页内取齐: %+v, %v", res, fault)
			}
			if got := r.ex.Afters(); len(got) != 1 || got[0] != "180000" {
				t.Errorf("请求游标应只有窗口终点: %v", got)
			}
		})
	}
}

// 节流三档：处理耗时 0、100、300 毫秒。等待 = 250 毫秒减去已用时间，不足才睡；退避小于间隔时仍满足间隔。
func TestDownloadThrottle(t *testing.T) {
	cases := []struct {
		handle time.Duration
		want   []time.Duration
	}{
		{0, []time.Duration{250 * time.Millisecond, 250 * time.Millisecond, 250 * time.Millisecond}},
		{100 * time.Millisecond, []time.Duration{150 * time.Millisecond, 150 * time.Millisecond, 150 * time.Millisecond}},
		{300 * time.Millisecond, nil},
	}
	for _, c := range cases {
		lim := DefaultLimits()
		lim.PageLimit = 3
		r := newRig(t, false, series(m(0), 10), lim)
		r.ex.Advance = c.handle
		res, fault := r.run(t, m(0), m(10))
		wantOK(t, res, fault, 10, 4)
		if got := r.clock.Slept(); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("处理耗时 %v：睡眠记录应为 %v，得到 %v", c.handle, c.want, got)
		}
	}
	// 退避 100 毫秒小于节流间隔：重试前的等待取最大值，仍是 250 毫秒。
	lim := DefaultLimits()
	lim.Backoff = []time.Duration{100 * time.Millisecond}
	r := newRig(t, false, series(m(0), 3), lim)
	r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
	res, fault := r.run(t, m(0), m(3))
	if fault != nil || res.Attempts != 2 || res.Retries != 1 {
		t.Fatalf("应重试一次后成功: %v %+v", fault, res)
	}
	if slept := r.clock.Slept(); len(slept) != 1 || slept[0] != 250*time.Millisecond {
		t.Errorf("重试前的等待应满足节流间隔: %v", slept)
	}
}

// 可重试的错误之后成功：429、500、503、断连、超时、业务码 50011，各恰 2 次尝试、睡眠 1 秒；
// 混合序列 429、500、断连、200 的睡眠恰为 1、2、4 秒。重试的尝试同样存证。
func TestDownloadRetryThenSuccess(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		cases := map[string]script{
			"429":       {Status: http.StatusTooManyRequests, Body: []byte(`{"code":"50011","msg":"x"}`)},
			"500":       {Status: http.StatusInternalServerError, Body: []byte(`<html>oops</html>`)},
			"503":       {Status: http.StatusServiceUnavailable, Body: []byte(``)},
			"断连":        {Behavior: "abort"},
			"超时":        {Behavior: "hang"},
			"读正文超时":     {Behavior: "hangBody", Partial: []byte(`{"code":"0","data":[`)},
			"传输层截断":     {Behavior: "shortBody", Partial: []byte(`{"code":"0","data":[["1795644300000"`)},
			"声明长度没收齐":   {Behavior: "shortBody", Declared: 5000, Partial: []byte(`{"code":"0","data":[["1795644300000"`)},
			"业务码 50011": {Body: []byte(`{"code":"50011","msg":"too many requests"}`)},
		}
		for name, sc := range cases {
			t.Run(name, func(t *testing.T) {
				r := newRig(t, h2, series(m(0), 3), smallLimits())
				r.ex.Script[1] = sc
				res, fault := r.run(t, m(0), m(3))
				if fault != nil {
					t.Fatalf("应重试一次后成功: %s | %s", fault.Reason, fault.Message)
				}
				if res.Attempts != 2 || res.Pages != 1 || res.Retries != 1 || len(res.Bars) != 3 {
					t.Errorf("应恰 2 次尝试、1 页: %+v", res)
				}
				if slept := r.clock.Slept(); len(slept) != 1 || slept[0] != time.Second {
					t.Errorf("睡眠应恰为 1 秒: %v", slept)
				}
				if len(r.metas(t)) != 2 {
					t.Errorf("重试的尝试也应存证")
				}
			})
		}
		t.Run("混合序列", func(t *testing.T) {
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
			r.ex.Script[2] = script{Status: http.StatusBadGateway, Body: []byte(`{}`)}
			r.ex.Script[3] = script{Behavior: "abort"}
			res, fault := r.run(t, m(0), m(3))
			if fault != nil || res.Attempts != 4 || res.Retries != 3 || res.Pages != 1 {
				t.Fatalf("应 4 次尝试后成功: 尝试 %d、重试 %d、页 %d、%d 根、%v", res.Attempts, res.Retries, res.Pages, len(res.Bars), fault)
			}
			if slept := r.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint([]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
				t.Errorf("睡眠应恰为 1、2、4 秒: %v", slept)
			}
			metas := r.metas(t)
			if len(metas) != 4 || metas[3].Attempt != 4 || metas[3].Page != 1 {
				t.Errorf("证据应记录第 1 页的 4 次尝试: %+v", metas)
			}
			// 连接不复用：桩被打了 4 次、调用方记了 4 次尝试、有 4 份证据，三者相等。
			// 没有这一条，标准库在复用连接上的悄悄重发会让桩比调用方多 1 次。
			if r.ex.Hits() != res.Attempts || r.ex.Hits() != len(metas) {
				t.Errorf("桩命中 %d 次、尝试 %d 次、证据 %d 份，三者应相等", r.ex.Hits(), res.Attempts, len(metas))
			}
			noBadRequests(t, r)
		})
	})
}

// 重试预算按请求计：每页各自有 MaxRetries 次；一个请求用完预算仍失败就耗尽。
func TestDownloadRetryBudgetPerRequest(t *testing.T) {
	r := newRig(t, false, series(m(0), 6), smallLimits())
	r.lim.MaxRetries = 1
	r.lim.PageLimit = 3
	r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}     // 第 1 页的第 1 次
	r.ex.Script[3] = script{Status: http.StatusInternalServerError, Body: []byte(`{}`)} // 第 2 页的第 1 次
	res, fault := r.run(t, m(0), m(6))
	if fault != nil || res.Attempts != 4 || res.Pages != 2 || res.Retries != 2 {
		t.Fatalf("两页应各用掉自己的 1 次重试: %v %+v", fault, res)
	}
	r = newRig(t, false, series(m(0), 3), smallLimits())
	r.lim.MaxRetries = 1
	r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
	r.ex.Script[2] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
	res, fault = r.run(t, m(0), m(3))
	wantFault(t, res, fault, domain.ReasonUpstreamRateLimited, 3)
	if r.ex.Hits() != 2 {
		t.Errorf("预算为 1 时只应再试 1 次: %d", r.ex.Hits())
	}
}

// 重试耗尽：每类一例，恰 4 次尝试，睡眠 1、2、4 秒；取最后一次尝试的类别与位置；证据指向按实际文件说。
func TestDownloadRetryExhausted(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		cases := []struct {
			name, reason, where, pointer string
			sc                           script
		}{
			{"429 耗尽", domain.ReasonUpstreamRateLimited, "request 4", "原文见 /o/ds/raw/0004.body", script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}},
			{"500 耗尽", domain.ReasonUpstreamHTTP, "request 4", "原文见 /o/ds/raw/0004.body", script{Status: http.StatusInternalServerError, Body: []byte(`{}`)}},
			{"断连耗尽", domain.ReasonUpstreamNetwork, "request 4", "记录见 /o/ds/raw/0004.meta.json", script{Behavior: "abort"}},
			{"超时耗尽", domain.ReasonUpstreamTimeout, "request 4", "记录见 /o/ds/raw/0004.meta.json", script{Behavior: "hang"}},
			{"成帧层截断耗尽", domain.ReasonUpstreamBodyTruncated, "request 4", "已收到的部分见 /o/ds/raw/0004.body", script{Behavior: "shortBody", Partial: []byte(`{"code":"0","data":[["1795644300000"}`)}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t, h2, series(m(0), 3), smallLimits())
				for i := 1; i <= 4; i++ {
					r.ex.Script[i] = c.sc
				}
				res, fault := r.run(t, m(0), m(3))
				f := wantFault(t, res, fault, c.reason, 3)
				if f.Kind != domain.FaultUpstream || f.Location != c.where {
					t.Errorf("应为上游类、位置 %s: Kind %d、位置 %q", c.where, f.Kind, f.Location)
				}
				if slept := r.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint([]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
					t.Errorf("睡眠应恰为 1、2、4 秒: %v", slept)
				}
				if r.ex.Hits() != 4 || len(r.metas(t)) != 4 {
					t.Errorf("应恰 4 次尝试: 命中 %d", r.ex.Hits())
				}
				// 网络类的系统错误原文排在证据指向之后，所以这里用包含而不是结尾。
				if !strings.Contains(f.Message, "此前已重试 3 次（等待 1 秒、2 秒、4 秒）；"+c.pointer) {
					t.Errorf("消息结尾不符: %s", f.Message)
				}
				if !strings.HasPrefix(f.Message, "（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: 第 4 次请求（第 1 页的第 4 次尝试）") &&
					!strings.Contains(f.Message, "（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: 第 4 次请求（第 1 页的第 4 次尝试）") {
					t.Errorf("消息应含区间与位置: %s", f.Message)
				}
				if c.reason == domain.ReasonUpstreamHTTP && (!strings.Contains(f.Message, "仍是 HTTP 500") ||
					!strings.HasPrefix(f.Message, "上游返回 HTTP 500（区间")) {
					t.Errorf("5xx 耗尽应写最后一次的状态: %s", f.Message)
				}
			})
		}
		t.Run("超时、502、截断、502", func(t *testing.T) {
			// v4 第二节点名的序列：中间夹着别的失败，不能写「仍是」。
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			r.ex.Script[1] = script{Behavior: "hang"}
			r.ex.Script[2] = script{Status: http.StatusBadGateway, Body: []byte(`{}`)}
			r.ex.Script[3] = script{Behavior: "shortBody", Partial: []byte(`{"code":"0","data":[["1"`)}
			r.ex.Script[4] = script{Status: http.StatusBadGateway, Body: []byte(`{}`)}
			res, fault := r.run(t, m(0), m(3))
			f := wantFault(t, res, fault, domain.ReasonUpstreamHTTP, 3)
			if !strings.Contains(f.Message, "第 4 次请求（第 1 页的第 4 次尝试）最后一次为 HTTP 502；此前已重试 3 次（等待 1 秒、2 秒、4 秒）") ||
				strings.Contains(f.Message, "仍是") || f.Location != "request 4" {
				t.Errorf("混合序列应写「最后一次为」: %s", f.Message)
			}
		})
		t.Run("5xx 中途变过", func(t *testing.T) {
			// 各次的状态不同：写「最后一次为」，不写「仍是」。
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			for i, status := range []int{500, 502, 503, 502} {
				r.ex.Script[i+1] = script{Status: status, Body: []byte(`{}`)}
			}
			res, fault := r.run(t, m(0), m(3))
			f := wantFault(t, res, fault, domain.ReasonUpstreamHTTP, 3)
			if !strings.Contains(f.Message, "第 4 次请求（第 1 页的第 4 次尝试）最后一次为 HTTP 502") || strings.Contains(f.Message, "仍是") {
				t.Errorf("状态变过应写「最后一次为」: %s", f.Message)
			}
		})
	})
}

// 不重试：400、403、其余业务码、3xx、停滞、条数超限、JSON 层截断、Retry-After 超过 60 秒，恰 1 次尝试、不睡。
func TestDownloadNoRetry(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		row := stubBar{MS: m(3), O: "1", H: "2", L: "0.5", C: "1.5", V: "1", Confirm: "1"}
		over := `{"code":"0","data":[` + strings.Join(repeatRow(rowLit(fmt.Sprint(m(0))), 301), ",") + `]}`
		cases := []struct {
			name, reason string
			sc           script
		}{
			{"400", domain.ReasonUpstreamHTTP, script{Status: http.StatusBadRequest, Body: []byte(`{}`)}},
			{"403", domain.ReasonUpstreamHTTP, script{Status: http.StatusForbidden, Body: []byte(`{}`)}},
			{"404", domain.ReasonUpstreamHTTP, script{Status: http.StatusNotFound, Body: []byte(`{}`)}},
			{"204", domain.ReasonUpstreamHTTP, script{Status: http.StatusNoContent}},
			{"业务码", domain.ReasonUpstreamBusiness, script{Body: []byte(`{"code":"51001","msg":"instrument does not exist"}`)}},
			{"游标停滞", domain.ReasonUpstreamPageStalled, script{Body: []byte(pageOf(row))}},
			{"条数超限", domain.ReasonUpstreamRowsOverLimit, script{Body: []byte(over)}},
			{"JSON 层截断", domain.ReasonUpstreamBodyTruncated, script{Body: []byte(`{"code":"0","data":[["1"`)}},
			{"Retry-After 超过 60 秒", domain.ReasonUpstreamRateLimited, script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "61"}, Body: []byte(`{}`)}},
			{"5xx 上 Retry-After 超过 60 秒", domain.ReasonUpstreamHTTP, script{Status: http.StatusServiceUnavailable, Header: map[string]string{"Retry-After": "120"}, Body: []byte(`{}`)}},
			{"301", domain.ReasonUpstreamHTTP, script{Status: http.StatusMovedPermanently, Header: map[string]string{"Location": "/canary"}, Body: []byte(`{}`)}},
			{"gzip", domain.ReasonUpstreamBadResponse, script{Header: map[string]string{"Content-Encoding": "gzip"}, Body: []byte{0x1f, 0x8b, 1, 2, 3}}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t, h2, series(m(0), 3), smallLimits())
				r.ex.Script[1] = c.sc
				res, fault := r.run(t, m(0), m(3))
				f := wantFault(t, res, fault, c.reason, 3)
				if r.ex.Hits() != 1 || len(r.clock.Slept()) != 0 || f.Location != "request 1" {
					t.Errorf("应恰 1 次尝试、不睡: 命中 %d、睡眠 %v、位置 %q", r.ex.Hits(), r.clock.Slept(), f.Location)
				}
				if !strings.Contains(f.Message, "；不重试；") {
					t.Errorf("消息应写不重试: %s", f.Message)
				}
				if r.ex.Other() != 0 {
					t.Errorf("不应跟随重定向去打别的路径: %d", r.ex.Other())
				}
			})
		}
		t.Run("证书校验失败不重试", func(t *testing.T) {
			// 用系统的根证书连 TLS 桩：桩的证书不是系统根签的，证书校验失败。
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			base, _ := ParseBaseURL(r.srv.URL)
			in := Input{Base: base, FromMS: m(0), ToMS: m(3), Limits: r.lim, Client: wire.NewClient(nil, r.lim.RequestTimeout),
				Clock: r.clock, Evidence: wire.NewRecorder(r.fs, "/o/ds", r.clock), OutDir: "/o/ds"}
			res, fault := Download(in)
			f := wantFault(t, res, fault, domain.ReasonUpstreamNetwork, 3)
			if r.ex.Hits() != 0 || len(r.clock.Slept()) != 0 || !strings.Contains(f.Message, "TLS 证书校验失败") {
				t.Errorf("证书校验失败应不重试、也到不了桩: 命中 %d、睡眠 %v、消息 %s", r.ex.Hits(), r.clock.Slept(), f.Message)
			}
		})
	})
}

// Retry-After 走真实链路：整数秒与 HTTP 日期（相对同一响应的 Date 头）都采用；恰 60 采用、61 失败；非法值按退避等待并注明。
func TestDownloadRetryAfter(t *testing.T) {
	date := "Wed, 25 Nov 2026 22:00:00 GMT"
	cases := []struct {
		name   string
		status int
		header map[string]string
		want   []time.Duration
		fail   bool
		note   string
	}{
		{"比退避短时用退避", 429, map[string]string{"Retry-After": "0"}, []time.Duration{time.Second}, false, ""},
		{"比退避长时采用", 429, map[string]string{"Retry-After": "5"}, []time.Duration{5 * time.Second}, false, "其中第 1 次按 Retry-After 延长"},
		{"恰 60 秒采用", 503, map[string]string{"Retry-After": "60"}, []time.Duration{60 * time.Second}, false, ""},
		{"61 秒立即失败", 429, map[string]string{"Retry-After": "61"}, nil, true, ""},
		{"无法识别按退避", 429, map[string]string{"Retry-After": "abc"}, []time.Duration{time.Second}, false, "Retry-After 无法识别，已按退避等待"},
		{"日期差 7 秒", 503, map[string]string{"Retry-After": "Wed, 25 Nov 2026 22:00:07 GMT", "Date": date}, []time.Duration{7 * time.Second}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, false, series(m(0), 3), smallLimits())
			r.ex.Script[1] = script{Status: c.status, Header: c.header, NoDate: c.header["Date"] == "", Body: []byte(`{}`)}
			res, fault := r.run(t, m(0), m(3))
			if c.fail {
				f := wantFault(t, res, fault, domain.ReasonUpstreamRateLimited, 3)
				if r.ex.Hits() != 1 || len(r.clock.Slept()) != 0 || !strings.Contains(f.Message, "Retry-After 要求等待 61 秒，超过 60 秒上限；不重试；") {
					t.Errorf("61 秒应立即失败且不睡: 命中 %d、睡眠 %v、消息 %s", r.ex.Hits(), r.clock.Slept(), f.Message)
				}
				return
			}
			if fault != nil || r.ex.Hits() != 2 {
				t.Fatalf("应重试一次后成功: %v", fault)
			}
			if slept := r.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint(c.want) {
				t.Errorf("睡眠应为 %v，得到 %v", c.want, slept)
			}
		})
	}
	// 四次都是 429：第 1 次的 Retry-After 无法识别，其后三次是 0，所以各等退避的 1、2、4 秒。
	unrecognized := newRig(t, false, series(m(0), 3), smallLimits())
	for i := 1; i <= 4; i++ {
		unrecognized.ex.Script[i] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "0"}, Body: []byte(`{}`)}
	}
	unrecognized.ex.Script[1] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "abc", "Date": date}, Body: []byte(`{}`)}
	_, fault := unrecognized.run(t, m(0), m(3))
	f := wantFault(t, nil, fault, domain.ReasonUpstreamRateLimited, 3)
	if want := "此前已重试 3 次（等待 1 秒、2 秒、4 秒），Retry-After 无法识别，已按退避等待"; !strings.Contains(f.Message, want) {
		t.Errorf("消息应含 %q: %s", want, f.Message)
	}
	longFirst := newRig(t, false, series(m(0), 3), smallLimits())
	for i := 1; i <= 4; i++ {
		longFirst.ex.Script[i] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "0"}, Body: []byte(`{}`)}
	}
	longFirst.ex.Script[1] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "5"}, Body: []byte(`{}`)}
	_, fault = longFirst.run(t, m(0), m(3))
	f = wantFault(t, nil, fault, domain.ReasonUpstreamRateLimited, 3)
	if want := "此前已重试 3 次（等待 5 秒、2 秒、4 秒），其中第 1 次按 Retry-After 延长"; !strings.Contains(f.Message, want) {
		t.Errorf("消息应含 %q: %s", want, f.Message)
	}
	noDate := newRig(t, false, series(m(0), 3), smallLimits())
	for i := 1; i <= 4; i++ {
		noDate.ex.Script[i] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "0"}, Body: []byte(`{}`)}
	}
	noDate.ex.Script[1] = script{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "Wed, 25 Nov 2026 22:00:07 GMT"}, NoDate: true, Body: []byte(`{}`)}
	_, fault = noDate.run(t, m(0), m(3))
	f = wantFault(t, nil, fault, domain.ReasonUpstreamRateLimited, 3)
	if !strings.Contains(f.Message, "Retry-After 的日期缺少可比的 Date 头，已按退避等待") {
		t.Errorf("消息应注明缺少 Date 头: %s", f.Message)
	}
}

// HTTP 200 上的业务码 50011 带过长的 Retry-After：与 429 上的同样情形一致，立即失败，恰一次请求、不睡。
func TestDownloadBusinessRateLimitWithTooLongRetryAfter(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		r := newRig(t, h2, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Header: map[string]string{"Retry-After": "61"}, Body: []byte(`{"code":"50011","msg":"Too Many Requests"}`)}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonUpstreamRateLimited, 3)
		if r.ex.Hits() != 1 || len(r.clock.Slept()) != 0 || !strings.Contains(f.Message, "Retry-After 要求等待 61 秒，超过 60 秒上限；不重试；") {
			t.Errorf("业务码 50011 的 61 秒应立即失败且不睡: 命中 %d、睡眠 %v、消息 %s", r.ex.Hits(), r.clock.Slept(), f.Message)
		}
	})
}

// 三种上限都是恰等允许、多一拒绝；读到「上限加一字节」即停；尝试次数上限含重试，第 N+1 次不发。
func TestDownloadLimits(t *testing.T) {
	bars := series(m(0), 12)
	t.Run("单响应", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			delta int64
			ok    bool
		}{{"恰等于上限", 0, true}, {"少一字节", -1, false}} {
			lim := DefaultLimits()
			lim.PageLimit = 12
			lim.MaxBodyBytes = int64(len(pageOf(bars...))) + c.delta
			r := newRig(t, false, bars, lim)
			res, fault := r.run(t, m(0), m(12))
			if c.ok && (fault != nil || len(res.Bars) != 12) {
				t.Errorf("%s: 恰等于上限应通过: %v", c.name, fault)
			}
			if !c.ok {
				wantFault(t, res, fault, domain.ReasonUpstreamBodyTooLarge, 3)
				if r.ex.Hits() != 1 || int64(len(r.fs.data["/o/ds/raw/0001.body"])) != lim.MaxBodyBytes+1 {
					t.Errorf("多一字节应恰读上限加一: 命中 %d、正文 %d 字节", r.ex.Hits(), len(r.fs.data["/o/ds/raw/0001.body"]))
				}
			}
		}
	})
	t.Run("累计", func(t *testing.T) {
		lim0 := DefaultLimits()
		lim0.PageLimit = 3
		r := newRig(t, false, bars, lim0)
		res, fault := r.run(t, m(0), m(12))
		wantOK(t, res, fault, 12, 4)
		total := res.BodyBytes
		if res.BodyBytes <= 0 {
			t.Fatalf("应读到正文")
		}
		lim := lim0
		lim.MaxTotalBytes = total
		r = newRig(t, false, bars, lim)
		if res, fault = r.run(t, m(0), m(12)); fault != nil || len(res.Bars) != 12 {
			t.Errorf("累计恰等于上限应通过: %v", fault)
		}
		lim.MaxTotalBytes = total - 1
		r = newRig(t, false, bars, lim)
		res, fault = r.run(t, m(0), m(12))
		wantFault(t, res, fault, domain.ReasonUpstreamBudgetExceeded, 3)
		if len(r.metas(t)) != 4 {
			t.Errorf("累计超限应在最后一页触发: %d 份证据", len(r.metas(t)))
		}
	})
	t.Run("尝试次数", func(t *testing.T) {
		lim := DefaultLimits()
		lim.PageLimit = 3
		lim.MaxAttempts = 4
		r := newRig(t, false, bars, lim)
		res, fault := r.run(t, m(0), m(12))
		wantOK(t, res, fault, 12, 4)
		lim.MaxAttempts = 3
		r = newRig(t, false, bars, lim)
		res, fault = r.run(t, m(0), m(12))
		f := wantFault(t, res, fault, domain.ReasonUpstreamBudgetExceeded, 3)
		if r.ex.Hits() != 3 || f.Location != "request 3" || !strings.Contains(f.Message, "全部响应见 /o/ds/raw/") {
			t.Errorf("第 4 次不应发出: 命中 %d、位置 %q、消息 %s", r.ex.Hits(), f.Location, f.Message)
		}
		// 重试也计入：一次 429 用掉一次尝试，翻到第 3 页前就用完了 3 次。
		lim.MaxAttempts = 3
		r = newRig(t, false, bars, lim)
		r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
		res, fault = r.run(t, m(0), m(12))
		wantFault(t, res, fault, domain.ReasonUpstreamBudgetExceeded, 3)
		if r.ex.Hits() != 3 {
			t.Errorf("重试应计入尝试次数: 命中 %d", r.ex.Hits())
		}
		// 上一次失败本该重试而次数已满：不再等、不再发，位置是那一次，消息带上它的结果。
		lim.MaxAttempts = 3
		r = newRig(t, false, bars, lim)
		r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
		r.ex.Script[3] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
		res, fault = r.run(t, m(0), m(12))
		f = wantFault(t, res, fault, domain.ReasonUpstreamBudgetExceeded, 3)
		// 睡眠只有第 1 次之后的 1 秒重试与第 2 页首次尝试前的 250 毫秒节流。
		if r.ex.Hits() != 3 || f.Location != "request 3" ||
			fmt.Sprint(r.clock.Slept()) != fmt.Sprint([]time.Duration{time.Second, 250 * time.Millisecond}) ||
			!strings.Contains(f.Message, "第 3 次请求的结果是上游限流: 收到 HTTP 429") {
			t.Errorf("次数已满时不为发不出的重试等待: 命中 %d、位置 %q、睡眠 %v、消息 %s", r.ex.Hits(), f.Location, r.clock.Slept(), f.Message)
		}
	})
}

// 空页（首页、第 k 页、重试之后）与游标停滞（最小开盘等于游标、大于游标）。
func TestDownloadEmptyPageAndStall(t *testing.T) {
	t.Run("首页为空", func(t *testing.T) {
		r := newRig(t, false, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Body: []byte(`{"code":"0","data":[]}`)}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonUpstreamEmptyPage, 3)
		want := "上游返回空页（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: 第 1 次请求（after=" +
			fmt.Sprint(m(3)) + "，即 2025-01-01T00:03:00Z）返回 0 条，区间内没有取到任何 K 线；不重试；原文见 /o/ds/raw/0001.body"
		if f.Message != want || f.Location != "request 1" {
			t.Errorf("消息不符:\n got %s\nwant %s", f.Message, want)
		}
	})
	t.Run("第 k 页为空", func(t *testing.T) {
		r := newRig(t, false, series(m(5), 5), smallLimits()) // 只覆盖到 m(5)，窗口从 m(0) 开始
		res, fault := r.run(t, m(0), m(10))
		f := wantFault(t, res, fault, domain.ReasonUpstreamEmptyPage, 3)
		if r.ex.Hits() != 2 || f.Location != "request 2" ||
			!strings.Contains(f.Message, "未能到达 --from 2025-01-01T00:00:00Z；已取得的最早一根开盘于 2025-01-01T00:05:00Z，还差 5 分钟") {
			t.Errorf("第 k 页为空不符: 命中 %d、位置 %q、消息 %s", r.ex.Hits(), f.Location, f.Message)
		}
	})
	t.Run("重试之后才空", func(t *testing.T) {
		r := newRig(t, false, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}
		r.ex.Script[2] = script{Body: []byte(`{"code":"0","data":[]}`)}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonUpstreamEmptyPage, 3)
		metas := r.metas(t)
		if f.Location != "request 2" || len(metas) != 2 || metas[1].Page != 1 || metas[1].Attempt != 2 {
			t.Errorf("位置应是第 2 次尝试（页序号仍是 1）: %q %+v", f.Location, metas)
		}
		if !strings.Contains(f.Message, "第 2 次请求（第 1 页的第 2 次尝试，after="+fmt.Sprint(m(3))+"，即 2025-01-01T00:03:00Z）返回 0 条，区间内没有取到任何 K 线；此前已重试 1 次（等待 1 秒），这一次不再重试") {
			t.Errorf("消息不符: %s", f.Message)
		}
	})
	for name, ms := range map[string]int64{"等于游标": m(3), "大于游标": m(4)} {
		t.Run("游标停滞，最小开盘"+name, func(t *testing.T) {
			r := newRig(t, false, series(m(0), 3), smallLimits())
			r.ex.Script[1] = script{Body: []byte(pageOf(stubBar{MS: ms, O: "1", H: "2", L: "0.5", C: "1.5", V: "1", Confirm: "1"}))}
			res, fault := r.run(t, m(0), m(3))
			f := wantFault(t, res, fault, domain.ReasonUpstreamPageStalled, 3)
			if r.ex.Hits() != 1 || !strings.Contains(f.Message, "不早于游标，无法继续翻页") {
				t.Errorf("停滞应立即失败: 命中 %d、消息 %s", r.ex.Hits(), f.Message)
			}
		})
	}
}

// 同键不同值：先到的保留，错误点名两个版本出自哪次尝试。两个版本在同一次尝试里时只点名一份正文。
func TestDownloadConflict(t *testing.T) {
	bar := func(ms int64, v string) stubBar {
		return stubBar{MS: ms, O: "1", H: "2", L: "0.5", C: "1.5", V: v, Confirm: "1"}
	}
	t.Run("跨页", func(t *testing.T) {
		r := newRig(t, false, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Body: []byte(pageOf(bar(m(2), "1.5"), bar(m(1), "1")))}
		r.ex.Script[2] = script{Body: []byte(pageOf(bar(m(2), "9"), bar(m(0), "1")))}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonDataConflict, 2)
		if f.Kind != domain.FaultInput || f.Location != fmt.Sprint(m(2)) || len(res.Bars) != 3 || res.Bars[2].Volume != fixed(t, "1.5") {
			t.Fatalf("冲突应归数据、位置是开盘毫秒、保留先到的一份: %+v %+v", f, res.Bars)
		}
		if !strings.Contains(f.Message, "上游数据冲突（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: 开盘 2025-01-01T00:02:00Z 的 K 线有两个版本，出自第 1、2 次尝试；不重试；原文见 /o/ds/raw/0001.body、/o/ds/raw/0002.body；两版的 o,h,l,c,vol 分别为 [1.00000000 2.00000000 0.50000000 1.50000000 1.50000000] 与 [1.00000000 2.00000000 0.50000000 1.50000000 9.00000000]") {
			t.Errorf("消息不符: %s", f.Message)
		}
	})
	t.Run("同页", func(t *testing.T) {
		r := newRig(t, false, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Body: []byte(pageOf(bar(m(2), "1.5"), bar(m(2), "9"), bar(m(1), "1"), bar(m(0), "1")))}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonDataConflict, 2)
		if !strings.Contains(f.Message, "出自同一次尝试（第 1 次）；不重试；原文见 /o/ds/raw/0001.body；") || strings.Contains(f.Message, "0001.body、") {
			t.Errorf("同页时应只点名一份正文: %s", f.Message)
		}
	})
}

// 31 天满页：149 次请求、44,640 根。假时钟下不慢。
func TestDownloadThirtyOneDays(t *testing.T) {
	const n = 44640
	r := newRig(t, false, series(m(0), n), DefaultLimits())
	start := time.Now()
	res, fault := r.run(t, m(0), m(n))
	if fault != nil {
		t.Fatalf("31 天应成功: %s", fault.Message)
	}
	if len(res.Bars) != n || res.Attempts != 149 || res.Pages != 149 || r.ex.Hits() != 149 {
		t.Errorf("应 149 次请求、44,640 根: %+v、命中 %d", res, r.ex.Hits())
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Errorf("31 天的下载过慢: %v", el)
	}
	// 前 148 页各取走 300 根，第 149 次请求的游标落在第 240 分钟，最后一页取到 from。
	if last := r.ex.Afters()[148]; last != fmt.Sprint(m(240)) {
		t.Errorf("第 149 次请求的 after 应是第 240 分钟: %s", last)
	}
	noBadRequests(t, r)
}
