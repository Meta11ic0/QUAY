// Package outdir 负责输出目录：独占创建、按顺序原子写入、失败后的清理。
// 它只做文件操作，不知道文件内容与文件名的含义，这些由调用方决定。
// sample、backtest 与 fetch 共用它，同样的情境得到同样的原因码与文案。
package outdir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"example.com/quay/internal/domain"
)

// File 是一个待写出的输出文件，Name 是相对输出目录的文件名。
type File struct {
	Name string
	Data []byte
}

// 建目录与写入失败的原因码。前三种发生时输出目录还不是本次运行的，写不了 failure.json，
// 只出现在 stderr 上。
const (
	// ReasonExists 是输出路径已被占用：目录、文件，或悬空的符号链接这类查不到属性的东西。
	ReasonExists = "out_exists"
	// ReasonParentMissing 是父目录不存在。
	ReasonParentMissing = "out_parent_missing"
	// ReasonMkdir 是其他建目录错误（如无权限）。
	ReasonMkdir = "out_mkdir"
	// ReasonWrite 是写入文件失败；它写进 failure.json，所以常量在 domain 的封闭清单里。
	ReasonWrite = domain.ReasonOutWrite
)

// FS 是写输出目录所需的文件操作。抽出接口是为了让失败路径
// 可以在不依赖文件权限的前提下构造。
type FS interface {
	Mkdir(name string) error
	Stat(name string) (fs.FileInfo, error)
	WriteFile(name string, data []byte) error
	// Remove 删除一个文件。
	Remove(name string) error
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

// Remove 删除一个文件。
func (OSFS) Remove(name string) error { return os.Remove(name) }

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
			return domain.NewFault(domain.FaultIO, ReasonExists, dir,
				"%s: %s\n请换一个新的目录名（如追加 -2）重试", what, dir)
		case errors.Is(err, os.ErrNotExist):
			return domain.NewFault(domain.FaultIO, ReasonParentMissing, dir,
				"父目录不存在: %s\n请先创建父目录，或改用已存在父目录下的新目录名", filepath.Dir(dir))
		}
		return domain.NewFault(domain.FaultIO, ReasonMkdir, dir, "创建输出目录 %s 失败: %v", dir, err)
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
		return domain.NewFault(domain.FaultIO, ReasonWrite, path, "写入 %s 失败: %v", f.Name, err)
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
