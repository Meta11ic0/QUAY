package okx

// 预算耗尽之后才干净收尾的正文（确定性用例）。
//
// 标准库在超时后先发 TLS 关闭通知再关连接；对端若在这个空当里送来了结尾，读正文不报错——只看读的错误值会把一次超时
// 当成「正文已收齐」。真实网络里这是偶发的竞态（多路并行下约四百分之一，只在 HTTP/1.1 上出现），用例里不靠碰运气：
// 不碰网络，经 Client 的 Transport 接缝直接造出这种尝试。
import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/quay/internal/domain"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/wire"
)

// lateBody 是「结尾在预算耗尽之后才到」的正文：先给出已有的字节，然后等到请求的预算耗尽，再以没有错误的 EOF 收尾。
type lateBody struct {
	ctx    context.Context
	prefix []byte
	sent   bool
}

func (b *lateBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, b.prefix), nil
	}
	<-b.ctx.Done()
	return 0, io.EOF
}

func (b *lateBody) Close() error { return nil }

// lateTransport 交出的响应：第一次尝试的正文在预算耗尽后才干净收尾，其后是完整的一页。
type lateTransport struct {
	late, good []byte
	mu         sync.Mutex
	n          int
}

func (t *lateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.n++
	first := t.n == 1
	t.mu.Unlock()
	res := &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Request: req}
	if first {
		res.Body, res.ContentLength = &lateBody{ctx: req.Context(), prefix: t.late}, -1
		return res, nil
	}
	res.Body, res.ContentLength = io.NopCloser(bytes.NewReader(t.good)), int64(len(t.good))
	return res, nil
}

func (t *lateTransport) calls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

func TestDownloadLateCleanEOFIsTimeout(t *testing.T) {
	good := []byte(pageOf(series(m(0), 3)...))
	cases := []struct {
		name string
		late []byte
	}{
		{"收尾时仍是残缺的前缀", []byte(`{"code":"0","data":[`)},
		{"收尾时正文已完整", good},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lim := smallLimits()
			tr := &lateTransport{late: c.late, good: good}
			client := wire.NewClient(nil, lim.RequestTimeout)
			client.Transport = tr
			base, fault := ParseBaseURL("https://127.0.0.1:1") // 只是占位：Transport 已被替换，不发请求
			if fault != nil {
				t.Fatalf("基址应合法: %v", fault)
			}
			clk := clock.NewFake(baseTime)
			fs := &memFS{}
			in := Input{Base: base, FromMS: m(0), ToMS: m(3), Limits: lim, Client: client,
				Clock: clk, Evidence: wire.NewRecorder(fs, "/o/ds", clk), OutDir: "/o/ds"}
			res, fault := Download(in)
			if fault != nil || res.Attempts != 2 || res.Retries != 1 || len(res.Bars) != 3 {
				t.Fatalf("读没报错而预算已耗尽的那一次应按读正文超时重试，第二次成功: 尝试 %d、重试 %d、%d 根、%v",
					res.Attempts, res.Retries, len(res.Bars), fault)
			}
			if slept := clk.Slept(); len(slept) != 1 || slept[0] != time.Second {
				t.Errorf("重试前应恰睡 1 秒: %v", slept)
			}
			r := &rig{fs: fs}
			first := r.metas(t)[0]
			if tr.calls() != 2 || first.Status != 200 || first.Error != "context deadline exceeded" || first.BodyComplete ||
				first.BodyBytes != int64(len(c.late)) {
				t.Errorf("第一次尝试的证据应记超时、正文不完整: 发出 %d 次、%+v", tr.calls(), first)
			}
		})
	}
}

// lateFullBody 是「读满上限加一字节、而预算同时耗尽」的正文：等到预算耗尽才把上限加一字节一次给出，再以没有错误的 EOF 收尾。
type lateFullBody struct {
	ctx  context.Context
	data []byte
	sent bool
}

func (b *lateFullBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, io.EOF
	}
	b.sent = true
	<-b.ctx.Done()
	return copy(p, b.data), nil
}

func (b *lateFullBody) Close() error { return nil }

type fullTransport struct{ data []byte }

func (t *fullTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res := &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Request: req, ContentLength: -1}
	res.Body = &lateFullBody{ctx: req.Context(), data: t.data}
	return res, nil
}

// 上限在前（v4.2 冻结的顺序）：累计上限被触及时，即使预算同时耗尽，也由上限判定——upstream_budget_exceeded，
// 不重试，恰 1 次尝试；不能因为「读没报错而预算已耗尽」就改报超时去重试。
func TestDownloadLimitHitBeforeExpiredBudget(t *testing.T) {
	lim := smallLimits()
	lim.MaxTotalBytes = 64
	client := wire.NewClient(nil, lim.RequestTimeout)
	client.Transport = &fullTransport{data: []byte(`{"code":"0","data":[],"pad":"` + strings.Repeat("x", 100) + `"}`)}
	base, fault := ParseBaseURL("https://127.0.0.1:1")
	if fault != nil {
		t.Fatalf("基址应合法: %v", fault)
	}
	clk := clock.NewFake(baseTime)
	fs := &memFS{}
	res, fault := Download(Input{Base: base, FromMS: m(0), ToMS: m(3), Limits: lim, Client: client,
		Clock: clk, Evidence: wire.NewRecorder(fs, "/o/ds", clk), OutDir: "/o/ds"})
	if fault == nil || fault.Reason != domain.ReasonUpstreamBudgetExceeded || res.Attempts != 1 || len(clk.Slept()) != 0 {
		t.Fatalf("上限被触及时应由上限判定、不重试: %+v %v", res, fault)
	}
	first := (&rig{fs: fs}).metas(t)[0]
	if first.Error != "" || first.BodyComplete || first.BodyBytes != 65 {
		t.Errorf("证据应记「读满上限加一字节、不完整」而没有超时说明: %+v", first)
	}
}
