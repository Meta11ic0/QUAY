package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/report"
	"example.com/quay/internal/source/okx"
	"github.com/coder/websocket"
)

const gapStart int64 = 1735689600000
const gapAck = `{"id":"paper1","event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`

type gapFrame struct {
	at   int64
	text string
}

func gapRow(i int, price string, confirmed string) string {
	return fmt.Sprintf(`["%d","%s","%s","%s","%s","1","0","100","%s"]`, gapStart+int64(i)*domain.BarMs, price, price, price, price, confirmed)
}
func gapData(rows ...string) string {
	return `{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[` + strings.Join(rows, ",") + `]}`
}
func gapPrices(prices ...string) []gapFrame {
	var frames []gapFrame
	for i, p := range prices {
		frames = append(frames, gapFrame{gapStart + int64(i+1)*domain.BarMs + 123, gapData(gapRow(i, p, "1"))})
	}
	return frames
}

type gapTimer struct{ ch chan time.Time }

func (g gapTimer) Done() <-chan time.Time { return g.ch }
func (g gapTimer) Stop() bool             { return true }

type gapResult struct {
	line          string
	left          paperLeft
	err           error
	out, progress string
	conns         int32
}

// 每次收到消费循环新建的定时器后才放下一帧，保证时钟推进与输入处理有先后关系。
func gapSession(t *testing.T, in paperInput, frames []gapFrame, cancelAtEnd bool) gapResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx := make(chan string)
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, _, err = conn.Read(ctx); err != nil {
			return
		}
		conns.Add(1)
		for {
			select {
			case frame, ok := <-tx:
				if !ok {
					return
				}
				if conn.Write(ctx, websocket.MessageText, []byte(frame)) != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}))
	defer func() { cancel(); srv.Close() }()
	var now atomic.Int64
	now.Store(gapStart + domain.BarMs)
	timers := make(chan gapTimer, 8)
	in.stream.URL = "ws" + strings.TrimPrefix(srv.URL, "http")
	in.stream.Now = func() time.Time { return time.UnixMilli(now.Load()) }
	in.stream.Timer = func(time.Duration) clock.Timer {
		tm := gapTimer{make(chan time.Time, 1)}
		select {
		case timers <- tm:
		case <-ctx.Done():
		}
		return tm
	}
	if in.out == "" {
		in.out = filepath.Join(t.TempDir(), "paper")
	}
	if in.fs == nil {
		in.fs = outdir.OSFS{}
	}
	if in.configPath == "" {
		in.configPath = goldenSMASettings
	}
	var progress bytes.Buffer
	in.stderr = &progress
	done := make(chan gapResult, 1)
	go func() {
		line, left, err := in.run(ctx)
		done <- gapResult{line: line, left: left, err: err, out: in.out}
	}()
	returned := false
	defer func() {
		cancel()
		if !returned {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("paper后台未退出")
			}
		}
	}()
	finish := func(r gapResult) gapResult {
		returned = true
		r.progress = progress.String()
		r.conns = conns.Load()
		return r
	}
	next := func() (gapResult, bool) {
		select {
		case r := <-done:
			return r, true
		case <-timers:
			return gapResult{}, false
		case <-ctx.Done():
			t.Fatal("paper会话超时")
			return gapResult{}, true
		}
	}
	// 初始订阅期限先建立；确认消费后再发送行情。
	if r, end := next(); end {
		return finish(r)
	}
	select {
	case tx <- gapAck:
	case <-ctx.Done():
		t.Fatal("发送确认超时")
	}
	if r, end := next(); end {
		return finish(r)
	}
	for _, frame := range frames {
		now.Store(frame.at)
		select {
		case tx <- frame.text:
		case <-ctx.Done():
			t.Fatal("发送帧超时")
		}
		if r, end := next(); end {
			return finish(r)
		}
	}
	if cancelAtEnd {
		cancel()
	} else {
		close(tx)
	}
	select {
	case r := <-done:
		return finish(r)
	case <-time.After(5 * time.Second):
		t.Fatal("paper未能收尾")
		return gapResult{}
	}
}
func gapRead(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(dir, name))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func gapDoc(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	var d map[string]any
	if e := json.Unmarshal(gapRead(t, dir, name), &d); e != nil {
		t.Fatal(e)
	}
	return d
}
func gapField(t *testing.T, d map[string]any, key string, want any) {
	t.Helper()
	if !reflect.DeepEqual(d[key], want) {
		t.Errorf("%s=%#v want %#v", key, d[key], want)
	}
}
func gapMissing(t *testing.T, dir, name string) {
	t.Helper()
	if _, e := os.Stat(filepath.Join(dir, name)); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("%s应不存在: %v", name, e)
	}
}
func gapCode(err error) int {
	if err == nil {
		return 0
	}
	if paperCanceled(err) {
		return 130
	}
	return domain.ExitCodeOf(err)
}
func gapState(t *testing.T, r gapResult, code int, status, stop string, rows int) {
	t.Helper()
	if gapCode(r.err) != code {
		t.Fatalf("exit=%d err=%v want%d", gapCode(r.err), r.err, code)
	}
	d := gapDoc(t, r.out, "summary.json")
	gapField(t, d, "status", status)
	gapField(t, d, "stop_reason", stop)
	gapField(t, d, "bars_processed", float64(rows))
	if code != 0 {
		d = gapDoc(t, r.out, "failure.json")
		gapField(t, d, "exit_code", float64(code))
		gapField(t, d, "command", "paper")
	}
	if r.conns != 1 {
		t.Errorf("connections=%d want1", r.conns)
	}
}
func gapReplay(t *testing.T, r gapResult, status, stop string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "replay")
	line, err := replayCapture(filepath.Join(r.out, "capture"), "", out, outdir.OSFS{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv"} {
		if !bytes.Equal(gapRead(t, r.out, n), gapRead(t, out, n)) {
			t.Errorf("回放%s不一致", n)
		}
	}
	doc := gapDoc(t, out, "run.json")
	gapField(t, doc, "capture_status", status)
	if stop == "" {
		if _, ok := doc["stop_reason"]; ok {
			t.Error("恢复前缀不应带stop_reason")
		}
		if strings.Contains(line, "capture_stop=") {
			t.Error(line)
		}
	} else {
		gapField(t, doc, "stop_reason", stop)
		if !strings.Contains(line, "capture_stop="+stop) {
			t.Error(line)
		}
	}
	if !strings.Contains(line, "capture_status="+status) {
		t.Error(line)
	}
	gapField(t, gapDoc(t, out, "summary.json"), "status", "completed")
	return out
}
func gapNoTmp(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if strings.HasSuffix(p, ".tmp") {
			t.Errorf("临时文件残留%s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type gapFailFS struct {
	outdir.OSFS
	manifest         bool
	rawAt, rawWrites int
}

func (f *gapFailFS) WriteFile(n string, b []byte) error {
	if f.manifest && filepath.Base(n) == "dataset.json" {
		return errors.New("injected manifest failure")
	}
	if filepath.Base(filepath.Dir(n)) == "raw" {
		f.rawWrites++
		if f.rawWrites == f.rawAt {
			return errors.New("injected raw failure")
		}
	}
	return f.OSFS.WriteFile(n, b)
}

type gapFile struct {
	*os.File
	syncs, writes, failSync, failWrite int
	persistent, short                  bool
}

func (f *gapFile) Sync() error {
	f.syncs++
	if f.failSync > 0 && f.syncs >= f.failSync && (f.persistent || f.syncs == f.failSync) {
		return errors.New("injected sync failure")
	}
	return f.File.Sync()
}
func (f *gapFile) Write(b []byte) (int, error) {
	f.writes++
	if f.writes == f.failWrite {
		if f.short {
			return f.File.Write(b[:len(b)/2])
		}
		return 0, errors.New("injected write failure")
	}
	return f.File.Write(b)
}
func gapOpen(spec gapFile) func(string) (dataset.CaptureFile, error) {
	return func(n string) (dataset.CaptureFile, error) {
		f, e := os.OpenFile(n, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			return nil, e
		}
		spec.File = f
		return &spec, nil
	}
}

func TestPaperGapInterruptedAndProgress(t *testing.T) {
	r := gapSession(t, paperInput{}, gapPrices("100", "110", "100"), true)
	gapState(t, r, 130, "interrupted", "user_interrupted", 3)
	if !paperCanceled(r.err) || r.left.rows != 3 {
		t.Fatalf("left=%+v err=%v", r.left, r.err)
	}
	cap, err := dataset.LoadCapture(filepath.Join(r.out, "capture"))
	if err != nil || cap.Status != "interrupted" || cap.StopReason != "user_interrupted" {
		t.Fatalf("capture=%+v err=%v", cap, err)
	}
	if !bytes.Contains(gapRead(t, r.out, "orders.csv"), []byte(",cancelled,session_interrupted,")) {
		t.Error("末根待单未取消")
	}
	gapReplay(t, r, "interrupted", "user_interrupted")
	if strings.Count(r.progress, "已订阅") != 1 || strings.Count(r.progress, "已录制第") != 3 {
		t.Error(r.progress)
	}
	for i, b := range cap.Bars {
		if !strings.Contains(r.progress, "quay paper: "+paperProgress(i+1, 0, b)+"\n") {
			t.Error("进度未对应CSV")
		}
	}
}
func TestPaperGapCompleted(t *testing.T) {
	r := gapSession(t, paperInput{stream: okx.LiveInput{MaxBars: 4}}, gapPrices("100", "110", "100", "120"), false)
	gapState(t, r, 0, "completed", "max_bars_reached", 4)
	gapMissing(t, r.out, "failure.json")
	cap, err := dataset.LoadCapture(filepath.Join(r.out, "capture"))
	if err != nil {
		t.Fatal(err)
	}
	s := gapDoc(t, r.out, "summary.json")
	want := fmt.Sprintf("ok out=%s mode=paper bars=4 signals=%.0f fills=%.0f final_equity=%s stop=max_bars_reached duplicates_ignored=%d unconfirmed_skipped=%d", r.out, s["signals_count"], s["fills_count"], s["final_equity"], cap.Meta.DuplicatesIgnored, cap.Meta.UnconfirmedSkipped)
	if r.line != want {
		t.Errorf("success=%q want%q", r.line, want)
	}
	if strings.Count(r.progress, "已录制第") != 4 || strings.Count(r.progress, "已订阅") != 1 {
		t.Error(r.progress)
	}
	gapReplay(t, r, "completed", "max_bars_reached")
}
func TestPaperGapManifestFailureAndHalfLine(t *testing.T) {
	frames := gapPrices("100", "100", "110")
	frames[1].text = gapData(gapRow(0, "100", "1"), gapRow(1, "100", "0"), gapRow(1, "100", "1"))
	r := gapSession(t, paperInput{fs: &gapFailFS{manifest: true}, stream: okx.LiveInput{MaxBars: 3}}, frames, false)
	gapState(t, r, 4, "failed", "io_error", 3)
	gapMissing(t, r.out, "capture/dataset.json")
	gapField(t, gapDoc(t, r.out, "run.json")["dataset"].(map[string]any), "duplicates_ignored", float64(1))
	gapField(t, gapDoc(t, r.out, "run.json")["dataset"].(map[string]any), "unconfirmed_skipped", float64(1))
	if !bytes.Contains(gapRead(t, r.out, "orders.csv"), []byte("session_interrupted")) {
		t.Error("清单失败时末根待单未取消")
	}
	gapRead(t, r.out, "report.html")
	gapReplay(t, r, "recovered_prefix", "")
	f, e := os.OpenFile(filepath.Join(r.out, "capture/bars.csv"), os.O_APPEND|os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString("unfinished"); e != nil {
		t.Fatal(e)
	}
	f.Close()
	gapReplay(t, r, "recovered_prefix", "")
}
func TestPaperGapSyncAndWriteFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    gapFile
		kept    int
		blocked bool
	}{
		{"sync一次", gapFile{failSync: 3}, 1, false}, {"sync持续", gapFile{failSync: 3, persistent: true}, 1, true}, {"write出错", gapFile{failWrite: 4}, 2, false}, {"short_write", gapFile{failWrite: 4, short: true}, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gapSession(t, paperInput{open: gapOpen(tc.file), stream: okx.LiveInput{MaxBars: 4}}, gapPrices("100", "110", "100", "120"), false)
			gapState(t, r, 4, "failed", "io_error", tc.kept)
			gapNoTmp(t, r.out)
			if r.left.rows != tc.kept {
				t.Error(r.left)
			}
			if tc.blocked {
				gapMissing(t, r.out, "capture/dataset.json")
				gapRead(t, r.out, "capture/recovery-blocked")
				_, err := replayCapture(filepath.Join(r.out, "capture"), "", filepath.Join(t.TempDir(), "replay"), outdir.OSFS{})
				if gapCode(err) != 2 {
					t.Fatalf("blocked replay=%v", err)
				}
			} else {
				cap, err := dataset.LoadCapture(filepath.Join(r.out, "capture"))
				if err != nil || len(cap.Bars) != tc.kept || cap.Status != "interrupted" || cap.StopReason != "io_error" {
					t.Fatalf("capture=%+v %v", cap, err)
				}
				if n := bytes.Count(gapRead(t, r.out, "capture/bars.csv"), []byte("\n")); n != tc.kept+1 {
					t.Error(n)
				}
				gapRead(t, r.out, "capture/raw/000001.json")
				gapReplay(t, r, "interrupted", "io_error")
			}
		})
	}
}
func TestPaperGapConflictAndDisconnect(t *testing.T) {
	t.Run("冲突", func(t *testing.T) {
		f := gapPrices("100")
		f = append(f, gapFrame{f[0].at + 1, gapData(gapRow(0, "101", "1"))})
		r := gapSession(t, paperInput{}, f, false)
		gapState(t, r, 2, "failed", "data_error", 1)
		gapReplay(t, r, "interrupted", "data_error")
	})
	t.Run("首根后断线", func(t *testing.T) {
		r := gapSession(t, paperInput{}, gapPrices("100"), false)
		gapState(t, r, 3, "interrupted", "upstream_interrupted", 1)
		gapRead(t, r.out, "report.html")
		gapReplay(t, r, "interrupted", "upstream_interrupted")
	})
}
func TestPaperGapRawWriteFailures(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			r := gapSession(t, paperInput{fs: &gapFailFS{rawAt: at}}, gapPrices("100", "110"), false)
			gapState(t, r, 4, "failed", "io_error", at-1)
			gapNoTmp(t, r.out)
			if at == 1 {
				gapMissing(t, r.out, "capture/dataset.json")
				gapMissing(t, r.out, "report.html")
				if n := bytes.Count(gapRead(t, r.out, "capture/bars.csv"), []byte("\n")); n != 1 {
					t.Error(n)
				}
				_, err := replayCapture(filepath.Join(r.out, "capture"), "", filepath.Join(t.TempDir(), "replay"), outdir.OSFS{})
				if gapCode(err) != 2 {
					t.Error(err)
				}
			} else {
				gapReplay(t, r, "interrupted", "io_error")
			}
		})
	}
}

func TestPaperGapEngineOverflow(t *testing.T) {
	cfgRaw := bytes.ReplaceAll(gapRead(t, ".", goldenSMASettings), []byte(`"0.01000000"`), []byte(`"1000000000.00000000"`))
	cfgRaw = bytes.Replace(cfgRaw, []byte(`"1000.00000000"`), []byte(`"90000000000.00000000"`), 1)
	config := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(config, cfgRaw, 0644); err != nil {
		t.Fatal(err)
	}
	r := gapSession(t, paperInput{configPath: config}, gapPrices("1", "2", "2", "200"), false)
	gapState(t, r, 4, "failed", "internal_error", 3)
	gapField(t, gapDoc(t, r.out, "failure.json"), "reason", "fixed_point_overflow")
	cap, err := dataset.LoadCapture(filepath.Join(r.out, "capture"))
	if err != nil || len(cap.Bars) != 4 || cap.StopReason != "internal_error" {
		t.Fatalf("capture=%+v %v", cap, err)
	}
	if r.left.rows != 4 || !r.left.engine {
		t.Error(r.left)
	}
	lines := paperFailureReport(r.out, r.err, r.left)
	if len(lines) != 2 || !strings.Contains(lines[1], "已录制 4 根；回放会在同一处以内部错误结束") {
		t.Error(lines)
	}
	if !bytes.Contains(gapRead(t, r.out, "orders.csv"), []byte(",cancelled,session_interrupted,")) {
		t.Error("失败前待单未取消")
	}
	cfg, err := engine.ParseConfig(cfgRaw)
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := runEngineWithStop(cfg, cfg.Strategy, engine.Window{FromMS: cap.Bars[0].OpenTimeMS, ToMS: cap.Bars[2].CloseTimeMS}, cap.Bars[:3], nil, engine.StopInterrupted)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.BarsProcessed != 3 || res.Summary.FillsCount != 0 {
		t.Fatalf("独立前缀结果%+v", res.Summary)
	}
	replay := filepath.Join(t.TempDir(), "replay")
	_, err = replayCapture(filepath.Join(r.out, "capture"), "", replay, outdir.OSFS{})
	if gapCode(err) != 4 {
		t.Fatal(err)
	}
	gapField(t, gapDoc(t, replay, "failure.json"), "reason", "fixed_point_overflow")
	for name, want := range map[string][]byte{
		"signals.csv": report.SignalsCSV(res.Signals), "orders.csv": report.OrdersCSV(res.Orders),
		"fills.csv": report.FillsCSV(res.Fills), "equity.csv": report.EquityCSV(res.Equity),
	} {
		if !bytes.Equal(gapRead(t, r.out, name), want) {
			t.Errorf("paper %s不同于独立前3根账本", name)
		}
	}

}

func TestPaperGapFailureTextTable(t *testing.T) {
	up := domain.NewFault(domain.FaultUpstream, domain.ReasonUpstreamNetwork, "", "断线")
	data := domain.NewFault(domain.FaultInput, "data_bad_row", "", "坏数据")
	disk := domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, "", "写失败")
	bug := errors.New("内部错")
	zero := "已保留输出目录 X（尚未录到 K 线，没有清单，不能回放）"
	for _, tc := range []struct {
		name string
		err  error
		left paperLeft
		want []string
	}{
		{"未创建", disk, paperLeft{}, []string{"quay paper: 写失败"}},
		{"用法", data, paperLeft{}, []string{"quay paper: 坏数据"}},
		{"零根中断", context.Canceled, paperLeft{owned: true}, []string{"quay paper: 用户中断实时会话", zero}},
		{"零根上游", up, paperLeft{owned: true, attempts: 3}, []string{"quay paper: 断线（首根前已尝试 3 次）", zero + "；请检查网络、代理环境变量或 --ws-url，可达后换新目录重试"}},
		{"零根数据", data, paperLeft{owned: true}, []string{"quay paper: 坏数据", zero + "；上游数据不符合约定，可换新目录重试，反复出现时请连同输出目录一起反馈"}},
		{"零根写入", disk, paperLeft{owned: true}, []string{"quay paper: 写失败", zero + "；请检查磁盘空间与目录权限，修正后换新目录重试"}},
		{"零根内部", bug, paperLeft{owned: true}, []string{"quay paper: 内部错", zero + "；请连同输出目录一起反馈"}},
		{"引擎", bug, paperLeft{owned: true, rows: 4, engine: true}, []string{"quay paper: 内部错", "已保留输出目录 X（已录制 4 根；回放会在同一处以内部错误结束，这是 quay 的缺陷，请连同输出目录一起反馈）"}},
		{"恢复失败", disk, paperLeft{owned: true, rows: 2, blocked: true}, []string{"quay paper: 写失败", "已保留输出目录 X（已录制 2 根，但没能恢复到上次同步位置，不能回放）"}},
		{"恢复前缀", disk, paperLeft{owned: true, rows: 2}, []string{"quay paper: 写失败", `已保留输出目录 X（已录制 2 根，没有清单；回放时只取连续前缀：quay backtest --capture "X/capture" --out <新目录>）`}},
		{"有清单", context.Canceled, paperLeft{owned: true, rows: 3, status: "interrupted"}, []string{"quay paper: 用户中断实时会话", `已保留输出目录 X（已录制 3 根，capture_status=interrupted；可用 quay backtest --capture "X/capture" --out <新目录> 回放）`}},
		{"多个错误", errors.Join(disk, context.Canceled), paperLeft{owned: true, rows: 2, status: "completed"}, []string{"quay paper: 写失败", "quay paper: 用户中断实时会话", `已保留输出目录 X（已录制 2 根，capture_status=completed；可用 quay backtest --capture "X/capture" --out <新目录> 回放）`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := paperFailureReport("X", tc.err, tc.left); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got=%q want=%q", got, tc.want)
			}
		})
	}
	bar := domain.Candle{OpenTimeMS: gapStart, CloseTimeMS: gapStart + 60000, ReceivedAtMS: gapStart + 59880}
	if got := paperProgress(1, 6, bar); got != "已录制第 1/6 根 K 线（开盘 2025-01-01T00:00:00Z），收盘前 120 毫秒收到（本机时钟可能比 OKX 慢）" {
		t.Error(got)
	}
}

// 恢复前缀的身份始终由start.json检查；显式配置与原run.json解耦。
func TestPaperGapReplayPrefixContracts(t *testing.T) {
	base := gapSession(t, paperInput{}, gapPrices("100", "110", "100"), true)
	explicitConfig := filepath.Join(t.TempDir(), "alternate.json")
	alternate := bytes.Replace(gapRead(t, ".", goldenSMASettings), []byte(`"1000.00000000"`), []byte(`"2000.00000000"`), 1)
	if err := os.WriteFile(explicitConfig, alternate, 0644); err != nil {
		t.Fatal(err)
	}

	// 「缺start」「来源不符」「标的不符」都在无清单的前缀恢复上改 start.json；有清单时把关的是 dataset.json 的身份，见 TestPaperGapReplayManifestIdentity。
	for _, tc := range []struct {
		name     string
		explicit bool
		mutate   func(string)
		code     int
	}{
		{"正常恢复", false, nil, 0},
		{"半行", false, func(p string) {
			f, e := os.OpenFile(filepath.Join(p, "capture/bars.csv"), os.O_APPEND|os.O_WRONLY, 0)
			if e != nil {
				t.Fatal(e)
			}
			f.WriteString("half")
			f.Close()
		}, 0},
		{"坏整行", true, func(p string) {
			f, e := os.OpenFile(filepath.Join(p, "capture/bars.csv"), os.O_APPEND|os.O_WRONLY, 0)
			if e != nil {
				t.Fatal(e)
			}
			f.WriteString("bad,row\n")
			f.Close()
		}, 2},
		{"阻塞标记", true, func(p string) { os.WriteFile(filepath.Join(p, "capture/recovery-blocked"), []byte("blocked"), 0644) }, 2},
		{"缺start", true, func(p string) { os.Remove(filepath.Join(p, "capture/start.json")) }, 2},
		{"来源不符", true, func(p string) {
			path := filepath.Join(p, "capture/start.json")
			os.WriteFile(path, bytes.Replace(gapRead(t, p, "capture/start.json"), []byte("okx-paper"), []byte("fixture"), 1), 0644)
		}, 2},
		{"标的不符", true, func(p string) {
			path := filepath.Join(p, "capture/start.json")
			os.WriteFile(path, bytes.Replace(gapRead(t, p, "capture/start.json"), []byte("BTC-USDT"), []byte("ETH-USDT"), 1), 0644)
		}, 2},
		{"缺run显式", true, func(p string) { os.Remove(filepath.Join(p, "run.json")) }, 0},
		{"坏run显式", true, func(p string) { os.WriteFile(filepath.Join(p, "run.json"), []byte("bad"), 0644) }, 0},
		{"坏run默认", false, func(p string) { os.WriteFile(filepath.Join(p, "run.json"), []byte("bad"), 0644) }, 2},
		{"坏指纹显式", true, func(p string) {
			d := gapDoc(t, p, "run.json")
			d["config_sha256"] = strings.Repeat("0", 64)
			b, _ := json.Marshal(d)
			os.WriteFile(filepath.Join(p, "run.json"), b, 0644)
		}, 0},
		{"中间缺根", true, func(p string) {
			lines := bytes.Split(gapRead(t, p, "capture/bars.csv"), []byte("\n"))
			lines = append(lines[:2], lines[3:]...)
			os.WriteFile(filepath.Join(p, "capture/bars.csv"), bytes.Join(lines, []byte("\n")), 0644)
		}, 2},
		{"零根", true, func(p string) {
			b := gapRead(t, p, "capture/bars.csv")
			os.WriteFile(filepath.Join(p, "capture/bars.csv"), b[:bytes.IndexByte(b, '\n')+1], 0644)
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "paper")
			if err := os.CopyFS(p, os.DirFS(base.out)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(p, "capture/dataset.json")); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(p)
			}
			config := ""
			if tc.explicit {
				config = explicitConfig
			}
			out := filepath.Join(t.TempDir(), "replay")
			line, err := replayCapture(filepath.Join(p, "capture"), config, out, outdir.OSFS{})
			if gapCode(err) != tc.code {
				t.Fatalf("exit=%d want%d err=%v", gapCode(err), tc.code, err)
			}
			if tc.code == 0 {
				d := gapDoc(t, out, "run.json")
				gapField(t, d, "capture_status", "recovered_prefix")
				if strings.Contains(line, "capture_stop=") {
					t.Error(line)
				}
				usedConfig := goldenSMASettings
				if tc.explicit {
					usedConfig = explicitConfig
				}
				cfg, _, err := readStrategy(usedConfig)
				if err != nil {
					t.Fatal(err)
				}
				canonical, err := report.ConfigJSON(cfg)
				if err != nil {
					t.Fatal(err)
				}
				wantSHA := dataset.SHA256Hex(canonical)
				if tc.explicit {
					// config_sha256 是配置文件原始字节的指纹（S3 共识）：显式给出配置时取那份文件的原始字节，
					// 与 backtest --dataset --config 一致；默认路径取 run.json 里规范化配置快照的指纹。
					_, raw, err := readStrategy(explicitConfig)
					if err != nil {
						t.Fatal(err)
					}
					wantSHA = dataset.SHA256Hex(raw)
				}
				gapField(t, d, "config_sha256", wantSHA)

				if !bytes.Contains(gapRead(t, out, "orders.csv"), []byte("session_interrupted")) {
					t.Error("恢复期末意向未取消")
				}
				if !bytes.Equal(gapRead(t, base.out, "orders.csv"), gapRead(t, out, "orders.csv")) {
					t.Error("恢复订单与原中断账本不一致")
				}
			}
		})
	}
}

// 有清单的录制配显式 --config：把关的是 dataset.json 的身份，不再读 start.json。
// 对照组必须同样显式给 --config：显式配置时 config_sha256 取配置文件的原始字节，
// 默认回放则沿用原 run.json 的值，两者的 run.json 与 report.html 本来就不同。
func TestPaperGapReplayManifestIdentity(t *testing.T) {
	r := gapSession(t, paperInput{stream: okx.LiveInput{MaxBars: 4}}, gapPrices("100", "110", "100", "120"), false)
	explicitConfig := filepath.Join(t.TempDir(), "alternate.json")
	alternate := bytes.Replace(gapRead(t, ".", goldenSMASettings), []byte(`"1000.00000000"`), []byte(`"2000.00000000"`), 1)
	if err := os.WriteFile(explicitConfig, alternate, 0644); err != nil {
		t.Fatal(err)
	}
	copy := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "paper")
		if err := os.CopyFS(p, os.DirFS(r.out)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct{ name, field, value string }{
		{"来源", "source", "fixture"},
		{"市场", "market", "SIM"},
		{"标的", "instrument", "ETH-USDT"},
		{"基础资产单位", "base_unit", "ETH"},
	} {
		t.Run("改清单的"+tc.name, func(t *testing.T) {
			p := copy(t)
			d := gapDoc(t, p, "capture/dataset.json")
			d[tc.field] = tc.value
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p, "capture/dataset.json"), b, 0644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "replay")
			_, err = replayCapture(filepath.Join(p, "capture"), explicitConfig, out, outdir.OSFS{})
			if gapCode(err) != 2 {
				t.Fatalf("改写清单的 %s 之后应退出 2，实际 exit=%d err=%v", tc.field, gapCode(err), err)
			}
			var fl *flagged
			if !errors.As(err, &fl) || fl.flag != "--capture" {
				t.Fatalf("应归因到 --capture: %v", err)
			}
			if _, statErr := os.Stat(out); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("不应创建输出目录: %v", statErr)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{"删start", func(t *testing.T, p string) {
			if err := os.Remove(filepath.Join(p, "capture/start.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"改start的来源", func(t *testing.T, p string) {
			path := filepath.Join(p, "capture/start.json")
			if err := os.WriteFile(path, bytes.Replace(gapRead(t, p, "capture/start.json"), []byte("okx-paper"), []byte("fixture"), 1), 0644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reference, changed := copy(t), copy(t)
			tc.mutate(t, changed)
			refOut, out := filepath.Join(t.TempDir(), "replay"), filepath.Join(t.TempDir(), "replay")
			if _, err := replayCapture(filepath.Join(reference, "capture"), explicitConfig, refOut, outdir.OSFS{}); err != nil {
				t.Fatalf("对照组: %v", err)
			}
			if _, err := replayCapture(filepath.Join(changed, "capture"), explicitConfig, out, outdir.OSFS{}); gapCode(err) != 0 {
				t.Fatalf("有清单时不应再读 start.json，实际 err=%v", err)
			}
			for _, name := range []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "summary.json", "report.html"} {
				if !bytes.Equal(gapRead(t, refOut, name), gapRead(t, out, name)) {
					t.Errorf("%s 与对照组不同", name)
				}
			}
		})
	}
}
