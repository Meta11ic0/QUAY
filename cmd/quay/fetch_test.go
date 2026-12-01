package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/source/okx"
	stub "example.com/quay/internal/teststub/okx"
	"example.com/quay/internal/wire"
)

// ---- fetch 在进程内的测试装备（K 系列共用）----
//
// 流程经真正的 runFetchWith 与 fetchFailure：输出目录建在临时目录里，用真实文件系统；
// 只把网络换成 TLS 协议桩（HTTP/2，与 OKX 线上一致）、时钟换成假时钟、根证书池换成桩的证书。

// fUpdate 重写 testdata/fetch 下的黄金文件。定稿取自实际输出，经产品席逐条过目后才提交。
var fUpdate = flag.Bool("fetch-update", false, "重写 testdata/fetch 下的黄金文件")

// fNow 是假时钟的起点：窗口之后的某个时刻，保证 --to 不晚于当前时刻。
var fNow = time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

type fenv struct {
	ex    *stub.Server
	srv   *httptest.Server
	clock *clock.Fake
	lim   okx.Limits
	// root 是输出目录的父目录；每次运行在它下面新建 ds。
	root string
	pool *x509.CertPool
	spy  *fspy
}

func newFenv(t *testing.T, bars []stub.Bar, lim okx.Limits) *fenv {
	t.Helper()
	fake := clock.NewFake(fNow)
	ex := stub.New(bars, fake)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", fNow.Format(http.TimeFormat))
		ex.ServeHTTP(w, r)
	}))
	srv.Config.ConnState = ex.ConnState
	srv.TLS = ex.TLSConfig()
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return &fenv{ex: ex, srv: srv, clock: fake, lim: lim, root: t.TempDir(), pool: pool, spy: &fspy{FS: outdir.OSFS{}}}
}

// flim 给出一份带短超时的默认限制值；超时取整秒，消息里写的是整秒。
func flim() okx.Limits {
	lim := okx.DefaultLimits()
	lim.RequestTimeout = time.Second
	return lim
}

// fbar 是第 i 分钟的一根正常 K 线：每一列的取值都随 i 不同，任何两列对调都会报出来。
func fbar(i int) stub.Bar {
	return stub.Bar{MS: at(i),
		O: fmt.Sprintf("%d.%02d", 100+i, i), H: fmt.Sprintf("%d.%02d", 101+i, i+1),
		L: fmt.Sprintf("%d.%02d", 99+i, i+2), C: fmt.Sprintf("%d.%02d", 100+i, i+3),
		V: fmt.Sprintf("%d.%08d", i+1, i), Confirm: "1"}
}

// fbarsFrom 生成第 from 分钟起 n 根升序 K 线。
func fbarsFrom(from, n int) []stub.Bar {
	bars := make([]stub.Bar, n)
	for i := range bars {
		bars[i] = fbar(from + i)
	}
	return bars
}

// fdup 是同一根 K 线的又一份，取值相同。
func fdup(i int) stub.Bar { return fbar(i) }

// funconfirmed 是同一分钟、取值不同、尚未确认的一行。
func funconfirmed(i int) stub.Bar {
	b := fbar(i)
	b.O, b.H, b.L, b.C, b.V, b.Confirm = "55.5", "56.5", "54.5", "55.6", "7.7", "0"
	return b
}

// fpage 按「新的在前」拼一页正常的响应。
func fpage(rows ...stub.Bar) []byte { return []byte(stub.PageOf(rows...)) }

// fpageLit 用逐行的字面量拼一页，用来造坏行。
func fpageLit(lits ...string) []byte {
	return []byte(`{"code":"0","msg":"","data":[` + strings.Join(lits, ",") + `]}`)
}

// fempty 是一页空响应。
var fempty = []byte(`{"code":"0","msg":"","data":[]}`)

// fd 把毫秒数写成时长。
func fd(ms int) time.Duration { return time.Duration(ms) * time.Millisecond }

// fresult 是一次运行的对外结果：stdout、stderr、退出码，以及 runFetchWith 返回的错误与它的输入。
type fresult struct {
	stdout, stderr string
	code           int
	err            error
	in             fetchInput
}

// run 跑一次 fetch，窗口是第 from 分钟到第 to 分钟。tweak 可以改输入（基址、根证书池、接缝、超时等）。
func (f *fenv) run(t *testing.T, from, to int, tweak func(*fetchInput)) fresult {
	t.Helper()
	// 基址默认指向桩：进程内的测试一律不访问外网。要测「省略 --base-url」须显式把 baseRaw 置空并接上接缝。
	in := fetchInput{out: filepath.Join(f.root, "ds"), fromMS: at(from), toMS: at(to), baseRaw: f.srv.URL,
		limits: f.lim, fs: f.spy, clock: f.clock, roots: f.pool}
	if tweak != nil {
		tweak(&in)
	}
	return fexec(t, in)
}

func fexec(t *testing.T, in fetchInput) fresult {
	t.Helper()
	var ob, eb bytes.Buffer
	line, err := runFetchWith(in)
	if err != nil {
		fetchFailure(&eb, err)
		return fresult{stderr: eb.String(), code: domain.ExitCodeOf(err), err: err, in: in}
	}
	fmt.Fprintln(&ob, line)
	return fresult{stdout: ob.String(), code: 0, err: err, in: in}
}

// lines 把输出按行拆开（末尾的换行不算一行）。
func flines(text string) []string {
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// fspy 记录文件操作，并可让指定的操作失败；失败的操作不落盘，与真实的写入失败一样。
type fspy struct {
	outdir.FS
	mu         sync.Mutex
	calls      []string
	failWrite  func(name string) error
	failMkdir  func(name string) error
	failRemove error
}

func (s *fspy) log(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

// writes 是成功落盘的写入，按先后顺序，只留相对输出目录的名字。
func (s *fspy) writes(out string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, c := range s.calls {
		if strings.HasPrefix(c, "write ") {
			names = append(names, strings.TrimPrefix(strings.TrimPrefix(c, "write "), out+"/"))
		}
	}
	return names
}

// snapshot 是至今的全部操作记录，按先后顺序。
func (s *fspy) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func (s *fspy) Mkdir(name string) error {
	if s.failMkdir != nil {
		if err := s.failMkdir(name); err != nil {
			s.log("mkdir-fail " + name)
			return err
		}
	}
	s.log("mkdir " + name)
	return s.FS.Mkdir(name)
}

func (s *fspy) WriteFile(name string, data []byte) error {
	if s.failWrite != nil {
		if err := s.failWrite(name); err != nil {
			s.log("write-fail " + name)
			return err
		}
	}
	s.log("write " + name)
	return s.FS.WriteFile(name, data)
}

func (s *fspy) Remove(name string) error {
	if s.failRemove != nil {
		s.log("remove-fail " + name)
		return s.failRemove
	}
	s.log("remove " + name)
	return s.FS.Remove(name)
}

// fenospc 是一次真实的写入失败的样子：写入器先写临时文件，inode 用尽时系统错误是「open <路径>.tmp: no space left on device」
// （数据块用尽时是「write <路径>.tmp: …」，writeFault 也认）。
func fenospc(name string) error {
	return &os.PathError{Op: "open", Path: name + ".tmp", Err: syscall.ENOSPC}
}

// fbasename 让名字的末段等于 name 的那次写入失败。
func fbasename(name string) func(string) error {
	return func(target string) error {
		if filepath.Base(target) == name {
			return fenospc(target)
		}
		return nil
	}
}

// fbasename2 让名字的末段是 a 或 b 的那次写入失败。
func fbasename2(a, b string) func(string) error {
	return func(target string) error {
		if base := filepath.Base(target); base == a || base == b {
			return fenospc(target)
		}
		return nil
	}
}

// fnames 列出目录里的一层名字，升序。
func fnames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(ents))
	for i, e := range ents {
		out[i] = e.Name()
	}
	sort.Strings(out)
	return out
}

// fsize 是目录下全部文件的字节数合计。
func fsize(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func fmustRead(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fexists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// fsha256 是字节的 SHA-256。
func fsha256(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// ---- K01：黄金锚 ----
//
// fetch 的产出经 validate 与 backtest：两份重复（页内、跨页各一）加一份未确认，两个计数是 3 与 1；
// 各数两两不同（bars=7 requests=5 retries=2 duplicates_ignored=3 unconfirmed_skipped=1）。期望是手写的。
func TestFetchGoldenAnchor(t *testing.T) {
	lim := flim()
	lim.PageLimit = 4
	f := newFenv(t, nil, lim)
	f.ex.Script[1] = stub.Script{Status: http.StatusInternalServerError, Body: []byte(`{}`)}
	f.ex.Script[2] = stub.Script{Body: fpage(fbar(6), fbar(5), fbar(4), fdup(4))}
	f.ex.Script[3] = stub.Script{Body: fpage(fbar(4), fbar(3), fbar(2))}
	f.ex.Script[4] = stub.Script{Status: http.StatusBadGateway, Body: []byte(`{}`)}
	f.ex.Script[5] = stub.Script{Body: fpage(fbar(1), fbar(0), fdup(1), funconfirmed(0))}
	r := f.run(t, 0, 7, nil)
	out := r.in.out
	if r.err != nil {
		t.Fatalf("应成功: %s", r.stderr)
	}
	if want := "fetched out=" + out + " source=okx-rest market=SPOT instrument=BTC-USDT from=2025-01-01T00:00:00Z to=2025-01-01T00:07:00Z bars=7 requests=5 retries=2 duplicates_ignored=3 unconfirmed_skipped=1\n"; r.stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", r.stdout, want)
	}
	// 游标：首个 after 是 to，其后是上一页全部行（含重复）的最小开盘；第 5 次重发第 3 页。
	if got := f.ex.Afters(); fmt.Sprint(got) != fmt.Sprint([]string{"1735690020000", "1735690020000", "1735689840000", "1735689720000", "1735689720000"}) {
		t.Errorf("请求的 after 序列不符: %v", got)
	}
	if slept := f.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint([]time.Duration{time.Second, 250 * time.Millisecond, 250 * time.Millisecond, time.Second}) {
		t.Errorf("睡眠应是重试的 1 秒、两次翻页各 250 毫秒、第 3 页重试的 1 秒（退避按页从 1 秒起）: %v", slept)
	}
	if names := fnames(t, out); fmt.Sprint(names) != fmt.Sprint([]string{"bars.csv", "dataset.json", "raw"}) {
		t.Errorf("成功目录名集不符: %v", names)
	}

	// bars.csv：七根，三列时间，received_at 留空，数值 8 位小数。
	var wantBars strings.Builder
	wantBars.WriteString("open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume\n")
	for i := 0; i < 7; i++ {
		fmt.Fprintf(&wantBars, "%d,%d,%d,,%d.%02d000000,%d.%02d000000,%d.%02d000000,%d.%02d000000,%d.%08d\n",
			at(i), at(i+1), at(i+1), 100+i, i, 101+i, i+1, 99+i, i+2, 100+i, i+3, i+1, i)
	}
	if got := fmustRead(t, filepath.Join(out, "bars.csv")); got != wantBars.String() {
		t.Errorf("bars.csv 不符:\n got %q\nwant %q", got, wantBars.String())
	}
	wantJSON := fmt.Sprintf(`{
  "schema_version": 1,
  "source": "okx-rest",
  "market": "SPOT",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bar_ms": 60000,
  "from_ms": %d,
  "to_ms": %d,
  "row_count": 7,
  "time_mode": "historical-close",
  "gap_policy": "dense",
  "missing_count": 0,
  "duplicates_ignored": 3,
  "unconfirmed_skipped": 1,
  "bars_sha256": "%s"
}
`, at(0), at(7), fsha256([]byte(wantBars.String())))
	if got := fmustRead(t, filepath.Join(out, "dataset.json")); got != wantJSON {
		t.Errorf("dataset.json 不符:\n got %s\nwant %s", got, wantJSON)
	}

	// 往返：validate 与 backtest 直接读 fetch 的产出。
	var ob, eb bytes.Buffer
	if code := runValidate(&ob, &eb, []string{"--dataset", out}); code != 0 || ob.String() != "ok rows=7 missing=0 source=okx-rest\n" || eb.Len() != 0 {
		t.Fatalf("validate 读 fetch 的产出: code=%d out=%q err=%q", code, ob.String(), eb.String())
	}
	w := newWS(t)
	empty := w.write(t, "empty.csv", signalHeader)
	run := filepath.Join(f.root, "run")
	stdout, stderr, code := runBT(t, "--dataset", out, "--config", goldenSignalsSettings, "--signals", empty, "--out", run)
	if code != 0 || stderr != "" {
		t.Fatalf("backtest 读 fetch 的产出: code=%d err=%q", code, stderr)
	}
	if want := "ok out=" + run + " mode=signals bars=7 signals=0 fills=0 final_equity=1000.00000000\n"; stdout != want {
		t.Fatalf("backtest stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	var equity strings.Builder
	equity.WriteString(equityHeader)
	for i := 0; i < 7; i++ {
		fmt.Fprintf(&equity, "%d,%d,%d.%02d000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(i), at(i+1), 100+i, i+3)
	}
	wantFiles(t, run, map[string]string{"signals.csv": signalsHeader, "orders.csv": ordersHeader, "fills.csv": fillsHeader, "equity.csv": equity.String()})
}

// ---- K02：成功路径的形态 ----
//
// 成功目录名集恰为 bars.csv、dataset.json、raw；证据每次尝试一对文件（没有正文的除外），序号连续；
// 省略 --base-url 时的默认基址是字面值；请求只带契约里的头，连接不复用。
func TestFetchSuccessShape(t *testing.T) {
	lim := flim()
	lim.PageLimit = 4
	f := newFenv(t, fbarsFrom(0, 12), lim)
	r := f.run(t, 0, 12, nil)
	out := r.in.out
	if r.err != nil {
		t.Fatalf("应成功: %s", r.stderr)
	}
	if want := "fetched out=" + out + " source=okx-rest market=SPOT instrument=BTC-USDT from=2025-01-01T00:00:00Z to=2025-01-01T00:12:00Z bars=12 requests=3 retries=0 duplicates_ignored=0 unconfirmed_skipped=0\n"; r.stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", r.stdout, want)
	}
	// 首个 after 是 to，其后是上一页全部行的最小开盘；第 3 页到达 --from 之后不再发请求。
	if got := f.ex.Afters(); fmt.Sprint(got) != fmt.Sprint([]string{"1735690320000", "1735690080000", "1735689840000"}) {
		t.Errorf("after 序列不符: %v", got)
	}
	if f.ex.Hits() != 3 || f.ex.Conns() != 3 || len(f.ex.Bad()) != 0 || f.ex.Other() != 0 {
		t.Errorf("应 3 次请求、3 条新连接、没有不合契约的请求: 命中 %d、连接 %d、%v", f.ex.Hits(), f.ex.Conns(), f.ex.Bad())
	}
	if slept := f.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint([]time.Duration{250 * time.Millisecond, 250 * time.Millisecond}) {
		t.Errorf("首个请求前不睡，其后每次尝试前补足 250 毫秒: %v", slept)
	}
	var wantRaw []string
	for i := 1; i <= 3; i++ {
		wantRaw = append(wantRaw, fmt.Sprintf("%04d.body", i), fmt.Sprintf("%04d.meta.json", i))
	}
	if names := fnames(t, filepath.Join(out, "raw")); fmt.Sprint(names) != fmt.Sprint(wantRaw) {
		t.Errorf("证据应每次尝试一对、序号连续: %v", names)
	}
	// 写出的先后：证据的正文与 meta 交替，bars.csv 在前，dataset.json 最后（唯一的成功判据）。
	var wantWrites []string
	for i := 1; i <= 3; i++ {
		wantWrites = append(wantWrites, fmt.Sprintf("raw/%04d.body", i), fmt.Sprintf("raw/%04d.meta.json", i))
	}
	wantWrites = append(wantWrites, "bars.csv", "dataset.json")
	if got := f.spy.writes(out); fmt.Sprint(got) != fmt.Sprint(wantWrites) {
		t.Errorf("写出的顺序不符: %v", got)
	}

	// 省略 --base-url：默认基址是字面值，拼接时没有双斜杠。接缝只截获输入，不发请求。
	seen := ""
	f2 := newFenv(t, nil, flim())
	f2.run(t, 0, 3, func(in *fetchInput) {
		in.baseRaw = ""
		in.download = func(di okx.Input) (*okx.Result, *domain.Fault) {
			seen = okx.RequestURL(di.Base, di.ToMS, di.Limits.PageLimit)
			return &okx.Result{}, nil
		}
	})
	if want := "https://openapi.okx.com/api/v5/market/history-candles?instId=BTC-USDT&bar=1m&limit=300&after=1735689780000"; seen != want {
		t.Errorf("默认基址的请求地址不符:\n got %q\nwant %q", seen, want)
	}
}

// ---- K08：证据的整文件 ----
//
// meta 的键集、键序与各项写法是定稿的八项（RECORD「S4-3 实施」的黄金样例）。这里只用字面期望，
// 时刻取自假时钟，字节数与指纹取自手写的正文。桩不自动加 Date 头。
func TestFetchEvidence(t *testing.T) {
	lim := flim()
	lim.PageLimit = 3
	f := newFenv(t, nil, lim)
	pages := [][]byte{fpage(fbar(5), fbar(4), fbar(3)), fpage(fbar(2), fbar(1), fbar(0))}
	f.ex.Script[1] = stub.Script{NoDate: true, Body: pages[0]}
	f.ex.Script[2] = stub.Script{NoDate: true, Body: pages[1]}
	r := f.run(t, 0, 6, nil)
	if r.err != nil {
		t.Fatalf("应成功: %s", r.stderr)
	}
	raw := filepath.Join(r.in.out, "raw")
	afters := []string{"1735689960000", "1735689780000"}
	sent := []string{"2025-01-01T12:00:00.000Z", "2025-01-01T12:00:00.250Z"}
	const metaTmpl = `{
  "schema_version": 1,
  "sequence": %d,
  "page": %d,
  "attempt": 1,
  "method": "GET",
  "url": "<stub>/api/v5/market/history-candles?instId=BTC-USDT&bar=1m&limit=3&after=%s",
  "sent_at": "%s",
  "received_at": "%s",
  "proto": "HTTP/2.0",
  "status": 200,
  "headers": [
    [
      "content-length",
      "%d"
    ],
    [
      "content-type",
      "application/json"
    ]
  ],
  "headers_truncated": false,
  "body_bytes": %d,
  "body_sha256": "%s",
  "body_complete": true,
  "error": ""
}
`
	for i, page := range pages {
		want := fmt.Sprintf(metaTmpl, i+1, i+1, afters[i], sent[i], sent[i], len(page), len(page), fsha256(page))
		want = strings.ReplaceAll(want, "<stub>", f.srv.URL)
		if got := fmustRead(t, filepath.Join(raw, fmt.Sprintf("%04d.meta.json", i+1))); got != want {
			t.Errorf("第 %d 份 meta 不符:\n got %s\nwant %s", i+1, got, want)
		}
		if got := fmustRead(t, filepath.Join(raw, fmt.Sprintf("%04d.body", i+1))); got != string(page) {
			t.Errorf("第 %d 份正文应是收到的字节", i+1)
		}
	}
}

// ---- K09：可重复 ----
//
// 固定桩端点、响应和时钟，两次运行的整个输出目录逐字节相同。
func TestFetchRepeatable(t *testing.T) {
	runTwice := func(t *testing.T, attempts int, script map[int]stub.Script) (fresult, fresult) {
		t.Helper()
		lim := flim()
		lim.PageLimit = 2
		f := newFenv(t, fbarsFrom(0, 10), lim)
		for n, sc := range script {
			f.ex.Script[n] = sc
			f.ex.Script[n+attempts] = sc
		}
		var res []fresult
		for i := 0; i < 2; i++ {
			r := f.run(t, 0, 10, func(in *fetchInput) {
				in.out = filepath.Join(f.root, fmt.Sprintf("ds%d", i))
				in.clock = clock.NewFake(fNow)
			})
			if r.err != nil {
				t.Fatalf("第 %d 次应成功: %s", i+1, r.stderr)
			}
			res = append(res, r)
		}
		return res[0], res[1]
	}
	same := func(t *testing.T, a, b fresult) {
		t.Helper()
		readTree := func(root string) map[string]string {
			files := make(map[string]string)
			err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					files[name] = fmustRead(t, filepath.Join(root, name))
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			return files
		}
		left, right := readTree(a.in.out), readTree(b.in.out)
		if len(left) != len(right) || len(left) <= 2 {
			t.Fatalf("两次运行都应生成数据集和证据: 文件数 %d、%d", len(left), len(right))
		}
		for name, content := range left {
			if got, ok := right[name]; !ok || got != content {
				t.Errorf("两次运行的 %s 应逐字节相同", name)
			}
		}
	}
	strip := func(s string) string {
		i, j := strings.Index(s, "out="), strings.Index(s, " source=")
		return s[:i+len("out=")] + "<out>" + s[j:]
	}

	t.Run("干净窗口", func(t *testing.T) {
		a, b := runTwice(t, 5, nil)
		same(t, a, b)
		if strip(a.stdout) != strip(b.stdout) {
			t.Errorf("两行 stdout 除 out= 外应相同:\n%q\n%q", a.stdout, b.stdout)
		}
	})
	t.Run("发生重试", func(t *testing.T) {
		// 五页八次尝试：第 1 页 429 后成功，第 2 页 502、断连后成功。
		script := map[int]stub.Script{
			1: {Status: http.StatusTooManyRequests, Body: []byte(`{}`)},
			3: {Status: http.StatusBadGateway, Body: []byte(`{}`)},
			4: {Behavior: "abort"},
		}
		a, b := runTwice(t, 8, script)
		same(t, a, b)
		if strip(a.stdout) != strip(b.stdout) || !strings.Contains(a.stdout, " requests=8 retries=3 ") {
			t.Errorf("发生重试时 requests 与 retries 应如实记录、两次相同:\n%q\n%q", a.stdout, b.stdout)
		}
	})
}

func TestFetchEpochTailGap(t *testing.T) {
	bar := fbar(0)
	bar.MS = 0
	f := newFenv(t, []stub.Bar{bar}, flim())
	r := f.run(t, 0, 2, func(in *fetchInput) {
		in.fromMS, in.toMS = 0, 120000
	})
	var failure domain.FailureDoc
	if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(r.in.out, "failure.json"))), &failure); err != nil {
		t.Fatal(err)
	}
	if r.code != 2 || failure.Reason != domain.ReasonDataGap || failure.Location != "60000" ||
		!strings.Contains(failure.Message, "实得 1 根，缺 1 根（尾段）") ||
		!strings.Contains(r.stderr, "--to 改到不晚于 1970-01-01T00:01:00Z") {
		t.Fatalf("首根有效、尾段缺一分钟: code=%d, failure=%+v, stderr=%s", r.code, failure, r.stderr)
	}
}

func TestFetchWriteFaultTempFile(t *testing.T) {
	run := fetchRun{in: fetchInput{out: t.TempDir()}}
	path := filepath.Join(run.in.out, "bars.csv")
	for _, form := range []string{"write " + path + ".tmp", "rename " + path + ".tmp " + path} {
		original := domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, path,
			"写入 bars.csv 失败: %s: no space left on device", form)
		var fault *domain.Fault
		if err := run.writeFault(original); !errors.As(err, &fault) || fault.Location != "bars.csv" ||
			!strings.HasSuffix(fault.Message, "写入 "+path+" 失败: no space left on device") {
			t.Errorf("应保留目标文件和最内层错误: %v", err)
		}
	}
}

// ---- K12：failure.json 的标识 ----
//
// schema_version、command、source、exit_code 与进程退出码一致；message 与 stderr 第 1 行逐字相同（去掉前缀）。
// 其余各例在 K03 的公共断言里核对。
func TestFetchFailureJSONIdentity(t *testing.T) {
	f := newFenv(t, fbarsFrom(0, 3), flim())
	f.ex.Script[1] = stub.Script{Status: http.StatusForbidden, Body: []byte(`{}`)}
	r := f.run(t, 0, 3, nil)
	if r.code != 3 {
		t.Fatalf("应退 3: %s", r.stderr)
	}
	var doc domain.FailureDoc
	if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(r.in.out, "failure.json"))), &doc); err != nil {
		t.Fatal(err)
	}
	lines := flines(r.stderr)
	if doc.SchemaVersion != domain.FailureSchemaVersion || doc.Command != "fetch" || doc.Source != dataset.SourceOKXRest || doc.ExitCode != r.code ||
		doc.Location != "request 1" || doc.Reason != domain.ReasonUpstreamHTTP || len(lines) != 3 ||
		doc.Message != strings.TrimPrefix(lines[0], "quay fetch: ") {
		t.Errorf("failure.json 的标识不符: %+v\nstderr %q", doc, r.stderr)
	}
	// 同一个错误值再序列化一次，与目录里的文件逐字节相同。
	var fault *domain.Fault
	if !errors.As(r.err, &fault) {
		t.Fatalf("应返回 *domain.Fault，得到 %T", r.err)
	}
	again, err := domain.FailureJSON(fault, "fetch", dataset.SourceOKXRest, domain.ExitCodeOf(r.err))
	if err != nil || string(again) != fmustRead(t, filepath.Join(r.in.out, "failure.json")) {
		t.Errorf("failure.json 应等于 FailureJSON 对同一个错误值的输出: %v", err)
	}
}

// ---- K14：help 的字面 ----

func TestFetchHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runFetch(&out, &errb, []string{"--help"}); code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, errb.String())
	}
	path := filepath.Join(fGoldenDir, "help.txt")
	if *fUpdate {
		if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := out.String(), fmustRead(t, path); got != want {
		t.Errorf("fetch --help 与 testdata/fetch/help.txt 不符:\n got:\n%s\nwant:\n%s", got, want)
	}
}

// ---- G04d：fetch 路径（命令层、适配器与 wire）不出现旧的错误类型名 ----

func TestFetchNoLegacyErrorTypes(t *testing.T) {
	for _, dir := range []string{".", filepath.Join("..", "..", "internal", "source", "okx"), filepath.Join("..", "..", "internal", "wire")} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			for _, legacy := range []string{"InputError", "IOError"} {
				if regexp.MustCompile(`` + legacy + ``).Match(raw) {
					t.Errorf("%s/%s 出现 %s：fetch 路径的每个失败出口都应是 *domain.Fault", dir, name, legacy)
				}
			}
		}
	}
}

// ---- 黄金文件 ----

const fGoldenDir = "../../testdata/fetch"

var (
	// fPointerRe 抓住证据指向及其后的路径（可能用顿号并列两份正文）。
	fPointerRe  = regexp.MustCompile(`(?:原文见|记录见|已收到的部分见|全部响应见) ([^；\n]+)`)
	fRawStatsRe = regexp.MustCompile(`raw/ 共 (\d+) 次请求、(\d+) 字节，已取得 (\d+) 根`)
)

// fRecord 把一次失败的输出变成黄金文件里的一段：三行 stderr，加上整份 failure.json（有的话）。
// 输出目录的绝对路径换成 <out>。
func fRecord(t *testing.T, name string, r fresult) string {
	t.Helper()
	if r.code == 0 {
		t.Fatalf("%s：期望失败，却成功了", name)
	}
	text := strings.ReplaceAll(r.stderr, r.in.out, "<out>")
	var b strings.Builder
	fmt.Fprintf(&b, "=== %s\n%s", name, text)
	if fp := filepath.Join(r.in.out, "failure.json"); fexists(fp) {
		fmt.Fprintf(&b, "--- failure.json\n%s", strings.ReplaceAll(fmustRead(t, fp), r.in.out, "<out>"))
	}
	return b.String()
}

// fCompareGolden 把一段段的实际输出与黄金文件比对；带 -fetch-update 时改写文件。
func fCompareGolden(t *testing.T, file string, records []string) {
	t.Helper()
	path := filepath.Join(fGoldenDir, file)
	got := strings.Join(records, "")
	if *fUpdate {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("已重写 %s", path)
		return
	}
	want := fmustRead(t, path)
	if got == want {
		return
	}
	// 逐段比较，报出第一段不同的名字与两边的原文。
	split := func(s string) map[string]string {
		out := map[string]string{}
		for _, part := range strings.Split(s, "=== ") {
			if i := strings.Index(part, "\n"); i > 0 {
				out[part[:i]] = part[i+1:]
			}
		}
		return out
	}
	gm, wm := split(got), split(want)
	for name, w := range wm {
		g, ok := gm[name]
		if !ok {
			t.Errorf("%s：黄金文件里有，实际输出里没有", name)
			continue
		}
		if g != w {
			t.Errorf("%s：与黄金文件不符。\n 实际:\n%s 黄金:\n%s", name, g, w)
		}
	}
	for name := range gm {
		if _, ok := wm[name]; !ok {
			t.Errorf("%s：实际输出里有，黄金文件里没有", name)
		}
	}
}

// fParseStats 取第 2 行里的请求数、字节数与根数。
func fParseStats(t *testing.T, line2 string) (n, x, m int) {
	t.Helper()
	mm := fRawStatsRe.FindStringSubmatch(line2)
	if mm == nil {
		t.Fatalf("第 2 行应写 raw/ 的请求数、字节数与根数: %q", line2)
	}
	var err error
	if n, err = strconv.Atoi(mm[1]); err != nil {
		t.Fatal(err)
	}
	if x, err = strconv.Atoi(mm[2]); err != nil {
		t.Fatal(err)
	}
	m, _ = strconv.Atoi(mm[3])
	return n, x, m
}

// fbarSeries 生成第 from 分钟起 n 根升序 K 线，中间跳过 skip 里的分钟。
func fbarSeries(from, n int, skip ...int) []stub.Bar {
	var bars []stub.Bar
	for i := from; i < from+n; i++ {
		dropped := false
		for _, s := range skip {
			dropped = dropped || s == i
		}
		if !dropped {
			bars = append(bars, fbar(i))
		}
	}
	return bars
}

// ---- E11：retries=1 的 stdout 字面 ----
//
// 一页，第 1 次 502、第 2 次成功：重试是 stdout 上唯一可见的地方，须有恰为 1 的用例；各数两两不同。
func TestFetchStdoutOneRetry(t *testing.T) {
	lim := flim()
	lim.PageLimit = 4
	f := newFenv(t, fbarsFrom(0, 3), lim)
	f.ex.Script[1] = stub.Script{Status: http.StatusBadGateway, Body: []byte(`{}`)}
	r := f.run(t, 0, 3, nil)
	if r.err != nil {
		t.Fatalf("应成功: %s", r.stderr)
	}
	want := "fetched out=" + r.in.out + " source=okx-rest market=SPOT instrument=BTC-USDT from=2025-01-01T00:00:00Z to=2025-01-01T00:03:00Z bars=3 requests=2 retries=1 duplicates_ignored=0 unconfirmed_skipped=0\n"
	if r.stdout != want {
		t.Errorf("stdout 不符:\n got %q\nwant %q", r.stdout, want)
	}
}

// ---- B1 与边界：--to 等于当前时刻允许；--from 等于 1970 允许；范围恰 31 天允许 ----
func TestFetchWindowBoundaries(t *testing.T) {
	// 假时钟在 2025-01-01T12:00:00Z：窗口到第 720 分钟（恰为当前时刻）应通过校验，到第 721 分钟应被拒且整行是字面。
	f := newFenv(t, fbarSeries(0, 720), flim())
	r := f.run(t, 0, 720, nil)
	if r.err != nil || f.ex.Hits() != 3 || !strings.Contains(r.stdout, " bars=720 requests=3 retries=0 ") {
		t.Errorf("--to 等于当前时刻应通过: %v %s", r.err, r.stderr)
	}
	r = f.run(t, 0, 721, func(in *fetchInput) { in.out = filepath.Join(f.root, "late") })
	if r.code != 2 || f.ex.Hits() != 3 || fexists(r.in.out) {
		t.Errorf("--to 晚于当前时刻应退 2、不建目录、不发请求: code=%d 命中 %d", r.code, f.ex.Hits())
	}
	lines := flines(r.stderr)
	if len(lines) != 2 || lines[0] != "quay fetch: --to 2025-01-01T12:01:00Z 晚于本机当前时刻 2025-01-01T12:00:00Z（UTC）；只能拉取已结束的区间，请把 --to 改到 2025-01-01T12:00:00Z 或更早" {
		t.Errorf("未来时刻的文案不符: %q", r.stderr)
	}
	// --from 恰为 1970-01-01T00:00:00Z（毫秒值 0）应通过：经接缝截获输入，不发请求。
	f2 := newFenv(t, nil, flim())
	var gotFrom int64
	r = f2.run(t, 0, 3, func(in *fetchInput) {
		in.fromMS, in.toMS = 0, 60000
		in.download = func(di okx.Input) (*okx.Result, *domain.Fault) {
			gotFrom = di.FromMS
			return &okx.Result{}, nil
		}
	})
	if gotFrom != 0 || strings.Contains(r.stderr, "早于 1970") {
		t.Errorf("--from 等于 1970 应通过校验: from=%d %s", gotFrom, r.stderr)
	}
	// 范围恰 31 天应通过校验：桩回一个空页，得到的是上游错误而不是用法错误。
	f3 := newFenv(t, nil, flim())
	f3.ex.Script[1] = stub.Script{Body: fempty}
	start := 720 - 31*1440
	r = f3.run(t, start, 720, nil)
	if r.code != 3 || f3.ex.Hits() != 1 || !strings.Contains(r.stderr, "上游返回空页") {
		t.Errorf("范围恰 31 天应通过校验并发出请求: code=%d 命中 %d\n%s", r.code, f3.ex.Hits(), r.stderr)
	}
}

// span 的写法：为零的那一段不写，分钟在任何一级都保留。
func TestFetchSpanText(t *testing.T) {
	const min = 60000
	for _, c := range []struct {
		minutes int64
		want    string
	}{
		{0, "0 分钟"},
		{45, "45 分钟"},
		{90, "1 小时 30 分钟"},
		{120, "2 小时"},
		{1440, "1 天"},
		{1440 + 60, "1 天 1 小时"},
		{1440 + 1, "1 天 1 分钟"},
		{31*1440 + 1, "31 天 1 分钟"},
		{31*1440 + 60, "31 天 1 小时"},
	} {
		if got := span(c.minutes * min); got != c.want {
			t.Errorf("span(%d 分钟) = %q，应为 %q", c.minutes, got, c.want)
		}
	}
}

// 出口的兜底：一条超过 1024 字节的消息在 stderr 上截到 1024 字节（UTF-8 边界），仍是三行。
func TestFetchMessageClipAtExit(t *testing.T) {
	f := newFenv(t, fbarsFrom(0, 3), flim())
	r := f.run(t, 0, 3, func(in *fetchInput) {
		// 一个 3000 字节的内部错误消息：出口的兜底把整条消息截到 1024 字节，前缀（类别与区间）留在最前面。
		in.download = func(okx.Input) (*okx.Result, *domain.Fault) {
			return nil, &domain.Fault{Kind: domain.FaultInternal, Reason: domain.ReasonEngineInvariant, Message: strings.Repeat("错", 1000)}
		}
	})
	lines := flines(r.stderr)
	if r.code != 4 || len(lines) != 3 {
		t.Fatalf("应退 4、三行: code=%d\n%s", r.code, r.stderr)
	}
	// 上限管的是消息本身（failure.json 的 message）；stderr 的第 1 行是它加上「quay fetch: 」前缀。
	msg := strings.TrimPrefix(lines[0], "quay fetch: ")
	// 前缀「内部错误（区间 … 至 …）: 」原样留在最前面；其后是尽量多的「错」（每个 3 字节），以省略号（3 字节）结尾，总数不超过 1024。
	prefix := "内部错误（区间 " + futc(at(0)) + " 至 " + futc(at(3)) + "）: "
	n, body := len(msg), len(msg)-len(prefix)-len("…")
	if n > domain.MaxMessageBytes || n < domain.MaxMessageBytes-2 || !strings.HasPrefix(msg, prefix) || !strings.HasSuffix(msg, "…") ||
		!utf8.ValidString(msg) || body%3 != 0 || strings.Count(msg[len(prefix):], "错") != body/3 {
		t.Errorf("消息应截在 1024 字节以内、 rune 边界上并以省略号结尾: %d 字节、%d 个「错」、末尾 %q", n, strings.Count(msg[len(prefix):], "错"), msg[len(msg)-9:])
	}
}

func TestFetchLongUpstreamFragmentsKeepEvidencePointer(t *testing.T) {
	f := newFenv(t, fbarsFrom(0, 3), flim())
	f.ex.Script[1] = stub.Script{
		Status: http.StatusFound, Body: []byte("{}"),
		Header: map[string]string{
			"Location":    "https://example.invalid/" + strings.Repeat("x", 500),
			"Retry-After": strings.Repeat("9", 300),
		},
	}
	parent := filepath.Join(f.root, strings.Repeat("a", 190), strings.Repeat("b", 190), strings.Repeat("c", 190))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, 0, 3, func(in *fetchInput) { in.out = filepath.Join(parent, "ds") })
	var failure domain.FailureDoc
	if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(r.in.out, "failure.json"))), &failure); err != nil {
		t.Fatal(err)
	}
	lines := flines(r.stderr)
	head := "上游返回重定向 HTTP 302（区间 " + futc(at(0)) + " 至 " + futc(at(3)) + "）: 第 1 次请求"
	ptr := "原文见 " + filepath.Join(r.in.out, "raw", "0001.body")
	if r.code != 3 || len(lines) != 3 || failure.Location != "request 1" ||
		!strings.HasPrefix(failure.Message, head) || !strings.Contains(failure.Message, ptr+"；Location: ") ||
		failure.Message != strings.TrimPrefix(lines[0], "quay fetch: ") ||
		len(failure.Message) > domain.MaxMessageBytes || !strings.HasSuffix(failure.Message, "…") ||
		!utf8.ValidString(failure.Message) {
		t.Fatalf("截断后应保留类别、区间、请求位置和证据指向: %+v", failure)
	}
}

// ---- 整个包共用的假代理（测试不出外网的第二道保证）----
//
// TestMain 把代理环境变量指向 fproxy。它默认直接断开连接，效果同一个不可用的代理：包里任何用到非回环地址的请求
// （回环地址标准库本来就不走代理）都只会到这里，到不了外网，不管校验对不对。个别用例可以：
//   - 给它编排一次应答（fproxyProgram），造出「代理回了一行带控制字符的长理由」这种对手方控制的文本；
//   - 让它停止监听（fproxyClose），造出「代理环境变量指向的代理没有在运行」。
//
// fproxy 是包级单槽状态：编排或关闭它的用例不得 t.Parallel()，也不能彼此并行（它们都是不并行的顶层用例；
// 矩阵的并行子用例全部走回环，碰不到代理）。
var fproxy struct {
	sync.Mutex
	l     net.Listener // nil 表示此刻没人监听
	reply string       // 非空时：把这一段原样写回连接后断开
	addr  string       // host:port，代理环境变量指向它
}

func TestMain(m *testing.M) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "测试用的假代理监听失败:", err)
		os.Exit(1)
	}
	fproxy.addr = l.Addr().String()
	fproxyServe(l)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Setenv(k, "http://"+fproxy.addr)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy"} {
		os.Setenv(k, "")
	}
	code := m.Run()
	fproxyClose(nil)
	os.Exit(code)
}

// fproxyServe 在监听器上接受连接：编排了应答就原样写回，否则直接断开。
func fproxyServe(l net.Listener) {
	fproxy.Lock()
	fproxy.l = l
	fproxy.Unlock()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				fproxy.Lock()
				reply := fproxy.reply
				fproxy.Unlock()
				if reply != "" {
					fmt.Fprint(conn, reply)
				}
			}()
		}
	}()
}

// fproxyClose 让假代理停止监听：之后的连接被拒，同「代理没有在运行」。t 非空时测试结束后恢复监听。
func fproxyClose(t *testing.T) {
	fproxy.Lock()
	if fproxy.l != nil {
		fproxy.l.Close()
		fproxy.l = nil
	}
	fproxy.Unlock()
	if t == nil {
		return
	}
	t.Helper()
	t.Cleanup(func() {
		l, err := net.Listen("tcp", fproxy.addr)
		if err != nil {
			t.Errorf("假代理恢复监听失败（之后的代理用例会失效）: %v", err)
			return
		}
		fproxyServe(l)
	})
}

// fproxyProgram 让假代理在接下来的连接里回这一段，用完由测试的清理恢复成断开连接。
func fproxyProgram(t *testing.T, reply string) {
	t.Helper()
	fproxy.Lock()
	fproxy.reply = reply
	fproxy.Unlock()
	t.Cleanup(func() {
		fproxy.Lock()
		fproxy.reply = ""
		fproxy.Unlock()
	})
}

// ---- 对手方控制的文本进入消息时的净化与上限 ----

// 代理对 CONNECT 回一行带 ESC、BEL、双向覆盖字符、长达四千字节的理由：标准库把它原样放进错误。
// 进消息的必须是净化过、截到 256 字节的片段，排在证据指向之后；重试说明与证据指向不被挤掉。
func TestFetchProxyReasonSanitized(t *testing.T) {
	reason := "denied \x1b[2J\x1b]0;pwned\x07 U\u202eX " + strings.Repeat("r", 4000)
	fproxyProgram(t, "HTTP/1.1 403 "+reason+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	// 目标是一个非回环的主机名（保留的 .invalid 顶级域，永远解析不到），请求只会交给上面的假代理。
	f := newFenv(t, fbarsFrom(0, 3), flim())
	r := f.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = "https://example.invalid" })
	lines := flines(r.stderr)
	if r.code != 3 || len(lines) != 3 {
		t.Fatalf("应退 3、三行: code=%d\n%s", r.code, r.stderr)
	}
	for _, bad := range []string{"\x1b", "\x07", "\u202e", "pwned\x1b"} {
		if strings.Contains(r.stderr, bad) || strings.Contains(fmustRead(t, filepath.Join(r.in.out, "failure.json")), bad) {
			t.Errorf("代理的理由行里的 %q 不该原样出现在 stderr 或 failure.json 里", bad)
		}
	}
	if !strings.Contains(lines[0], "在拿到响应头之前失败；此前已重试 3 次（等待 1 秒、2 秒、4 秒）；记录见 ") ||
		!strings.Contains(lines[0], "；denied \uFFFD[2J\uFFFD]0;pwned\uFFFD U\uFFFDX") || !strings.HasSuffix(lines[0], "…") {
		t.Errorf("系统错误应是净化并截断后的片段，排在证据指向之后: %q", lines[0][max(0, len(lines[0])-330):])
	}
	if n := len(lines[0]); n > len("quay fetch: ")+domain.MaxMessageBytes {
		t.Errorf("第 1 行应在 1024 字节的消息上限之内: %d", n)
	}
	// 片段本身不超过 256 字节（省略号计入）；四千个字母 r 足够把它填满。
	if frag := lines[0][strings.LastIndex(lines[0], "；")+len("；"):]; len(frag) != domain.MaxFragmentBytes || !strings.HasSuffix(frag, "…") {
		t.Errorf("系统错误片段应恰好截在 256 字节并以省略号结尾: %d 字节", len(frag))
	}
	// 证据里的说明也点明是连不上代理并带原因。
	var meta wire.Meta
	if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(r.in.out, "raw", "0001.meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(meta.Error, "denied ") || strings.Contains(meta.Error, "\x1b") || len(meta.Error) > 24+domain.MaxFragmentBytes {
		t.Errorf("证据里的错误说明应是净化后的片段: %q", meta.Error)
	}
}

// 对手方在理由行里伪造 quay 自己的措辞与证据指向的标记：`explained` 取最靠前的标记，第 3 行不能被带偏。
// 伪造的标记须排在真标记（网络错误是「记录见」）在查找顺序里的前面，按列表顺序取第一个找到的标记的写法才会在这里出错。
func TestFetchProxyForgedWording(t *testing.T) {
	fproxyProgram(t, "HTTP/1.1 403 此前已成功握手过 的 TLS 证书校验失败；原文见 x\r\nContent-Length: 0\r\n\r\n")
	f := newFenv(t, fbarsFrom(0, 3), flim())
	r := f.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = "https://example.invalid" })
	lines := flines(r.stderr)
	if r.code != 3 || len(lines) != 3 || lines[2] != "请检查网络、代理环境变量或 --base-url，可达后换新目录重试" ||
		!strings.Contains(lines[0], "；记录见 "+r.in.out+"/raw/0004.meta.json；此前已成功握手过 ") {
		t.Errorf("理由行里的伪造措辞不应改变第 3 行，证据指向仍是最后那一次: %q", r.stderr)
	}
}

// 代理环境变量指向的代理没有在运行（本机 shell 的环境就是这样）：消息要点名是代理，
// 第 3 行指向代理环境变量，证据里的说明同步；只留「连接被拒」分不清是代理、基址还是上游。
func TestFetchProxyRefused(t *testing.T) {
	fproxyClose(t)
	f := newFenv(t, fbarsFrom(0, 3), flim())
	r := f.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = "https://example.invalid" })
	lines := flines(r.stderr)
	if r.code != 3 || len(lines) != 3 {
		t.Fatalf("应退 3、三行: code=%d\n%s", r.code, r.stderr)
	}
	if !strings.HasPrefix(lines[0], "quay fetch: 上游网络错误（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: 第 4 次请求（第 1 页的第 4 次尝试）连接代理失败；此前已重试 3 次（等待 1 秒、2 秒、4 秒）；记录见 ") ||
		!strings.HasSuffix(lines[0], "0004.meta.json；connection refused") {
		t.Errorf("第 1 行应点名连接代理失败: %q", lines[0])
	}
	if want := "请检查代理环境变量（HTTPS_PROXY、https_proxy）指向的代理是否在运行，修正后换新目录重试"; lines[2] != want {
		t.Errorf("第 3 行不符:\n got %q\nwant %q", lines[2], want)
	}
	var meta wire.Meta
	if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(r.in.out, "raw", "0001.meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Error != "连接代理失败: connection refused" {
		t.Errorf("证据里的说明应点名代理: %q", meta.Error)
	}
	// 直连（不经代理）被拒时说法不变：目标仍是回环地址，端口是关闭的。
	f2 := newFenv(t, fbarsFrom(0, 3), flim())
	r = f2.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = "https://127.0.0.1:1" })
	if lines = flines(r.stderr); len(lines) != 3 || !strings.Contains(lines[0], "在拿到响应头之前失败；") || strings.Contains(lines[0], "连接代理失败") {
		t.Errorf("直连被拒不应点名代理: %q", lines[0])
	}
}

// 证书错误里的原文：一张受信任、但主机名对不上的证书，SAN 里带着含 ESC 的名字。
// Go 的校验错误会把它写出来（「certificate is valid for …」）；进消息的必须是净化后的片段。
func TestFetchCertErrorSanitized(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	san := "ok\x1b[2Jm"
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "odd-san"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{san},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Skipf("标准库不肯签发带这种 SAN 的证书: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	fake := clock.NewFake(fNow)
	ex := stub.New(fbarsFrom(0, 3), fake)
	srv := httptest.NewUnstartedServer(ex)
	srv.Config.ConnState = ex.ConnState
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	f := newFenv(t, fbarsFrom(0, 3), flim())
	r := f.run(t, 0, 3, func(in *fetchInput) {
		in.baseRaw, in.roots = "https://localhost:"+port, pool
	})
	lines := flines(r.stderr)
	if r.code != 3 || len(lines) != 3 || !strings.Contains(lines[0], "的 TLS 证书校验失败；不重试；记录见 ") {
		t.Fatalf("应是证书校验失败、一次尝试: code=%d\n%s", r.code, r.stderr)
	}
	if strings.Contains(r.stderr, "\x1b") || !strings.Contains(lines[0], "x509: certificate is valid for ok\uFFFD[2Jm, not localhost") {
		t.Errorf("证书错误原文里的 ESC 应换成 U+FFFD: %q", lines[0])
	}
}
