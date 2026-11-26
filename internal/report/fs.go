// Package report 生成运行输出：四个账本 CSV、运行记录 run.json、摘要 summary.json、
// 失败记录 failure.json 与离线的 HTML 报告。全部内容先在内存里渲染成字节，
// 再由写入器按固定顺序发布，成功版 summary.json 最后写，作为目录的收尾标记。
package report

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"example.com/quay/internal/domain"
)

// File 是一个待写出的输出文件。
type File struct {
	Name string
	Data []byte
}

// 输出目录里的文件名。成功与失败运行的目录都是 7 个条目，按名集区分：
// 成功有 report.html、没有 failure.json，失败相反。
var (
	// SuccessFiles 是成功运行的七个文件，按发布顺序。
	SuccessFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "report.html", "summary.json"}
	// FailureFiles 是失败运行的七个文件，按发布顺序。
	FailureFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "failure.json", "summary.json"}
	// LedgerFiles 是四个账本 CSV，顺序固定。
	LedgerFiles = []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv"}

	// SummaryName 是收尾标记：它存在即目录已收尾，status 说明是成功还是失败。
	SummaryName = "summary.json"
)

// FS 是写输出目录所需的文件操作。抽出接口是为了让写入失败路径
// 可以在不依赖文件权限的前提下构造。
type FS interface {
	Mkdir(name string) error
	Stat(name string) (fs.FileInfo, error)
	WriteFile(name string, data []byte) error
	RemoveAll(name string) error
}

// OSFS 是真实文件系统，写入先落临时文件再改名。
type OSFS struct{}

// Mkdir 独占创建目录。
func (OSFS) Mkdir(name string) error { return os.Mkdir(name, 0o755) }

// Stat 查看路径属性。
func (OSFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(name) }

// WriteFile 原子写入：同名临时文件写完后改名。任何一步失败都不留下临时文件。
func (OSFS) WriteFile(name string, data []byte) error {
	tmp := name + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		// 写到一半失败会留下不完整的临时文件，清掉它；只清自己写出的普通文件，不动别的东西。
		if fi, statErr := os.Lstat(tmp); statErr == nil && fi.Mode().IsRegular() {
			os.Remove(tmp)
		}
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// RemoveAll 删除目录及其内容。
func (OSFS) RemoveAll(name string) error { return os.RemoveAll(name) }

// CreateDir 独占创建输出目录。三种失败各有原因码与文案：
// 路径已被占用（目录、文件，或悬空的符号链接这类既非目录也非文件的东西）、
// 父目录不存在、其他建目录错误（如无权限）。
func CreateDir(fs FS, dir string) error {
	if err := fs.Mkdir(dir); err != nil {
		switch {
		case errors.Is(err, os.ErrExist):
			// 文案要说清那里是什么，否则用户会以为是一个目录。
			what := "输出目录已存在"
			if fi, statErr := fs.Stat(dir); statErr != nil {
				what = "输出路径已存在"
			} else if !fi.IsDir() {
				what = "输出路径已被一个文件占用"
			}
			return domain.NewFault(domain.FaultIO, "out_exists", dir,
				"%s: %s\n请换一个新的目录名（如追加 -2）重试", what, dir)
		case errors.Is(err, os.ErrNotExist):
			return domain.NewFault(domain.FaultIO, "out_parent_missing", dir,
				"父目录不存在: %s\n请先创建父目录，或改用已存在父目录下的新目录名", filepath.Dir(dir))
		}
		return domain.NewFault(domain.FaultIO, "out_mkdir", dir, "创建输出目录 %s 失败: %v", dir, err)
	}
	return nil
}

// Publish 按顺序写出 files，最后写 last（收尾标记）。它不建目录，也不清理：
// 清理与否由调用方决定，backtest 失败即清理，实时会话须保留已收到的行情。
// 任一写入失败返回本地读写错误，Location 是失败的文件路径。
func Publish(fs FS, dir string, files []File, last File) error {
	for _, f := range files {
		if err := writeOne(fs, dir, f); err != nil {
			return err
		}
	}
	return writeOne(fs, dir, last)
}

func writeOne(fs FS, dir string, f File) error {
	path := filepath.Join(dir, f.Name)
	if err := fs.WriteFile(path, f.Data); err != nil {
		return domain.NewFault(domain.FaultIO, "out_write", path, "写入 %s 失败: %v", f.Name, err)
	}
	return nil
}

// CleanupOnFailure 在发布失败后由命令调用：删除本次运行独占创建的目录，
// 返回应附在错误信息后面的说明。删除失败时如实说明目录仍在、须手动处理。
func CleanupOnFailure(fs FS, dir string) string {
	if err := fs.RemoveAll(dir); err != nil {
		return fmt.Sprintf("清理输出目录 %s 失败: %v，请手动删除", dir, err)
	}
	return fmt.Sprintf("已删除不完整的输出目录 %s，修正后可用同一目录名重试", dir)
}
