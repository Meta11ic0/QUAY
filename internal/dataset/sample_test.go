package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goldenSHA = "650cc9f7ee0df235658aa896e91d458dc522d1b5f244b575674dd94ca21f22bd"

func TestEmbeddedMatchesTestdata(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "bars.csv"))
	if err != nil {
		t.Fatalf("读取 testdata 失败: %v（请确认已执行 cp testdata/golden/bars.csv 相关流程）", err)
	}
	if !bytes.Equal(raw, embeddedSample) {
		t.Fatal("嵌入 sample.csv 与 testdata/golden/bars.csv 字节不一致（改黄金样本须同步两处）")
	}
	if bytes.IndexByte(raw, '\r') >= 0 {
		t.Fatal("黄金样本含 CR 字节")
	}
	if len(raw) != 620 {
		t.Fatalf("黄金样本长度 = %d, want 620", len(raw))
	}
	if goldenSampleSHA256 != goldenSHA {
		t.Fatalf("黄金样本指纹 = %s, want %s", goldenSampleSHA256, goldenSHA)
	}
}

func TestCreateSampleFields(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ds")
	if err := CreateSample(dir); err != nil {
		t.Fatalf("CreateSample 意外失败: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || names[0] != "bars.csv" || names[1] != "dataset.json" {
		t.Fatalf("成功目录应恰好含 bars.csv 与 dataset.json，得到 %v", names)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "dataset.json"))
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("dataset.json 解码失败: %v", err)
	}
	want := Metadata{
		SchemaVersion: 1, Source: "fixture", Market: "fixture-spot",
		Instrument: "BTC-USDT", BaseUnit: "BTC", QuoteUnit: "USDT",
		BarMS: 60000, FromMS: 1735689600000, ToMS: 1735689900000,
		RowCount: 5, TimeMode: "historical-close", GapPolicy: "dense",
		MissingCount: 0, DuplicatesIgnored: 0, UnconfirmedSkipped: 0,
		BarsSHA256: goldenSHA,
	}
	if m != want {
		t.Fatalf("dataset.json 字段不符:\n got %+v\nwant %+v", m, want)
	}
}

func TestCreateSampleRepeatable(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b")
	if err := CreateSample(a); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base) // 换工作目录后生成仍一致（embed 与 CWD 无关）。
	if err := CreateSample(b); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bars.csv", "dataset.json"} {
		x, _ := os.ReadFile(filepath.Join(a, name))
		y, _ := os.ReadFile(filepath.Join(b, name))
		if !bytes.Equal(x, y) {
			t.Fatalf("%s 两次生成字节不一致", name)
		}
	}
}

func TestCreateSampleDirErrors(t *testing.T) {
	base := t.TempDir()
	existing := filepath.Join(base, "ds")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	err := CreateSample(existing)
	var ioErr *IOError
	if !errors.As(err, &ioErr) {
		t.Fatalf("目录已存在应为 *IOError（退出 4），得到 %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "已存在") || !strings.Contains(err.Error(), "重试") {
		t.Fatalf("目录已存在文案须含原因与换目录指引: %v", err)
	}
	err = CreateSample(filepath.Join(base, "no-such-parent", "ds"))
	if !errors.As(err, &ioErr) {
		t.Fatalf("父目录不存在的应归 4，得到 %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "父目录不存在") || !strings.Contains(err.Error(), "请先创建") {
		t.Fatalf("父目录不存在文案须含原因与指引: %v", err)
	}
}

func TestLoadGoldenOK(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ds")
	if err := CreateSample(dir); err != nil {
		t.Fatal(err)
	}
	before := dirSnapshot(t, dir)
	ds, err := Load(dir)
	if err != nil {
		t.Fatalf("Load 黄金样本失败: %v", err)
	}
	if len(ds.Bars) != 5 || ds.Meta.Source != "fixture" {
		t.Fatalf("Load 结果异常: %+v", ds.Meta)
	}
	after := dirSnapshot(t, dir)
	if before != after {
		t.Fatal("validate 须只读：目录内容被修改")
	}
}

func dirSnapshot(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		b.WriteString(e.Name())
		b.WriteRune(':')
		b.Write(raw)
		b.WriteRune(';')
	}
	return b.String()
}
