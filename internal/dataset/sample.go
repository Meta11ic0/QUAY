package dataset

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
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

// CreateSample 在 dir 生成黄金样本数据集。
// 目录独占创建：已存在、父目录不存在与写入失败都是本地读写故障（退出码 4），
// 文案与 backtest 一致；写入失败时清理本次独占创建的目录，并说明清理的结果。
func CreateSample(dir string) error {
	return createSample(outdir.OSFS{}, dir)
}

// createSample 先独占创建目录，再写 bars.csv 与 dataset.json，后者是成功清单，最后写。
// 文件操作经 outdir.FS 注入，写入失败的路径才可以在测试里构造。
func createSample(fsys outdir.FS, dir string) error {
	if err := outdir.CreateDir(fsys, dir); err != nil {
		return err
	}
	meta := SampleMetadata()
	barsJSON, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return cleanupSample(fsys, dir, domain.NewFault(domain.FaultIO, outdir.ReasonWrite,
			filepath.Join(dir, "dataset.json"), "序列化 dataset.json 失败: %v", err))
	}
	barsJSON = append(barsJSON, '\n')
	if err := outdir.Publish(fsys, dir,
		[]outdir.File{{Name: "bars.csv", Data: embeddedSample}},
		outdir.File{Name: "dataset.json", Data: barsJSON}); err != nil {
		return cleanupSample(fsys, dir, err)
	}
	return nil
}

// cleanupSample 在写入失败后删除本次独占创建的目录，把清理的结果附在错误消息后面。
func cleanupSample(fsys outdir.FS, dir string, err error) error {
	var fault *domain.Fault
	if !errors.As(err, &fault) {
		return err
	}
	return domain.NewFault(fault.Kind, fault.Reason, fault.Location, "%s\n%s",
		fault.Message, outdir.CleanupOnFailure(fsys, dir))
}
