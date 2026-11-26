package outdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/domain"
)

// sevenNames 是写入测试用的七个文件名，与 report 的成功运行名集同值。
// 这里给一份本地清单：outdir 不知道文件名的含义，它的测试也不该依赖 report。
var sevenNames = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "report.html", "summary.json"}

// fakeFS 是记录调用序列的假文件系统：哪些路径已存在、第几次写入失败、清理是否失败，都可指定。
type fakeFS struct {
	exists   map[string]bool // 已存在的路径，isDir 说明它是目录还是文件
	isDir    map[string]bool
	dangling map[string]bool // 已占用但查不到属性（悬空的符号链接）
	failAt   int             // 第几次写入失败（从 1 起），0 表示都不失败
	mkdirErr error           // 建目录的其他错误（已存在与父目录不存在之外的情形）
	rmErr    error           // RemoveAll 返回的错误
	calls    []string        // 调用序列，形如 mkdir:/o/x、write:/o/x/run.json、remove:/o/x
	data     map[string][]byte
}

func newFakeFS() *fakeFS {
	return &fakeFS{exists: map[string]bool{}, isDir: map[string]bool{}, dangling: map[string]bool{}, data: map[string][]byte{}}
}

func (f *fakeFS) Mkdir(name string) error {
	f.calls = append(f.calls, "mkdir:"+name)
	if f.exists[name] {
		return os.ErrExist
	}
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	if !f.isDir[filepath.Dir(name)] {
		return os.ErrNotExist
	}
	f.exists[name], f.isDir[name] = true, true
	return nil
}

func (f *fakeFS) Stat(name string) (fs.FileInfo, error) {
	if !f.exists[name] || f.dangling[name] {
		return nil, os.ErrNotExist
	}
	return fakeInfo{dir: f.isDir[name]}, nil
}

func (f *fakeFS) WriteFile(name string, data []byte) error {
	f.calls = append(f.calls, "write:"+name)
	if len(f.data)+1 == f.failAt {
		return errors.New("disk full")
	}
	f.data[name] = append([]byte(nil), data...)
	return nil
}

func (f *fakeFS) Remove(name string) error {
	f.calls = append(f.calls, "rm:"+name)
	if !f.exists[name] || f.isDir[name] {
		return os.ErrNotExist
	}
	delete(f.exists, name)
	delete(f.data, name)
	return nil
}

func (f *fakeFS) RemoveAll(name string) error {
	f.calls = append(f.calls, "remove:"+name)
	return f.rmErr
}

type fakeInfo struct{ dir bool }

func (i fakeInfo) Name() string       { return "x" }
func (i fakeInfo) Size() int64        { return 0 }
func (i fakeInfo) Mode() fs.FileMode  { return 0 }
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.dir }
func (i fakeInfo) Sys() any           { return nil }

// sevenFiles 是一组用于写入测试的七个文件，内容互不相同。
func sevenFiles() (files []File, last File) {
	for i, name := range sevenNames[:6] {
		files = append(files, File{Name: name, Data: []byte(strings.Repeat("x", i+1))})
	}
	return files, File{Name: sevenNames[6], Data: []byte("summary")}
}

// CreateDir 的三种失败各有原因码与文案，文案说清那里是什么。
func TestCreateDirErrors(t *testing.T) {
	cases := []struct {
		desc   string
		setup  func(f *fakeFS)
		reason string
		want   []string
	}{
		{"目录已存在", func(f *fakeFS) { f.exists["/o/x"], f.isDir["/o/x"] = true, true },
			"out_exists", []string{"输出目录已存在: /o/x", "请换一个新的目录名（如追加 -2）重试"}},
		{"路径被文件占用", func(f *fakeFS) { f.exists["/o/x"] = true },
			"out_exists", []string{"输出路径已被一个文件占用: /o/x", "请换一个新的目录名（如追加 -2）重试"}},
		{"悬空的符号链接", func(f *fakeFS) { f.exists["/o/x"], f.dangling["/o/x"] = true, true },
			"out_exists", []string{"输出路径已存在: /o/x"}},
		{"父目录不存在", func(f *fakeFS) {},
			"out_parent_missing", []string{"父目录不存在: /no/parent", "请先创建父目录，或改用已存在父目录下的新目录名"}},
		{"建目录因其他原因失败", func(f *fakeFS) { f.mkdirErr = fs.ErrPermission },
			"out_mkdir", []string{"创建输出目录 /o/x 失败", "permission denied"}},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			f := newFakeFS()
			f.exists["/o"], f.isDir["/o"] = true, true
			c.setup(f)
			dir := "/o/x"
			if c.reason == "out_parent_missing" {
				dir = "/no/parent/x"
			}
			err := CreateDir(f, dir)
			var fault *domain.Fault
			if !errors.As(err, &fault) || fault.Kind != domain.FaultIO || fault.Reason != c.reason || domain.ExitCodeOf(err) != 4 {
				t.Fatalf("应得 IO 错误 %s、退 4: %v", c.reason, err)
			}
			if fault.Location != dir {
				t.Errorf("Location 应是输出目录: %q", fault.Location)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("文案应含 %q: %q", w, err.Error())
				}
			}
			// 失败时不写任何文件，也不动已存在的路径。
			if len(f.calls) != 1 || f.calls[0] != "mkdir:"+dir {
				t.Errorf("建目录失败后不应有其他文件操作: %v", f.calls)
			}
		})
	}
}

// 真实文件系统上的悬空符号链接：既不是目录也不是普通文件，文案不猜测它是什么。
func TestCreateDirDanglingSymlink(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "out")
	if err := os.Symlink(filepath.Join(base, "nowhere"), link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	var fault *domain.Fault
	err := CreateDir(OSFS{}, link)
	if !errors.As(err, &fault) || fault.Reason != "out_exists" || !strings.Contains(err.Error(), "输出路径已存在") {
		t.Fatalf("悬空符号链接: %v", err)
	}
}

// Publish 按给定顺序写，摘要最后写。
func TestPublishOrder(t *testing.T) {
	f := newFakeFS()
	f.exists["/o"], f.isDir["/o"] = true, true
	files, last := sevenFiles()
	if err := CreateDir(f, "/o/x"); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := Publish(f, "/o/x", files, last); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	var names []string
	for _, c := range f.calls {
		names = append(names, strings.TrimPrefix(c, "write:/o/x/"))
	}
	want := append(append([]string{}, sevenNames[:6]...), sevenNames[6])
	if strings.Join(names, ",") != strings.Join(sevenNames, ",") {
		t.Fatalf("写入顺序应恰为七个文件:\n got %v\nwant %v", names, sevenNames)
	}
	if len(want) != len(names) {
		t.Fatalf("应写 7 个文件，得到 %d", len(names))
	}
	if _, ok := f.data["/o/x/report.html"]; !ok {
		t.Errorf("应写出 report.html")
	}
	if len(f.calls) != 7 {
		t.Errorf("应恰有 7 次写入: %v", f.calls)
	}
}

// 任一次写入失败都返回点名文件的本地读写错误；Publish 自己不清理，清理由调用方决定。
func TestPublishWriteFailure(t *testing.T) {
	for failAt := 1; failAt <= len(sevenNames); failAt++ {
		f := newFakeFS()
		f.failAt = failAt
		files, last := sevenFiles()
		err := Publish(f, "/o/x", files, last)
		var fault *domain.Fault
		wantName := sevenNames[failAt-1]
		if !errors.As(err, &fault) || fault.Kind != domain.FaultIO || fault.Reason != "out_write" || domain.ExitCodeOf(err) != 4 {
			t.Fatalf("第 %d 次写入失败应退 4: %v", failAt, err)
		}
		if fault.Location != filepath.Join("/o/x", wantName) {
			t.Errorf("第 %d 次失败的 Location 应是 %s: %q", failAt, wantName, fault.Location)
		}
		if want := "写入 " + wantName + " 失败: disk full"; fault.Message != want {
			t.Errorf("第 %d 次失败的消息不符:\n got %q\nwant %q", failAt, fault.Message, want)
		}
		if len(f.calls) != failAt {
			t.Errorf("失败后不应继续写: %v", f.calls)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "remove:") {
				t.Errorf("Publish 不做清理: %v", f.calls)
			}
		}
	}
}

// 清理的两种结局各有文案：成功时才说「已删除」并提示可用同名重试；失败时如实说明须手动删除。
func TestCleanupOnFailureMessages(t *testing.T) {
	f := newFakeFS()
	if got := CleanupOnFailure(f, "/o/x"); got != "已删除不完整的输出目录 /o/x，修正后可用同一目录名重试" {
		t.Errorf("清理成功的文案不符: %q", got)
	}
	f = newFakeFS()
	f.rmErr = errors.New("device busy")
	if got := CleanupOnFailure(f, "/o/x"); got != "清理输出目录 /o/x 失败: device busy，请手动删除" {
		t.Errorf("清理失败的文案不符: %q", got)
	}
	if strings.Contains(f.calls[0], "remove") == false {
		t.Errorf("应调用一次清理: %v", f.calls)
	}
}

// 真实文件系统上的完整发布：七个文件都在，没有临时文件残留。
func TestPublishRealFS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	files, last := sevenFiles()
	if err := CreateDir(OSFS{}, dir); err != nil {
		t.Fatal(err)
	}
	if err := Publish(OSFS{}, dir, files, last); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	// ReadDir 按文件名排序；期望同样排序后比较。
	sorted := append([]string{}, sevenNames...)
	sort.Strings(sorted)
	if strings.Join(names, ",") != strings.Join(sorted, ",") {
		t.Fatalf("目录应恰为七个文件、无 .tmp 残留: %v", names)
	}
	for name, data := range map[string]string{"run.json": "x", "summary.json": "summary", "report.html": "xxxxxx"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != data {
			t.Errorf("%s 内容不符: %q %v", name, got, err)
		}
	}
}

// OSFS 的原子写：写完不留临时文件；改名失败时清理临时文件并报错；
// 临时文件本身写不出来时不误删别的同名路径。
func TestOSFSWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "summary.json")
	if err := (OSFS{}).WriteFile(target, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "{}\n" {
		t.Fatalf("内容不符: %q %v", got, err)
	}
	if names := namesOf(t, dir); strings.Join(names, ",") != "summary.json" {
		t.Errorf("写完不应留临时文件: %v", names)
	}
	// 目标位置是一个非空目录：改名失败。临时文件必须清掉，错误如实返回。
	blocked := filepath.Join(dir, "occupied")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (OSFS{}).WriteFile(blocked, []byte("{}\n")); err == nil {
		t.Fatal("改名到非空目录上应失败")
	}
	if names := namesOf(t, dir); strings.Join(names, ",") != "occupied,summary.json" {
		t.Errorf("改名失败后不应留临时文件: %v", names)
	}
	// 临时文件的位置被一个目录占着：写入失败，那个目录不是自己写出的文件，不动它。
	tmp := filepath.Join(dir, "x.json.tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (OSFS{}).WriteFile(filepath.Join(dir, "x.json"), []byte("{}\n")); err == nil {
		t.Fatal("临时文件写不出来时应失败")
	}
	if fi, err := os.Lstat(tmp); err != nil || !fi.IsDir() {
		t.Errorf("清理只针对自己写出的普通文件，不应删掉同名的目录: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "x.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("失败时不应产出目标文件")
	}
}

func namesOf(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Remove 只删一个文件：旁边的文件不动；删目录（非空）与删不存在的路径都报错，不借助 RemoveAll。
func TestRemoveSingleFile(t *testing.T) {
	dir := t.TempDir()
	keep, gone := filepath.Join(dir, "keep.json"), filepath.Join(dir, "gone.json")
	for _, p := range []string{keep, gone} {
		if err := (OSFS{}).WriteFile(p, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := (OSFS{}).Remove(gone); err != nil {
		t.Fatalf("删除文件失败: %v", err)
	}
	if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("文件应已删除: %v", err)
	}
	if _, err := os.Lstat(keep); err != nil {
		t.Errorf("旁边的文件不应被删除: %v", err)
	}
	if err := (OSFS{}).Remove(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("删除不存在的文件应报错: %v", err)
	}
	if err := (OSFS{}).Remove(dir); err == nil {
		t.Errorf("删除非空目录应报错")
	}
	f := newFakeFS()
	f.exists["/o/x/a"], f.isDir["/o/x/a"] = true, false
	f.data["/o/x/a"] = []byte("a")
	if err := f.Remove("/o/x/a"); err != nil || f.exists["/o/x/a"] || len(f.data) != 0 {
		t.Errorf("假件 Remove 应删掉文件: %v %v", err, f.calls)
	}
	if err := f.Remove("/o/x/a"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("假件删除不存在的文件应报错: %v", err)
	}
}
