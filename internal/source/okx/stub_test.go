package okx

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	stub "example.com/quay/internal/teststub/okx"
	"example.com/quay/internal/wire"
)

// 协议桩在 internal/teststub/okx（命令层的测试也用它）。这里只放适配器测试自己的装备。
type (
	stubBar = stub.Bar
	script  = stub.Script
)

var (
	series   = stub.Series
	pageOf   = stub.PageOf
	baseTime = time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC)
)

// memFS 记录写出的证据文件。
type memFS struct {
	calls []string
	data  map[string][]byte
}

func (m *memFS) Mkdir(string) error { return nil }
func (m *memFS) Stat(string) (fs.FileInfo, error) {
	return nil, os.ErrNotExist
}
func (m *memFS) WriteFile(name string, data []byte) error {
	m.calls = append(m.calls, name)
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[name] = append([]byte(nil), data...)
	return nil
}
func (m *memFS) Remove(string) error    { return nil }
func (m *memFS) RemoveAll(string) error { return nil }

// rig 是一次下载的全部装备：TLS 桩、假时钟、记录证据的假文件系统、注入的限制值。
type rig struct {
	srv   *httptest.Server
	ex    *stub.Server
	clock *clock.Fake
	fs    *memFS
	lim   Limits
}

func newRig(t *testing.T, h2 bool, bars []stubBar, lim Limits) *rig {
	t.Helper()
	fake := clock.NewFake(baseTime)
	ex := stub.New(bars, fake)
	srv := httptest.NewUnstartedServer(ex)
	// TLS 交给桩：它能让之后的新连接换证书或拒绝握手。连接计数也交给桩。
	srv.Config.ConnState = ex.ConnState
	srv.TLS = ex.TLSConfig()
	if h2 {
		srv.EnableHTTP2 = true
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &rig{srv: srv, ex: ex, clock: fake, fs: &memFS{}, lim: lim}
}

func smallLimits() Limits {
	lim := DefaultLimits()
	lim.RequestTimeout = 400 * time.Millisecond
	return lim
}

// run 跑一次下载，返回结果或结构化错误。
func (r *rig) run(t *testing.T, fromMS, toMS int64) (*Result, *domain.Fault) {
	t.Helper()
	base, fault := ParseBaseURL(r.srv.URL)
	if fault != nil {
		t.Fatalf("桩的地址应合法: %v", fault)
	}
	pool := r.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	in := Input{Base: base, FromMS: fromMS, ToMS: toMS, Limits: r.lim, Client: wire.NewClient(pool, r.lim.RequestTimeout),
		Clock: r.clock, Evidence: wire.NewRecorder(r.fs, "/o/ds", r.clock), OutDir: "/o/ds"}
	res, fault := Download(in)
	// 连接不复用：每次尝试新建一条连接。没有这一条，标准库在复用连接上的悄悄重发会让桩比调用方多 1 次，
	// 桩里按新连接计数的故障脚本也会错位。
	if res.Attempts != r.ex.Conns() {
		t.Errorf("每次尝试应新建一条连接：尝试 %d 次、新建连接 %d 条", res.Attempts, r.ex.Conns())
	}
	return res, fault
}

// metas 读回全部证据的 meta，按序号排列。
func (r *rig) metas(t *testing.T) []wire.Meta {
	t.Helper()
	names := make([]string, 0, len(r.fs.data))
	for name := range r.fs.data {
		if strings.HasSuffix(name, ".meta.json") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := make([]wire.Meta, len(names))
	for i, name := range names {
		if err := jsonUnmarshal(r.fs.data[name], &out[i]); err != nil {
			t.Fatalf("meta %s 不是合法 JSON: %v", name, err)
		}
	}
	return out
}

func noBadRequests(t *testing.T, r *rig) {
	t.Helper()
	if bad := r.ex.Bad(); len(bad) != 0 {
		t.Errorf("桩收到的请求不符合契约:\n%s", strings.Join(bad, "\n"))
	}
}

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }
