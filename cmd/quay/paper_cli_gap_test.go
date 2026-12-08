package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"example.com/quay/internal/dataset"
	"github.com/coder/websocket"
)

var paperUpdate = flag.Bool("paper-update", false, "重写 testdata/paper/help.txt")

func TestPaperHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(&out, &errb, []string{"paper", "--help"}); code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, errb.String())
	}
	path := "../../testdata/paper/help.txt"
	if *paperUpdate {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("paper --help 改变：\n%s\n需要确认文案后用 -paper-update 更新", out.String())
	}
}

// 助手复用当前测试二进制，以真实 run()、信号与系统证书加载路径验证进程边界。
// 根证书变量只放到助手环境，不修改父进程证书池。
func TestPaperCLIHelper(t *testing.T) {
	if os.Getenv("QUAY_PAPER_CLI_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			if os.Getenv("QUAY_PAPER_CLI_DOUBLE_INT") == "1" {
				ack := os.NewFile(3, "signal-ack")
				interrupts := make(chan os.Signal, 2)
				delivered := make(chan struct{})
				signal.Notify(interrupts, os.Interrupt)
				go func() {
					for n := 0; n < 2; n++ {
						select {
						case <-interrupts:
							if _, err := ack.Write([]byte("I")); err != nil {
								os.Exit(98)
							}
						case <-time.After(8 * time.Second):
							os.Exit(98)
						}
					}
					close(delivered)
				}()
				writer := &paperCLIFinalGate{Writer: os.Stderr, ack: ack, delivered: delivered}
				code := run(os.Stdout, writer, os.Args[i+1:])
				signal.Stop(interrupts)
				_ = ack.Close()
				os.Exit(code)
			}
			os.Exit(run(os.Stdout, os.Stderr, os.Args[i+1:]))
		}
	}
	os.Exit(99)
}

// 只用于助手：将收尾行暂停到第二次 SIGINT 已被实际接收，避免两个信号合并或第二个晚于退出。
type paperCLIFinalGate struct {
	io.Writer
	ack       *os.File
	delivered <-chan struct{}
	once      sync.Once
}

func (w *paperCLIFinalGate) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("quay paper: 用户中断实时会话")) {
		w.once.Do(func() {
			if _, err := w.ack.Write([]byte("G")); err != nil {
				os.Exit(98)
			}
			select {
			case <-w.delivered:
			case <-time.After(5 * time.Second):
				os.Exit(98)
			}
		})
	}
	return w.Writer.Write(p)
}

type paperCLIOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer // 具名字段：内嵌会把 ReadFrom 一并提升进方法集，os/exec 的拷贝协程就绕过带锁的 Write
}

func (b *paperCLIOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *paperCLIOutput) text() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type paperCLIProcess struct {
	cmd       *exec.Cmd
	out, errb paperCLIOutput
	done      chan struct{}
	err       error
	ack       *os.File
}

func paperStartCLI(t *testing.T, cert string, doubleInterrupt bool, args ...string) *paperCLIProcess {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &paperCLIProcess{done: make(chan struct{})}
	p.cmd = exec.Command(exe, append([]string{"-test.run=^TestPaperCLIHelper$", "--"}, args...)...)
	p.cmd.Env = append(os.Environ(), "QUAY_PAPER_CLI_HELPER=1", "SSL_CERT_FILE="+cert, "SSL_CERT_DIR="+t.TempDir())
	var ackWriter *os.File
	if doubleInterrupt {
		p.ack, ackWriter, err = os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		p.cmd.ExtraFiles = []*os.File{ackWriter}
		p.cmd.Env = append(p.cmd.Env, "QUAY_PAPER_CLI_DOUBLE_INT=1")
		t.Cleanup(func() { _ = p.ack.Close() })
	}
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.errb
	if err := p.cmd.Start(); err != nil {
		if ackWriter != nil {
			_ = ackWriter.Close()
		}
		t.Fatal(err)
	}
	if ackWriter != nil {
		_ = ackWriter.Close()
	}
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
			return
		default:
		}
		_ = p.cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Error("助手进程清理超时")
		}
	})
	return p
}

func (p *paperCLIProcess) marker(t *testing.T) byte {
	t.Helper()
	type result struct {
		b   byte
		err error
	}
	done := make(chan result, 1)
	go func() { var b [1]byte; _, err := io.ReadFull(p.ack, b[:]); done <- result{b[0], err} }()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("助手回执: %v stderr=%q", r.err, p.errb.text())
		}
		return r.b
	case <-time.After(5 * time.Second):
		t.Fatalf("等待信号交付/收尾回执超时: %s", p.errb.text())
	}
	return 0
}

func (p *paperCLIProcess) wait(t *testing.T) int {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(12 * time.Second):
		t.Fatalf("助手进程超时，stderr=%s", p.errb.text())
	}
	if p.err == nil {
		return 0
	}
	if e, ok := p.err.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	t.Fatalf("助手进程: %v", p.err)
	return -1
}

func paperCLIWait(t *testing.T, p *paperCLIProcess, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !ready() {
		select {
		case <-p.done:
			t.Fatalf("助手提前退出: %v stderr=%q", p.err, p.errb.text())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待助手同步点超时: %s", p.errb.text())
		}
		time.Sleep(time.Millisecond)
	}
}

const paperCLIAck = `{"event":"subscribe","id":"paper1","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`

func paperCLIServer(t *testing.T, mode string) (string, string, *atomic.Int32) {
	t.Helper()
	var connections atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		connections.Add(1)
		if mode == "upstream" {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"event":"error","code":"60012","msg":"must not appear"}`))
			return
		}
		if mode == "before-ack" {
			_, _, _ = conn.Read(r.Context())
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(paperCLIAck)); err != nil {
			return
		}
		if mode == "bars" {
			// 本地协议桩用连续三根合成行；首根刚收盘，后两根收盘时间可晚于本机墙钟。
			// 后两根可用时刻必须钳到收盘，回放将核对同一因果约束。
			first := time.Now().UnixMilli()/60000*60000 - 60000
			var rows []string
			for i, price := range []int{100, 110, 100} {
				rows = append(rows, fmt.Sprintf(`["%d","%d","%d","%d","%d","1","1","100","1"]`, first+int64(i)*60000, price, price, price, price))
			}
			frame := `{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[` + strings.Join(rows, ",") + `]}`
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(frame)); err != nil {
				return
			}
		}
		for {
			kind, body, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if string(body) == "ping" {
				if err := conn.Write(r.Context(), kind, []byte("pong")); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(srv.Close)
	cert := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	return "wss" + strings.TrimPrefix(srv.URL, "https"), cert, &connections
}

func paperCLIRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func paperCLIJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(paperCLIRead(t, path), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func paperCLIReplayEqual(t *testing.T, paper, replay, status string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(&out, &errb, []string{"backtest", "--capture", filepath.Join(paper, "capture"), "--out", replay})
	if code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "capture_status="+status) {
		t.Fatalf("replay code=%d out=%s err=%s", code, out.String(), errb.String())
	}
	for _, name := range []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv"} {
		if !bytes.Equal(paperCLIRead(t, filepath.Join(paper, name)), paperCLIRead(t, filepath.Join(replay, name))) {
			t.Errorf("%s 回放不一致", name)
		}
	}
}

func paperCLIProgressExpected(t *testing.T, dir string) string {
	t.Helper()
	rows, err := csv.NewReader(bytes.NewReader(paperCLIRead(t, filepath.Join(dir, "capture", "bars.csv")))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, k := range rows[0] {
		col[k] = i
	}
	var b strings.Builder
	b.WriteString("quay paper: 已订阅 candle1m BTC-USDT，等待第一根收盘 K 线\n")
	for i, row := range rows[1:] {
		parse := func(k string) int64 {
			n, e := strconv.ParseInt(row[col[k]], 10, 64)
			if e != nil {
				t.Fatal(e)
			}
			return n
		}
		open, received := parse("open_time_ms"), parse("received_at_ms")
		fmt.Fprintf(&b, "quay paper: 已录制第 %d 根 K 线（开盘 %s），", i+1, time.UnixMilli(open).UTC().Format(time.RFC3339))
		delay := received - (open + 60000)
		if delay < 0 {
			fmt.Fprintf(&b, "收盘前 %d 毫秒收到（本机时钟可能比 OKX 慢）\n", -delay)
		} else {
			fmt.Fprintf(&b, "收盘后 %d 毫秒收到\n", delay)
		}
	}
	return b.String()
}

func TestPaperCLISignals(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		signals    int
		kill       bool
	}{
		{"有根用户中断", "bars", 1, false}, {"有根连续两次中断", "bars", 2, false},
		{"零根用户中断", "zero", 1, false}, {"首根前未确认中断", "before-ack", 1, false},
		{"强杀完整前缀", "bars", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, cert, connections := paperCLIServer(t, tc.mode)
			root := t.TempDir()
			dir := filepath.Join(root, "paper")
			p := paperStartCLI(t, cert, tc.signals == 2, "paper", "--config", goldenSMASettings, "--out", dir, "--ws-url", url)
			paperCLIWait(t, p, func() bool {
				if tc.mode == "before-ack" {
					return connections.Load() == 1
				}
				if tc.mode == "zero" {
					return strings.Contains(p.errb.text(), "已订阅")
				}
				return strings.Contains(p.errb.text(), "已录制第 3 根")
			})
			if got := p.out.text(); got != "" {
				t.Fatalf("录制期间 stdout=%q", got)
			}
			if tc.kill {
				if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
			} else {
				for i := 0; i < tc.signals; i++ {
					if i == 1 {
						seenI, seenG := false, false
						for n := 0; n < 2; n++ {
							switch p.marker(t) {
							case 'I':
								seenI = true
							case 'G':
								seenG = true
							default:
								t.Fatal("未知助手回执")
							}
						}
						if !seenI || !seenG {
							t.Fatal("第一次信号未交付或未进入收尾")
						}
					}
					if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
						t.Fatal(err)
					}
				}
				if tc.signals == 2 && p.marker(t) != 'I' {
					t.Fatal("第二次信号未交付")
				}
			}
			code := p.wait(t)
			if tc.kill {
				if code != -1 {
					t.Fatalf("SIGKILL code=%d", code)
				}
				status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
				if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
					t.Fatalf("预期 SIGKILL，实际状态 %v", p.cmd.ProcessState)
				}
				if _, err := os.Stat(filepath.Join(dir, "capture", "dataset.json")); !os.IsNotExist(err) {
					t.Fatalf("强杀不应有清单: %v", err)
				}
				bars := paperCLIRead(t, filepath.Join(dir, "capture", "bars.csv"))
				if !bytes.HasSuffix(bars, []byte("\n")) {
					t.Fatal("同步行应完整")
				}
				var out, errb bytes.Buffer
				replay1 := filepath.Join(root, "replay1")
				if c := run(&out, &errb, []string{"backtest", "--capture", filepath.Join(dir, "capture"), "--out", replay1}); c != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "capture_status=recovered_prefix") {
					t.Fatalf("强杀回放 code=%d out=%s err=%s", c, out.String(), errb.String())
				}
				f, err := os.OpenFile(filepath.Join(dir, "capture", "bars.csv"), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString("partial,tail")
				closeErr := f.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("追加半行: %v %v", err, closeErr)
				}
				out.Reset()
				errb.Reset()
				replay2 := filepath.Join(root, "replay2")
				if c := run(&out, &errb, []string{"backtest", "--capture", filepath.Join(dir, "capture"), "--out", replay2}); c != 0 {
					t.Fatalf("半行恢复 code=%d err=%s", c, errb.String())
				}
				for _, name := range []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv", "run.json", "summary.json", "report.html"} {
					if !bytes.Equal(paperCLIRead(t, filepath.Join(replay1, name)), paperCLIRead(t, filepath.Join(replay2, name))) {
						t.Errorf("半行改变回放 %s", name)
					}
				}
				return
			}
			if code != 130 || p.out.text() != "" {
				t.Fatalf("code=%d stdout=%q stderr=%s", code, p.out.text(), p.errb.text())
			}
			want := ""
			if tc.mode == "bars" {
				want = paperCLIProgressExpected(t, dir)
			} else if tc.mode == "zero" {
				want = "quay paper: 已订阅 candle1m BTC-USDT，等待第一根收盘 K 线\n"
			}
			want += "quay paper: 用户中断实时会话\n已保留输出目录 " + dir
			if tc.mode == "bars" {
				want += "（已录制 3 根，capture_status=interrupted；可用 quay backtest --capture " + strconv.Quote(filepath.Join(dir, "capture")) + " --out <新目录> 回放）\n"
				cap, err := dataset.LoadCapture(filepath.Join(dir, "capture"))
				if err != nil || cap.Status != "interrupted" || cap.StopReason != "user_interrupted" {
					t.Fatalf("capture=%+v err=%v", cap, err)
				}
				if !bytes.Contains(paperCLIRead(t, filepath.Join(dir, "orders.csv")), []byte(",cancelled,session_interrupted,0\n")) {
					t.Fatal("中断应取消待单")
				}
				paperCLIReplayEqual(t, dir, filepath.Join(root, "replay"), "interrupted")
			} else {
				want += "（尚未录到 K 线，没有清单，不能回放）\n"
				if _, err := os.Stat(filepath.Join(dir, "capture", "dataset.json")); !os.IsNotExist(err) {
					t.Fatalf("零根不应有清单: %v", err)
				}
				var out, errb bytes.Buffer
				if c := run(&out, &errb, []string{"backtest", "--capture", filepath.Join(dir, "capture"), "--out", filepath.Join(root, "replay")}); c != 2 {
					t.Fatalf("零根回放 code=%d", c)
				}
			}
			if got := p.errb.text(); got != want {
				t.Fatalf("stderr\n got %q\nwant %q", got, want)
			}
			summary := paperCLIJSON(t, filepath.Join(dir, "summary.json"))
			if summary["status"] != "interrupted" || summary["stop_reason"] != "user_interrupted" {
				t.Fatalf("summary=%v", summary)
			}
			failure := paperCLIJSON(t, filepath.Join(dir, "failure.json"))
			if failure["exit_code"] != float64(130) || failure["reason"] != "user_interrupted" {
				t.Fatalf("failure=%v", failure)
			}
			if connections.Load() != 1 {
				t.Fatalf("connections=%d", connections.Load())
			}
		})
	}
}

func TestPaperCLIUpstreamBeforeFirstBar(t *testing.T) {
	url, cert, connections := paperCLIServer(t, "upstream")
	dir := filepath.Join(t.TempDir(), "paper")
	p := paperStartCLI(t, cert, false, "paper", "--config", goldenSMASettings, "--out", dir, "--ws-url", url)
	if code := p.wait(t); code != 3 || p.out.text() != "" || connections.Load() != 3 {
		t.Fatalf("code=%d connections=%d out=%q err=%q", code, connections.Load(), p.out.text(), p.errb.text())
	}
	want := "quay paper: OKX 实时行情：业务错误 code=\"60012\"（首根前已尝试 3 次）\n已保留输出目录 " + dir + "（尚未录到 K 线，没有清单，不能回放）；请检查网络、代理环境变量或 --ws-url，可达后换新目录重试\n"
	if p.errb.text() != want {
		t.Fatalf("stderr\n got %q\nwant %q", p.errb.text(), want)
	}
	s := paperCLIJSON(t, filepath.Join(dir, "summary.json"))
	if s["status"] != "interrupted" || s["stop_reason"] != "upstream_interrupted" {
		t.Fatalf("summary=%v", s)
	}
	failure := paperCLIJSON(t, filepath.Join(dir, "failure.json"))
	if failure["exit_code"] != float64(3) || failure["reason"] != "upstream_business" {
		t.Fatalf("failure=%v", failure)
	}
	if _, err := os.Stat(filepath.Join(dir, "capture", "dataset.json")); !os.IsNotExist(err) {
		t.Fatalf("零根不应有清单: %v", err)
	}
}

func TestPaperCLIUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"缺config", []string{"--out", "unused"}}, {"缺out", []string{"--config", goldenSMASettings}},
		{"负max-bars", []string{"--config", goldenSMASettings, "--out", "unused", "--max-bars", "-1"}},
		{"明文ws", []string{"--config", goldenSMASettings, "--out", "unused", "--ws-url", "ws://127.0.0.1:1"}},
		{"位置参数", []string{"--config", goldenSMASettings, "--out", "unused", "extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(&out, &errb, append([]string{"paper"}, tc.args...))
			if code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "运行 'quay paper --help'") {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
			}
		})
	}
}

func TestPaperCLIUnreachableRetries(t *testing.T) {
	// 已关闭的本地 TLS 桩端口，只观察真实的1秒、2秒退避，不访问外部服务。
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	url := "wss" + strings.TrimPrefix(srv.URL, "https")
	srv.Close()
	dir := filepath.Join(t.TempDir(), "paper")
	started := time.Now()
	p := paperStartCLI(t, "", false, "paper", "--config", goldenSMASettings, "--out", dir, "--ws-url", url)
	if code := p.wait(t); code != 3 || p.out.text() != "" || !strings.Contains(p.errb.text(), "首根前已尝试 3 次") {
		t.Fatalf("code=%d out=%q err=%s", code, p.out.text(), p.errb.text())
	}
	if time.Since(started) < 3*time.Second {
		t.Fatal("重试未等待1秒、2秒")
	}
}
