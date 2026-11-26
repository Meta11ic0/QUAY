package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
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

// sampleFault 断言 err 是本地读写故障（*domain.Fault，退出 4），原因码与位置如给定，
// 消息含 want 的每一段，返回该错误供进一步核对。
func sampleFault(t *testing.T, err error, reason, location string, want ...string) *domain.Fault {
	t.Helper()
	var fault *domain.Fault
	if !errors.As(err, &fault) || fault.Kind != domain.FaultIO || domain.ExitCodeOf(err) != 4 {
		t.Fatalf("应为 *domain.Fault（本地读写故障，退 4），得到 %T: %v", err, err)
	}
	if fault.Reason != reason {
		t.Errorf("原因码应为 %s，得到 %s", reason, fault.Reason)
	}
	if fault.Location != location {
		t.Errorf("Location 应为 %s，得到 %q", location, fault.Location)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("文案应含 %q: %q", w, err.Error())
		}
	}
	return fault
}

// 「目录已存在」与「父目录不存在」两类文案自 S1 起没有变。
func TestCreateSampleDirErrors(t *testing.T) {
	base := t.TempDir()
	existing := filepath.Join(base, "ds")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	sampleFault(t, CreateSample(existing), outdir.ReasonExists, existing, "已存在", "重试")
	dir := filepath.Join(base, "no-such-parent", "ds")
	sampleFault(t, CreateSample(dir), outdir.ReasonParentMissing, dir, "父目录不存在", "请先创建")
}

// 另外三类情境与 backtest 同文案（S4-1a 起统一）：路径被文件占用、悬空符号链接、父目录不可写。
// 失败时不写任何文件，原路径不动。
func TestCreateSampleDirErrorsMatchBacktest(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "nowhere"), link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	ro := filepath.Join(base, "ro")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	roDir := filepath.Join(ro, "ds")
	cases := []struct {
		desc   string
		dir    string
		reason string
		want   []string
		asRoot bool // root 不受目录权限限制，构造不出这种情境
	}{
		{"路径被文件占用", file, outdir.ReasonExists,
			[]string{"输出路径已被一个文件占用: " + file, "请换一个新的目录名（如追加 -2）重试"}, false},
		{"悬空符号链接", link, outdir.ReasonExists,
			[]string{"输出路径已存在: " + link, "请换一个新的目录名（如追加 -2）重试"}, false},
		{"父目录不可写", roDir, outdir.ReasonMkdir,
			[]string{"创建输出目录 " + roDir + " 失败", "permission denied"}, true},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			if c.asRoot && os.Geteuid() == 0 {
				t.Skip("root 不受目录权限限制")
			}
			fault := sampleFault(t, CreateSample(c.dir), c.reason, c.dir, c.want...)
			if strings.Contains(fault.Message, "\n") && c.reason != outdir.ReasonExists {
				t.Errorf("这类失败只有一行说明: %q", fault.Message)
			}
		})
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "keep me" {
		t.Errorf("原文件被改动: %q %v", got, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("原符号链接被改动: %v %v", fi, err)
	}
	if _, err := os.Lstat(roDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("不应在不可写的父目录下留下任何东西: %v", err)
	}
}

// sampleFS 是 dataset 测试里的小假文件系统：目录总能建出来，可在第 n 次写入或清理时失败。
type sampleFS struct {
	calls  []string
	writes int
	failAt int
	rmErr  error
}

func (f *sampleFS) Mkdir(string) error {
	f.calls = append(f.calls, "mkdir")
	return nil
}

func (f *sampleFS) Stat(string) (fs.FileInfo, error) { return nil, os.ErrNotExist }

func (f *sampleFS) WriteFile(name string, _ []byte) error {
	f.writes++
	f.calls = append(f.calls, "write:"+filepath.Base(name))
	if f.writes == f.failAt {
		return errors.New("disk full")
	}
	return nil
}

func (f *sampleFS) Remove(string) error {
	f.calls = append(f.calls, "remove")
	return nil
}

func (f *sampleFS) RemoveAll(string) error {
	f.calls = append(f.calls, "remove-all")
	return f.rmErr
}

// 经注入的文件操作发布：建目录后先写 bars.csv，再写 dataset.json，没有别的调用。
func TestCreateSamplePublishOrder(t *testing.T) {
	f := &sampleFS{}
	if err := createSample(f, "/o/ds"); err != nil {
		t.Fatalf("应成功: %v", err)
	}
	if got, want := strings.Join(f.calls, ","), "mkdir,write:bars.csv,write:dataset.json"; got != want {
		t.Fatalf("调用序列不符:\n got %s\nwant %s", got, want)
	}
}

// 写入失败：退 4、原因码 out_write、位置是失败的文件、消息点名文件并说明目录已清理；
// 失败后不再写下一个文件。清理失败时如实说明。
func TestCreateSampleWriteFailure(t *testing.T) {
	cases := []struct {
		failAt   int
		rmErr    error
		location string
		message  string
		calls    string
	}{
		{1, nil, "/o/ds/bars.csv", "写入 bars.csv 失败: disk full\n已删除不完整的输出目录 /o/ds，修正后可用同一目录名重试",
			"mkdir,write:bars.csv,remove-all"},
		{2, nil, "/o/ds/dataset.json", "写入 dataset.json 失败: disk full\n已删除不完整的输出目录 /o/ds，修正后可用同一目录名重试",
			"mkdir,write:bars.csv,write:dataset.json,remove-all"},
		{1, errors.New("device busy"), "/o/ds/bars.csv", "写入 bars.csv 失败: disk full\n清理输出目录 /o/ds 失败: device busy，请手动删除",
			"mkdir,write:bars.csv,remove-all"},
	}
	for _, c := range cases {
		t.Run(filepath.Base(c.location)+fmtSuffix(c.failAt, c.rmErr), func(t *testing.T) {
			f := &sampleFS{failAt: c.failAt, rmErr: c.rmErr}
			fault := sampleFault(t, createSample(f, "/o/ds"), outdir.ReasonWrite, c.location)
			if fault.Message != c.message {
				t.Errorf("消息不符:\n got %q\nwant %q", fault.Message, c.message)
			}
			if got := strings.Join(f.calls, ","); got != c.calls {
				t.Errorf("调用序列不符:\n got %s\nwant %s", got, c.calls)
			}
		})
	}
}

func fmtSuffix(failAt int, rmErr error) string {
	if rmErr != nil {
		return "：清理失败"
	}
	return fmt.Sprintf("：第 %d 次写入失败", failAt)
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
