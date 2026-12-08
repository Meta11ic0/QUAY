package dataset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
)

const (
	CaptureCompleted   = "completed"
	CaptureInterrupted = "interrupted"
	CaptureRecovered   = "recovered_prefix"

	maxCaptureCSV  = 128 << 20
	maxCaptureJSON = 64 << 10
)

// CaptureIdentity contains the fixed dataset fields recorded before connecting.
type CaptureIdentity struct {
	SchemaVersion int    `json:"schema_version"`
	Source        string `json:"source"`
	Market        string `json:"market"`
	Instrument    string `json:"instrument"`
	BaseUnit      string `json:"base_unit"`
	QuoteUnit     string `json:"quote_unit"`
	BarMS         int64  `json:"bar_ms"`
	TimeMode      string `json:"time_mode"`
	GapPolicy     string `json:"gap_policy"`
}

var captureIdentity = CaptureIdentity{SchemaVersionCurrent, SourceOKXPaper, "SPOT", "BTC-USDT",
	"BTC", "USDT", domain.BarMs, TimeModeRecorded, GapPolicyDense}

// CaptureMetadata returns the identity shared by the initial run and its final dataset.
func CaptureMetadata() Metadata {
	id := captureIdentity
	return Metadata{SchemaVersion: id.SchemaVersion, Source: id.Source, Market: id.Market,
		Instrument: id.Instrument, BaseUnit: id.BaseUnit, QuoteUnit: id.QuoteUnit,
		BarMS: id.BarMS, TimeMode: id.TimeMode, GapPolicy: id.GapPolicy}
}

type captureManifest struct {
	Metadata
	Status     string `json:"capture_status"`
	StopReason string `json:"stop_reason"`
}

type Capture struct {
	Dataset
	Status     string
	StopReason string
}

func validCaptureStop(status, reason string) bool {
	switch status {
	case CaptureCompleted:
		return reason == "max_bars_reached"
	case CaptureInterrupted:
		switch reason {
		case "user_interrupted", "upstream_interrupted", "data_error", "io_error", "internal_error":
			return true
		}
	}
	return false
}

// ReadCaptureJSON reads a bounded JSON file for capture replay.
func ReadCaptureJSON(path string) ([]byte, error) {
	raw, err := readCaptureFile(path, maxCaptureJSON)
	if err != nil {
		return nil, captureReadError(err, filepath.Base(path))
	}
	return raw, nil
}

func readCaptureFile(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, inputErrorf("%s: 须为普通文件", filepath.Base(path))
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, inputErrorf("%s: 文件超过 %d 字节", filepath.Base(path), limit)
	}
	return raw, nil
}

func captureReadError(err error, name string) error {
	var input *InputError
	if errors.As(err, &input) {
		return input
	}
	return classifyPathError(err, name)
}

// LoadCapture verifies a finalized capture or recovers a continuous CSV prefix
// when dataset.json itself is absent.
func LoadCapture(dir string) (*Capture, error) {
	path := filepath.Join(dir, "dataset.json")
	manifest, err := readCaptureFile(path, maxCaptureJSON)
	recoverPrefix := errors.Is(err, os.ErrNotExist)
	if recoverPrefix {
		// A dangling link still occupies the manifest path.
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			if statErr != nil {
				return nil, captureReadError(statErr, "dataset.json")
			}
			return nil, inputErrorf("dataset.json: 清单链接无有效目标")
		}
	}
	if err != nil && !recoverPrefix {
		return nil, captureReadError(err, "dataset.json")
	}

	var meta Metadata
	status, stop := CaptureRecovered, ""
	if recoverPrefix {
		if _, err := os.Lstat(filepath.Join(dir, "recovery-blocked")); err == nil {
			return nil, inputErrorf("bars.csv: 此录制未能恢复最后同步位置")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, captureReadError(err, "recovery-blocked")
		}
		if err := checkCaptureStart(dir); err != nil {
			return nil, err
		}
		meta = CaptureMetadata()
	} else {
		meta, status, stop, err = decodeCaptureManifest(manifest)
		if err != nil {
			return nil, err
		}
	}
	raw, err := readCaptureFile(filepath.Join(dir, "bars.csv"), maxCaptureCSV)
	if err != nil {
		return nil, captureReadError(err, "bars.csv")
	}
	if recoverPrefix && len(raw) > 0 && raw[len(raw)-1] != '\n' {
		i := bytes.LastIndexByte(raw, '\n')
		raw = raw[:i+1]
	}
	if !recoverPrefix && (!bytes.HasSuffix(raw, []byte("\n")) || SHA256Hex(raw) != meta.BarsSHA256) {
		return nil, inputErrorf("dataset.json: bars_sha256 或 bars.csv 行尾与完整录制不符")
	}
	bars, err := parseBarsLines(raw)
	if err != nil {
		return nil, inputErrorf("%v", err)
	}
	if recoverPrefix {
		meta.FromMS, meta.ToMS = bars[0].OpenTimeMS, bars[len(bars)-1].CloseTimeMS
		meta.RowCount, meta.BarsSHA256 = int64(len(bars)), SHA256Hex(raw)
	}
	if err := validateCaptureBars(meta, bars); err != nil {
		return nil, err
	}
	return &Capture{Dataset: Dataset{Meta: meta, Bars: bars}, Status: status, StopReason: stop}, nil
}

func checkCaptureStart(dir string) error {
	raw, err := ReadCaptureJSON(filepath.Join(dir, "start.json"))
	if err != nil {
		return err
	}
	schema := domain.Schema{"": {"schema_version", "source", "market", "instrument", "base_unit", "quote_unit", "bar_ms", "time_mode", "gap_policy"}}
	if err := domain.WalkStrict(raw, schema.Accept); err != nil {
		return inputErrorf("start.json: %v", err)
	}
	var id CaptureIdentity
	if err := json.Unmarshal(raw, &id); err != nil || id != captureIdentity {
		return inputErrorf("start.json: 实时数据集身份无效")
	}
	return nil
}

func decodeCaptureManifest(raw []byte) (Metadata, string, string, error) {
	accept := func(path, key string) bool {
		return path == "" && (key == "capture_status" || key == "stop_reason" || metadataSchema.Accept(path, key))
	}
	if err := domain.WalkStrict(raw, accept); err != nil {
		return Metadata{}, "", "", inputErrorf("dataset.json: %v", err)
	}
	fields, err := domain.Fields(raw)
	if err != nil {
		return Metadata{}, "", "", inputErrorf("dataset.json: %v", err)
	}
	status, _ := domain.DecodeString(fields["capture_status"])
	stop, _ := domain.DecodeString(fields["stop_reason"])
	if !validCaptureStop(status, stop) {
		return Metadata{}, "", "", inputErrorf("dataset.json: 录制状态和终止原因无效")
	}
	delete(fields, "capture_status")
	delete(fields, "stop_reason")
	stripped, err := json.Marshal(fields)
	if err != nil {
		return Metadata{}, "", "", inputErrorf("dataset.json: %v", err)
	}
	meta, err := decodeMetadata(stripped)
	if err != nil {
		return Metadata{}, "", "", inputErrorf("%v", err)
	}
	want := CaptureMetadata()
	if meta.SchemaVersion != want.SchemaVersion || meta.Source != want.Source || meta.Market != want.Market ||
		meta.Instrument != want.Instrument || meta.BaseUnit != want.BaseUnit || meta.QuoteUnit != want.QuoteUnit ||
		meta.BarMS != want.BarMS || meta.TimeMode != want.TimeMode || meta.GapPolicy != want.GapPolicy {
		return Metadata{}, "", "", inputErrorf("dataset.json: 实时数据集身份无效")
	}
	if err := meta.validateEnums(); err != nil {
		return Metadata{}, "", "", inputErrorf("%v", err)
	}
	return meta, status, stop, nil
}

func validateCaptureBars(meta Metadata, bars []domain.Candle) error {
	if err := validateAgainstMeta(meta, bars); err != nil {
		return err
	}
	var prev int64
	for i, bar := range bars {
		want := max(bar.ReceivedAtMS, bar.CloseTimeMS, prev)
		if bar.AvailableAtMS != want {
			return inputErrorf("bars.csv:%d: available_at_ms 须为 %d，得到 %d", i+2, want, bar.AvailableAtMS)
		}
		prev = bar.AvailableAtMS
	}
	return nil
}

// CaptureFile is the append and rollback surface for bars.csv.
type CaptureFile interface {
	io.WriteCloser
	Sync() error
	Truncate(int64) error
}

type CaptureWriter struct {
	fs      outdir.FS
	dir     string
	file    CaptureFile
	digest  hash.Hash
	offset  int64
	frames  int
	rows    int
	blocked error
}

// OpenCapture initializes the durable capture start under an exclusively created run directory.
func OpenCapture(fs outdir.FS, dir string, open func(string) (CaptureFile, error)) (*CaptureWriter, error) {
	for _, name := range []string{dir, filepath.Join(dir, "raw")} {
		if err := fs.Mkdir(name); err != nil {
			return nil, captureWriteError(name, err)
		}
	}
	start, err := domain.EncodeJSON(captureIdentity)
	if err != nil {
		return nil, err
	}
	startPath := filepath.Join(dir, "start.json")
	if err := fs.WriteFile(startPath, start); err != nil {
		return nil, captureWriteError(startPath, err)
	}
	if open == nil {
		open = func(path string) (CaptureFile, error) {
			return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		}
	}
	path := filepath.Join(dir, "bars.csv")
	f, err := open(path)
	if err != nil {
		return nil, captureWriteError(path, err)
	}
	w := &CaptureWriter{fs: fs, dir: dir, file: f, digest: sha256.New()}
	if err := w.writeLine([]byte(strings.Join(barsHeader, ",") + "\n")); err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

func captureWriteError(name string, err error) error {
	return domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, name, "写入录制 %s 失败：%v", name, err)
}

// Rows 返回已写入并同步的 K 线行数：写失败的行会回滚，不计入。
func (w *CaptureWriter) Rows() int { return w.rows }

// Append archives a frame once, then synchronizes its next accepted row.
func (w *CaptureWriter) Append(received int64, body []byte, bar domain.Candle, first bool) error {
	if w.blocked != nil {
		return w.blocked
	}
	if first {
		raw, err := domain.EncodeJSON(struct {
			Received int64  `json:"received_at_ms"`
			Body     string `json:"body"`
		}{received, string(body)})
		if err != nil {
			return captureWriteError("raw", err)
		}
		path := filepath.Join(w.dir, "raw", fmt.Sprintf("%06d.json", w.frames+1))
		if err := w.fs.WriteFile(path, raw); err != nil {
			return captureWriteError(path, err)
		}
		w.frames++
	}
	line := fmt.Appendf(nil, "%d,%d,%d,%d,%s,%s,%s,%s,%s\n", bar.OpenTimeMS, bar.CloseTimeMS,
		bar.AvailableAtMS, bar.ReceivedAtMS, bar.Open, bar.High, bar.Low, bar.Close, bar.Volume)
	if err := w.writeLine(line); err != nil {
		return err
	}
	w.rows++
	return nil
}

func (w *CaptureWriter) writeLine(line []byte) error {
	path := filepath.Join(w.dir, "bars.csv")
	if w.offset+int64(len(line)) > maxCaptureCSV {
		return captureWriteError(path, fmt.Errorf("录制超过 %d 字节上限", maxCaptureCSV))
	}
	n, err := w.file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = w.file.Sync()
	}
	if err != nil {
		rollback := w.file.Truncate(w.offset)
		if rollback == nil {
			rollback = w.file.Sync()
		}
		if rollback != nil {
			w.blocked = captureWriteError(path, rollback)
			err = fmt.Errorf("%v；恢复到上次同步位置失败：%w", err, rollback)
		}
		return captureWriteError(path, err)
	}
	w.offset += int64(n)
	w.digest.Write(line)
	return nil
}

// Finish closes the CSV, verifies the synchronized prefix, then publishes the manifest.
func (w *CaptureWriter) Finish(status, stop string, duplicates, unconfirmed int) (*Capture, error) {
	if err := w.file.Close(); err != nil {
		return nil, captureWriteError(filepath.Join(w.dir, "bars.csv"), err)
	}
	if w.blocked != nil {
		return nil, w.blockRecovery(w.blocked)
	}
	if w.rows == 0 {
		return nil, nil
	}
	path := filepath.Join(w.dir, "bars.csv")
	raw, err := readCaptureFile(path, maxCaptureCSV)
	if err != nil {
		return nil, captureWriteError(path, err)
	}
	digest := SHA256Hex(raw)
	if int64(len(raw)) != w.offset || digest != hex.EncodeToString(w.digest.Sum(nil)) {
		return nil, w.blockRecovery(captureWriteError(path, fmt.Errorf("文件长度或指纹与同步内容不符")))
	}
	bars, err := parseBarsLines(raw)
	if err != nil {
		return nil, w.blockRecovery(captureWriteError(path, err))
	}
	meta := CaptureMetadata()
	meta.FromMS, meta.ToMS = bars[0].OpenTimeMS, bars[len(bars)-1].CloseTimeMS
	meta.RowCount, meta.BarsSHA256 = int64(w.rows), digest
	meta.DuplicatesIgnored, meta.UnconfirmedSkipped = int64(duplicates), int64(unconfirmed)
	if err := validateCaptureBars(meta, bars); err != nil {
		return nil, w.blockRecovery(captureWriteError(path, err))
	}
	if !validCaptureStop(status, stop) {
		return nil, captureWriteError(path, fmt.Errorf("录制状态和终止原因无效"))
	}
	manifest, err := domain.EncodeJSON(captureManifest{meta, status, stop})
	if err != nil {
		return nil, err
	}
	path = filepath.Join(w.dir, "dataset.json")
	if err := w.fs.WriteFile(path, manifest); err != nil {
		return nil, captureWriteError(path, err)
	}
	return &Capture{Dataset: Dataset{Meta: meta, Bars: bars}, Status: status, StopReason: stop}, nil
}

// blockRecovery keeps a known bad prefix from being mistaken for a crash tail.
func (w *CaptureWriter) blockRecovery(cause error) error {
	path := filepath.Join(w.dir, "recovery-blocked")
	if err := w.fs.WriteFile(path, []byte("bars.csv 与已同步的内容不符\n")); err != nil {
		bars := filepath.Join(w.dir, "bars.csv")
		if renameErr := os.Rename(bars, filepath.Join(w.dir, "bars.unverified.csv")); renameErr != nil {
			return errors.Join(cause, captureWriteError(path, err), captureWriteError(bars, renameErr))
		}
	}
	return cause
}
