package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
)

type failingCaptureFile struct {
	*os.File
	syncs      int
	noRollback bool
}

func (f *failingCaptureFile) Sync() error {
	f.syncs++
	if f.syncs == 3 {
		return errors.New("injected Sync failure")
	}
	return f.File.Sync()
}

func (f *failingCaptureFile) Truncate(n int64) error {
	if f.noRollback {
		return errors.New("injected Truncate failure")
	}
	return f.File.Truncate(n)
}

func sampleCaptureBar(open int64) domain.Candle {
	return domain.Candle{
		OpenTimeMS: open, CloseTimeMS: open + domain.BarMs,
		AvailableAtMS: open + domain.BarMs + 123, ReceivedAtMS: open + domain.BarMs + 123,
		Open: 100, High: 100, Low: 100, Close: 100, Volume: 100,
	}
}

func TestCaptureSyncFailure(t *testing.T) {
	for _, noRollback := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "capture")
		w, err := OpenCapture(outdir.OSFS{}, dir, func(name string) (CaptureFile, error) {
			f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			return &failingCaptureFile{File: f, noRollback: noRollback}, err
		})
		if err != nil {
			t.Fatal(err)
		}
		bar := sampleCaptureBar(0)
		if err := w.Append(bar.ReceivedAtMS, []byte(" { \"raw\" : 1 } "), bar, true); err != nil {
			t.Fatal(err)
		}
		bar = sampleCaptureBar(domain.BarMs)
		if err := w.Append(bar.ReceivedAtMS, nil, bar, false); err == nil {
			t.Fatal("second row accepted despite Sync failure")
		}
		_, finishErr := w.Finish(CaptureInterrupted, "io_error", 0, 0)
		got, loadErr := LoadCapture(dir)
		if noRollback {
			if finishErr == nil || loadErr == nil {
				t.Fatalf("rollback failure must block recovery: finish=%v load=%v", finishErr, loadErr)
			}
			if _, err := os.Stat(filepath.Join(dir, "dataset.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dataset manifest exists: %v", err)
			}
		} else if finishErr != nil || loadErr != nil || len(got.Bars) != 1 || got.Status != CaptureInterrupted {
			t.Fatalf("did not keep one synchronized row: cap=%+v finish=%v load=%v", got, finishErr, loadErr)
		}
	}
}

func TestCaptureRecoversOnlyWithoutManifest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "capture")
	w, err := OpenCapture(outdir.OSFS{}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	bar := sampleCaptureBar(0)
	if err := w.Append(bar.ReceivedAtMS, []byte("{}"), bar, true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Finish(CaptureCompleted, "max_bars_reached", 0, 0); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bars.csv")
	prefix, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write := func(extra string) {
		t.Helper()
		if err := os.WriteFile(path, bytes.Join([][]byte{prefix, []byte(extra)}, nil), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("half")
	if _, err := LoadCapture(dir); err == nil {
		t.Fatal("tampered finalized manifest accepted")
	}
	if err := os.Remove(filepath.Join(dir, "dataset.json")); err != nil {
		t.Fatal(err)
	}
	recovered, err := LoadCapture(dir)
	if err != nil || len(recovered.Bars) != 1 || recovered.Status != CaptureRecovered || recovered.Meta.BarsSHA256 != SHA256Hex(prefix) {
		t.Fatalf("recovered = %+v, %v", recovered, err)
	}
	write("bad,complete,row\n")
	if _, err := LoadCapture(dir); err == nil {
		t.Fatal("invalid complete row accepted")
	}
}

// 有清单时把关的是 dataset.json 的身份：录制完成后改写清单里的身份字段，每一处都要被拒绝。
func TestCaptureManifestIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "capture")
	w, err := OpenCapture(outdir.OSFS{}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	bar := sampleCaptureBar(0)
	if err := w.Append(bar.ReceivedAtMS, []byte("{}"), bar, true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Finish(CaptureCompleted, "max_bars_reached", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCapture(dir); err != nil {
		t.Fatalf("未改动的清单应能读回: %v", err)
	}
	original, err := os.ReadFile(filepath.Join(dir, "dataset.json"))
	if err != nil {
		t.Fatal(err)
	}
	// 每个身份字段换成一个本身合法、但不是实时录制身份的值。
	for _, tc := range []struct{ field, value string }{
		{"source", "fixture"},
		{"market", "SIM"},
		{"instrument", "ETH-USDT"},
		{"base_unit", "ETH"},
		{"quote_unit", "USDC"},
		{"time_mode", TimeModeHistorical},
		{"gap_policy", GapPolicySparse},
	} {
		t.Run(tc.field, func(t *testing.T) {
			var fields map[string]any
			if err := json.Unmarshal(original, &fields); err != nil {
				t.Fatal(err)
			}
			fields[tc.field] = tc.value
			changed, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "dataset.json"), changed, 0644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.WriteFile(filepath.Join(dir, "dataset.json"), original, 0644); err != nil {
					t.Error(err)
				}
			})
			_, err = LoadCapture(dir)
			if err == nil || !strings.Contains(err.Error(), "实时数据集身份无效") {
				t.Fatalf("改写 %s 之后应报清单身份无效，实际 err=%v", tc.field, err)
			}
		})
	}
	if _, err := LoadCapture(dir); err != nil {
		t.Fatalf("还原之后应能读回: %v", err)
	}
}

func TestCaptureWriterRejectsChangedSynchronizedBytes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "capture")
	w, err := OpenCapture(outdir.OSFS{}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	bar := sampleCaptureBar(0)
	if err := w.Append(bar.ReceivedAtMS, []byte("{}"), bar, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bars.csv")
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(old, []byte("0.00000100\n"), []byte("0.00000200\n"), 1)
	if bytes.Equal(old, changed) {
		t.Fatal("failed to construct a changed valid row")
	}
	if err := os.WriteFile(path, changed, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Finish(CaptureCompleted, "max_bars_reached", 0, 0); err == nil {
		t.Fatal("wrote a manifest for modified data")
	}
	if _, err := LoadCapture(dir); err == nil {
		t.Fatal("recovered a prefix known to differ from synchronized data")
	}
}
