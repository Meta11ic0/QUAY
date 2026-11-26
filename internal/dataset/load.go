package dataset

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"example.com/quay/internal/domain"
)

// Dataset 是一个已通过全部校验的数据集。
type Dataset struct {
	Meta Metadata
	Bars []domain.Candle
}

// Load 读取并全面校验 dir 下的数据集：dataset.json 严格解码、
// bars.csv 严格解析、指纹比对、窗口与 dense/sparse 对齐、
// time_mode 分支校验与元数据交叉核对。
// 用户输入/数据契约错误返回 *InputError（退出码 2），
// 本地环境故障返回 *IOError（退出码 4）。
func Load(dir string) (*Dataset, error) {
	metaRaw, err := os.ReadFile(filepath.Join(dir, "dataset.json"))
	if err != nil {
		return nil, classifyPathError(err, "dataset.json")
	}
	barsRaw, err := os.ReadFile(filepath.Join(dir, "bars.csv"))
	if err != nil {
		return nil, classifyPathError(err, "bars.csv")
	}
	meta, err := decodeMetadata(metaRaw)
	if err != nil {
		return nil, inputErrorf("%v", err)
	}
	if err := meta.validateEnums(); err != nil {
		return nil, inputErrorf("%v", err)
	}
	if fp := SHA256Hex(barsRaw); fp != meta.BarsSHA256 {
		return nil, inputErrorf("dataset.json: bars_sha256: 与 bars.csv 原始字节不符（期望 %s… 实际 %s…）",
			prefix16(meta.BarsSHA256), prefix16(fp))
	}
	bars, err := parseBarsLines(barsRaw)
	if err != nil {
		return nil, inputErrorf("%v", err)
	}
	if err := validateAgainstMeta(meta, bars); err != nil {
		return nil, err
	}
	return &Dataset{Meta: meta, Bars: bars}, nil
}

// validateAgainstMeta 执行依赖元数据上下文的校验。
func validateAgainstMeta(meta Metadata, bars []domain.Candle) error {
	// 窗口整分钟断言（端点合法先行，防极端值回绕）。
	if meta.BarMS <= 0 {
		return inputErrorf("dataset.json: bar_ms: 须为正数，得到 %d", meta.BarMS)
	}
	if meta.FromMS < 0 || meta.ToMS <= meta.FromMS {
		return inputErrorf("dataset.json: 区间端点须满足 0<=from<to（from=%d to=%d）", meta.FromMS, meta.ToMS)
	}
	if (meta.ToMS-meta.FromMS)%meta.BarMS != 0 || meta.FromMS%meta.BarMS != 0 {
		return inputErrorf("dataset.json: 区间 [%d,%d) 须对齐 %d 毫秒分钟边界", meta.FromMS, meta.ToMS, meta.BarMS)
	}
	// 窗口外行。
	for i, b := range bars {
		if b.OpenTimeMS < meta.FromMS || b.OpenTimeMS >= meta.ToMS {
			return inputErrorf("bars.csv:%d: open_time_ms %d 落在区间 [%d,%d) 之外", i+2, b.OpenTimeMS, meta.FromMS, meta.ToMS)
		}
	}
	// dense 缺根检测先于元数据交叉核对：缺根（首/中/尾）错误含缺口
	// 总数与首个缺口时刻，比边界字段不符更可直接定位。
	missing := CountMissing(meta.FromMS, meta.ToMS, bars)
	if meta.GapPolicy == GapPolicyDense && missing > 0 {
		first := firstMissingSlot(meta.FromMS, meta.ToMS, bars)
		return inputErrorf("bars.csv: dense 数据集缺 %d 根，首个缺口 %d（%s）", missing, first, formatUTCMinute(first))
	}
	if missing != meta.MissingCount {
		return inputErrorf("dataset.json: missing_count: 须等于重算值 %d，得到 %d", missing, meta.MissingCount)
	}
	// 边界与计数交叉核对。dense 的首根须从 from 开始、末根须在 to 收盘；
	// sparse 允许首尾留空（设计书 3.1），其首根不早于 from、末根不晚于 to
	// 已由上面的窗口外行检查保证。
	if meta.GapPolicy == GapPolicyDense {
		if bars[0].OpenTimeMS != meta.FromMS {
			return inputErrorf("dataset.json: from_ms: 须等于首根 open_time_ms %d，得到 %d", bars[0].OpenTimeMS, meta.FromMS)
		}
		if bars[len(bars)-1].CloseTimeMS != meta.ToMS {
			return inputErrorf("dataset.json: to_ms: 须等于末根 close_time_ms %d，得到 %d", bars[len(bars)-1].CloseTimeMS, meta.ToMS)
		}
	}
	if int64(len(bars)) != meta.RowCount {
		return inputErrorf("dataset.json: row_count: 须等于实际数据行数 %d，得到 %d", len(bars), meta.RowCount)
	}
	// 不变量：已发布根数加缺口数等于区间内的分钟槽位数。
	if slots := (meta.ToMS - meta.FromMS) / meta.BarMS; int64(len(bars))+missing != slots {
		return inputErrorf("dataset.json: row_count 与 missing_count 之和不等于区间槽数 %d", slots)
	}
	// time_mode 分支：公共下界已由 Candle.Validate 保证（available>=close）。
	for i, b := range bars {
		if meta.TimeMode == TimeModeHistorical {
			if b.AvailableAtMS != b.CloseTimeMS {
				return inputErrorf("bars.csv:%d: historical-close 数据集须 available_at_ms==close_time_ms（%d!=%d）", i+2, b.AvailableAtMS, b.CloseTimeMS)
			}
			if b.ReceivedAtMS != 0 {
				return inputErrorf("bars.csv:%d: historical-close 数据集 received_at_ms 须留空", i+2)
			}
		} else {
			if b.ReceivedAtMS == 0 {
				return inputErrorf("bars.csv:%d: recorded-receive 数据集 received_at_ms 须非空", i+2)
			}
		}
	}
	return nil
}

// CountMissing 统计 [from,to) 内没有 K 线的分钟槽位数，首尾与中段的空缺同样计入。
// 已通过解析的 K 线键各异、起点对齐分钟且都落在区间内，每根恰好占一个槽位，
// 因此缺口数等于槽位总数减去已发布根数，无须逐槽枚举：枚举没有上界，区间端点写错时会空转很久。
func CountMissing(from, to int64, bars []domain.Candle) int64 {
	return (to-from)/domain.BarMs - int64(len(bars))
}

// firstMissingSlot 返回区间内第一个没有 K 线的槽位；没有缺口返回 -1。
func firstMissingSlot(from, to int64, bars []domain.Candle) int64 {
	gaps := Gaps(from, to, bars)
	if len(gaps) == 0 {
		return -1
	}
	return gaps[0].StartMS
}

func formatUTCMinute(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04Z")
}

func prefix16(s string) string {
	if len(s) > 16 {
		return s[:16]
	}
	return s
}

// classifyPathError 把路径/读盘错误按语义分类，供各命令共用，使同一个坏输入
// 在不同命令下的退出码一致：
// 不存在、非目录（ENOTDIR）、输入是目录而非文件（EISDIR）属用户输入错误（2）；
// 权限等真实 IO 故障属环境错误（4）。
func classifyPathError(err error, name string) error {
	if errors.Is(err, os.ErrNotExist) {
		return inputErrorf("%s: 文件不存在", name)
	}
	if errors.Is(err, syscall.ENOTDIR) {
		return inputErrorf("%s: 路径不是数据集目录", name)
	}
	if errors.Is(err, syscall.EISDIR) {
		return inputErrorf("%s: 是目录而非文件", name)
	}
	return ioErrorf("读取 %s 失败: %v", name, err)
}

// ReadFile 读取用户给出的输入文件，错误分类与 classifyPathError 一致。
// 错误信息不带路径，由命令行按「--<flag> <路径>: 原因」的模板补上。
func ReadFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, inputErrorf("文件不存在")
		case errors.Is(err, syscall.ENOTDIR):
			return nil, inputErrorf("路径不是文件")
		case errors.Is(err, syscall.EISDIR):
			return nil, inputErrorf("是目录而非文件")
		}
		return nil, ioErrorf("读取失败: %v", err)
	}
	return raw, nil
}
