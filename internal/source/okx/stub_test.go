package okx

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// ---- 忠实的交易所桩 ----

// stubBar 是桩里的一根 K 线。
type stubBar struct {
	ms            int64
	o, h, l, c, v string
	confirm       string
}

// lit 是这根 K 线在响应里的字面量。volCcy、volCcyQuote 取 9 位小数，只要求是字符串。
func (b stubBar) lit() string {
	return fmt.Sprintf(`["%d","%s","%s","%s","%s","%s","1.000000001","2.000000002","%s"]`,
		b.ms, b.o, b.h, b.l, b.c, b.v, b.confirm)
}

// series 生成 n 根升序的 K 线：每一列的值都随下标不同，任何两列对调都会报出来。
func series(start int64, n int) []stubBar {
	bars := make([]stubBar, n)
	for i := range bars {
		bars[i] = stubBar{ms: start + int64(i)*60000,
			o: fmt.Sprintf("%d.%02d", 100+i, i), h: fmt.Sprintf("%d.%02d", 101+i, i+1),
			l: fmt.Sprintf("%d.%02d", 99+i, i+2), c: fmt.Sprintf("%d.%02d", 100+i, i+3),
			v: fmt.Sprintf("%d.%08d", i+1, i), confirm: "1"}
	}
	return bars
}

// script 是按全局请求序号写好的固定应答，只用于传输层的故障。零值的 status 当作 200。
type script struct {
	status   int
	header   map[string]string
	body     []byte
	behavior string // ""、hang、hangBody、abort、shortBody
	// noDate 去掉服务器自动加的 Date 头，用来造「日期形态而没有 Date 头」的情形。
	noDate   bool
	partial  []byte // hangBody、shortBody 用的前缀
	declared int    // shortBody 声明的 Content-Length
}

// reqLog 是桩记下的一个请求：原始查询串、请求头里要在意的几项、假时钟读数、协议版本。
type reqLog struct {
	after, limit, encoding, cookie, auth string
	at                                   time.Time
	proto                                string
}

// exchange 是忠实的交易所：持有升序的全量数据，按 after 出页（严格更早、新的在前、至多一页），
// 与请求序号无关；并自己核对每个请求，不符合契约的记进 bad 并回 400，让错误的请求无法蒙混通过。
type exchange struct {
	clock  *clock.Fake
	bars   []stubBar
	script map[int]script
	// perm 是页内行的排列（下标），nil 为原序。
	perm    []int
	advance time.Duration

	mu    sync.Mutex
	reqs  []reqLog
	bad   []string
	hits  int
	other int // 打到别的路径的次数（重定向的金丝雀）
}

func (s *exchange) page(after int64, limit int) []stubBar {
	var out []stubBar
	for i := len(s.bars) - 1; i >= 0 && len(out) < limit; i-- {
		if s.bars[i].ms < after {
			out = append(out, s.bars[i])
		}
	}
	if s.perm != nil {
		orig := append([]stubBar(nil), out...)
		for i, p := range s.perm {
			if i < len(out) {
				out[i] = orig[p]
			}
		}
	}
	return out
}

func (s *exchange) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/canary" {
		s.mu.Lock()
		s.other++
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	s.hits++
	n := s.hits
	at := s.clock.Now()
	s.clock.Advance(s.advance)
	log := reqLog{at: at, proto: r.Proto}
	if r.Method != http.MethodGet || r.URL.Path != "/api/v5/market/history-candles" {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的方法或路径不对: %s %s", n, r.Method, r.URL.Path))
	}
	q := r.URL.Query()
	if len(q) != 4 || q.Get("instId") != Instrument || q.Get("bar") != "1m" || !allDigits(q.Get("limit")) || !allDigits(q.Get("after")) {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的查询不对: %s", n, r.URL.RawQuery))
	}
	log.after, log.limit = q.Get("after"), q.Get("limit")
	log.encoding, log.cookie, log.auth = r.Header.Get("Accept-Encoding"), r.Header.Get("Cookie"), r.Header.Get("Authorization")
	if log.encoding != "identity" || log.cookie != "" || log.auth != "" {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的头不对: Accept-Encoding=%q Cookie=%q Authorization=%q", n, log.encoding, log.cookie, log.auth))
	}
	s.reqs = append(s.reqs, log)
	sc, scripted := s.script[n]
	s.mu.Unlock()

	if scripted {
		for k, v := range sc.header {
			w.Header().Set(k, v)
		}
		if sc.noDate {
			w.Header()["Date"] = nil
		}
		status := sc.status
		if status == 0 {
			status = http.StatusOK
		}
		switch sc.behavior {
		case "hang":
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死
			}
			return
		case "abort":
			panic(http.ErrAbortHandler)
		case "hangBody", "shortBody":
			w.Header().Set("Content-Type", "application/json")
			if sc.behavior == "shortBody" {
				if sc.declared > 0 {
					w.Header().Set("Content-Length", strconv.Itoa(sc.declared))
				}
				w.WriteHeader(status)
				w.Write(sc.partial)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(status)
			w.Write(sc.partial)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(sc.body)
		return
	}
	rows := s.page(atoi(log.after), int(atoi(log.limit)))
	lits := make([]string, len(rows))
	for i, b := range rows {
		lits[i] = b.lit()
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"code":"0","msg":"","data":[%s]}`, strings.Join(lits, ","))
}

func (s *exchange) afters() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = r.after
	}
	return out
}

func (s *exchange) starts() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Time, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = r.at
	}
	return out
}

func atoi(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// ---- 测试台 ----

var baseTime = time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC)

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
	ex    *exchange
	clock *clock.Fake
	fs    *memFS
	lim   Limits
}

func newRig(t *testing.T, h2 bool, bars []stubBar, lim Limits) *rig {
	t.Helper()
	clock_ := clock.NewFake(baseTime)
	ex := &exchange{clock: clock_, bars: bars, script: map[int]script{}}
	srv := httptest.NewUnstartedServer(ex)
	if h2 {
		srv.EnableHTTP2 = true
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &rig{srv: srv, ex: ex, clock: clock_, fs: &memFS{}, lim: lim}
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
	return Download(in)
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
		if err := json.Unmarshal(r.fs.data[name], &out[i]); err != nil {
			t.Fatalf("meta %s 不是合法 JSON: %v", name, err)
		}
	}
	return out
}

func noBadRequests(t *testing.T, r *rig) {
	t.Helper()
	r.ex.mu.Lock()
	defer r.ex.mu.Unlock()
	if len(r.ex.bad) != 0 {
		t.Errorf("桩收到的请求不符合契约:\n%s", strings.Join(r.ex.bad, "\n"))
	}
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
