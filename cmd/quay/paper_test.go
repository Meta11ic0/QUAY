package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/report"
	"example.com/quay/internal/source/okx"
	"github.com/coder/websocket"
)

func TestPaperCaptureReplay(t *testing.T) {
	for _, tc := range []struct {
		name                string
		n                   int
		code                int
		status, stop, order string
		fs                  outdir.FS
	}{
		{"定额", 4, 0, dataset.CaptureCompleted, "max_bars_reached", ",filled,,", outdir.OSFS{}},
		{"断线", 2, 3, dataset.CaptureInterrupted, "upstream_interrupted", ",cancelled,session_interrupted,", outdir.OSFS{}},
		{"报告发布失败", 4, 4, dataset.CaptureCompleted, "max_bars_reached", ",filled,,", failPaperReport{}},
		{"断线前零根", 0, 3, "", "", "", outdir.OSFS{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := int64(1_735_689_600_000)
			rows := make([]string, 0, tc.n)
			for i := range tc.n {
				p := 100 + 10*i
				rows = append(rows, fmt.Sprintf(`["%d","%d","%d","%d","%d","1","1","100","1"]`,
					start+int64(i)*domain.BarMs, p, p, p, p))
			}
			raw := `{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[` + strings.Join(rows, ",") + "]}"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept: %v", err)
					return
				}
				defer c.CloseNow()
				_, _, err = c.Read(r.Context())
				if err != nil {
					t.Errorf("subscribe: %v", err)
					return
				}
				for _, msg := range []string{
					`{"event":"subscribe","id":"paper1","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`, raw,
				} {
					if err := c.Write(r.Context(), websocket.MessageText, []byte(msg)); err != nil {
						t.Errorf("write: %v", err)
						return
					}
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			root := t.TempDir()
			paper, replay := filepath.Join(root, "paper"), filepath.Join(root, "replay")
			in := paperInput{out: paper, configPath: goldenSMASettings, fs: tc.fs,
				stream: okx.LiveInput{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), MaxBars: 4,
					Now: func() time.Time { return time.UnixMilli(start + domain.BarMs + 123) }, Timer: clock.NewTimer},
			}
			_, _, err := in.run(ctx)
			code := 0
			if err != nil {
				code = domain.ExitCodeOf(err)
			}
			if code != tc.code {
				t.Fatalf("paper = %d, %v", code, err)
			}

			stop := "max_bars_reached"
			status := "completed"
			if tc.code == 3 {
				stop, status = "upstream_interrupted", "interrupted"
			}
			if tc.code == 4 {
				stop, status = "io_error", "failed"
			}
			gapField(t, gapDoc(t, paper, "summary.json"), "status", status)
			gapField(t, gapDoc(t, paper, "summary.json"), "stop_reason", stop)
			if tc.code != 0 {
				gapField(t, gapDoc(t, paper, "failure.json"), "exit_code", float64(tc.code))
			} else {
				gapMissing(t, paper, "failure.json")
			}
			entries, err := os.ReadDir(paper)
			if err != nil {
				t.Fatal(err)
			}
			wantFiles := map[string]bool{"capture": true, "run.json": true, "summary.json": true, "signals.csv": true, "orders.csv": true, "fills.csv": true, "equity.csv": true}
			if tc.n > 0 && tc.code != 4 {
				wantFiles["report.html"] = true
			}
			if tc.code != 0 {
				wantFiles["failure.json"] = true
			}
			for _, entry := range entries {
				if !wantFiles[entry.Name()] {
					t.Errorf("unexpected file %s", entry.Name())
				}
				delete(wantFiles, entry.Name())
			}
			for name := range wantFiles {
				t.Errorf("missing file %s", name)
			}

			cap := filepath.Join(paper, "capture")
			if tc.n == 0 {
				if _, err := os.Stat(filepath.Join(cap, "dataset.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("零根生成了清单: %v", err)
				}
				return
			}
			if tc.code == 4 {
				raw, err := os.ReadFile(filepath.Join(paper, "summary.json"))
				if err != nil || !bytes.Contains(raw, []byte(`"status": "failed"`)) ||
					!bytes.Contains(raw, []byte(`"stop_reason": "io_error"`)) {
					t.Fatalf("报告写入失败未留下对应摘要: %s, %v", raw, err)
				}
			}
			captured, err := dataset.LoadCapture(cap)
			if err != nil || captured.Status != tc.status || captured.StopReason != tc.stop || len(captured.Bars) != tc.n {
				t.Fatalf("capture = %+v, %v", captured, err)
			}
			if _, err := replayCapture(cap, "", replay, outdir.OSFS{}); err != nil {
				t.Fatal(err)
			}
			read := func(dir, file string) []byte {
				t.Helper()
				raw, err := os.ReadFile(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			for _, name := range []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv"} {
				if !bytes.Equal(read(paper, name), read(replay, name)) {
					t.Errorf("%s differs", name)
				}
			}
			if !strings.Contains(string(read(replay, "orders.csv")), tc.order) {
				t.Errorf("orders did not contain %q", tc.order)
			}
			if sum := string(read(replay, "summary.json")); !strings.Contains(sum, `"status": "completed"`) {
				t.Errorf("replay summary: %s", sum)
			}
			if run := string(read(replay, "run.json")); !strings.Contains(run, tc.stop) || !strings.Contains(run, tc.status) {
				t.Errorf("replay run lacks original capture metadata: %s", run)
			}
		})
	}
}

type failPaperReport struct{ outdir.OSFS }

func (fs failPaperReport) WriteFile(name string, data []byte) error {
	if filepath.Base(name) == "report.html" {
		return errors.New("injected report failure")
	}
	return fs.OSFS.WriteFile(name, data)
}

func TestPaperWriteFailureTakesPrecedenceOverCancellation(t *testing.T) {
	write := domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, "dataset.json", "write failed")
	combined := errors.Join(write, context.Canceled)
	stop, _, _ := paperStop(combined)
	fault, code := paperFailure(combined)
	if paperCanceled(combined) || stop != report.StopIOError || fault != write || code != 4 {
		t.Fatalf("stop=%s fault=%v code=%d", stop, fault, code)
	}
	fault, code = paperFailure(context.Canceled)
	if !paperCanceled(context.Canceled) || fault.Reason != domain.ReasonUserInterrupted || code != 130 {
		t.Fatalf("cancel fault=%v code=%d", fault, code)
	}
}
