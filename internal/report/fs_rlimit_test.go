//go:build unix

package report

import (
	"bytes"
	"path/filepath"
	"syscall"
	"testing"
)

// 临时文件写到一半失败（进程的文件大小上限很低）时，不留下不完整的临时文件，也不产出目标文件。
// 上限只调低软限制并在用例结束后恢复，不改动硬限制。
func TestOSFSWriteFileCleansUpAfterPartialWrite(t *testing.T) {
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Skipf("读取文件大小上限失败: %v", err)
	}
	if old.Max < 8192 {
		t.Skipf("硬上限太低，无法构造: %d", old.Max)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1024, Max: old.Max}); err != nil {
		t.Skipf("调低文件大小上限失败: %v", err)
	}
	t.Cleanup(func() { syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old) })
	dir := t.TempDir()
	err := (OSFS{}).WriteFile(filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), 64*1024))
	if err == nil {
		t.Skip("文件大小上限没有生效，本用例无法验证")
	}
	if names := namesOf(t, dir); len(names) != 0 {
		t.Errorf("写到一半失败后不应留下临时文件或目标文件: %v", names)
	}
}
