package dataset

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// InputError 表示用户输入或数据契约错误（CLI 退出码 2）。
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

// ExitCode 实现 domain.ExitCoder。
func (e *InputError) ExitCode() int { return 2 }

// IOError 表示本地环境故障（CLI 退出码 4）。
type IOError struct{ msg string }

func (e *IOError) Error() string { return e.msg }

// ExitCode 实现 domain.ExitCoder。
func (e *IOError) ExitCode() int { return 4 }

func inputErrorf(format string, a ...any) error {
	return &InputError{msg: fmt.Sprintf(format, a...)}
}

func ioErrorf(format string, a ...any) error {
	return &IOError{msg: fmt.Sprintf(format, a...)}
}

//go:embed sample.csv
var embeddedSample []byte

// goldenSampleSHA256 是嵌入样本原始字节的 SHA-256，
// 由单测与 testdata/golden/bars.csv 双向核对。
var goldenSampleSHA256 = SHA256Hex(embeddedSample)

// SHA256Hex 返回原始字节的 SHA-256，写成 64 位小写十六进制；bars.csv、信号文件与配置文件的指纹都用它。
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SampleMetadata 返回 fixture 样本的元数据（含指纹）。
// 五根样本覆盖 [1735689600000,1735689900000)，missing/duplicates/unconfirmed 全 0。
func SampleMetadata() Metadata {
	bars, err := parseBarsLines(embeddedSample)
	if err != nil {
		panic(fmt.Sprintf("嵌入样本损坏: %v", err))
	}
	return Metadata{
		SchemaVersion: SchemaVersionCurrent,
		Source:        SourceFixture,
		Market:        "fixture-spot",
		Instrument:    "BTC-USDT",
		BaseUnit:      "BTC",
		QuoteUnit:     "USDT",
		BarMS:         60000,
		FromMS:        bars[0].OpenTimeMS,
		ToMS:          bars[len(bars)-1].CloseTimeMS,
		RowCount:      int64(len(bars)),
		TimeMode:      TimeModeHistorical,
		GapPolicy:     GapPolicyDense,
		MissingCount:  CountMissing(bars[0].OpenTimeMS, bars[len(bars)-1].CloseTimeMS, bars),
		BarsSHA256:    goldenSampleSHA256,
	}
}

// SampleRowCount 返回嵌入样本的数据行数。
func SampleRowCount() int64 {
	bars, err := parseBarsLines(embeddedSample)
	if err != nil {
		panic(fmt.Sprintf("嵌入样本损坏: %v", err))
	}
	return int64(len(bars))
}

// writeAtomic 先写临时文件再改名。
func writeAtomic(dir, name string, content []byte) error {
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// CreateSample 在 dir 生成黄金样本数据集。
// 目录独占创建：已存在或父目录不存在为环境侧错误（退出码 4）；
// 写入失败尽力清理本次产物。
func CreateSample(dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		if os.IsExist(err) {
			return ioErrorf("输出目录已存在: %s\n请换一个新的目录名（如追加 -2）重试", dir)
		}
		if os.IsNotExist(err) {
			return ioErrorf("父目录不存在: %s\n请先创建父目录，或改用已存在父目录下的新目录名", filepath.Dir(dir))
		}
		return ioErrorf("创建目录 %s 失败: %v", dir, err)
	}
	meta := SampleMetadata()
	barsJSON, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		os.RemoveAll(dir)
		return ioErrorf("序列化 dataset.json 失败: %v", err)
	}
	barsJSON = append(barsJSON, '\n')
	if err := writeAtomic(dir, "bars.csv", embeddedSample); err != nil {
		os.RemoveAll(dir)
		return ioErrorf("写入 bars.csv 失败: %v", err)
	}
	if err := writeAtomic(dir, "dataset.json", barsJSON); err != nil {
		os.RemoveAll(dir)
		return ioErrorf("写入 dataset.json 失败: %v", err)
	}
	return nil
}
