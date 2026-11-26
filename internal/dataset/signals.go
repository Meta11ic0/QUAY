package dataset

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"example.com/quay/internal/domain"
)

// SignalsHeader 是外部信号 CSV 的固定表头（7 列）。它与回测输出目录里的 signals.csv 同名，
// 但后者以 result 与 reason 两列标记处理结果。
var SignalsHeader = []string{
	"source", "id", "market", "instrument", "event_time_ms", "available_at_ms", "target_base",
}

var signalKeyRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// SignalSet 是加载完成的外部信号。
type SignalSet struct {
	// Rows 包含全部输入信号，按 (available_at_ms, source, id, 文件行号) 排序，每条输入恰一行。
	// 内容相同的重复行记 duplicate，可用时刻落在 [from_ms,to_ms] 之外的记 outside_window，
	// 其余行的 Result 留空，由引擎判定。
	Rows []domain.Signal
	// Fingerprint 是输入文件原始字节的 SHA-256，供运行记录使用。
	Fingerprint string
}

func inputFault(location, format string, a ...any) error {
	return domain.NewFault(domain.FaultInput, "bad_signals", location, format, a...)
}

// LoadSignals 解析并校验外部信号 CSV。它是字节入参的纯函数。
// 格式与字段契约错误整次报错（输入错误），Location 为出错的物理行号；
// 能够正常读出的重复行与区间外信号不报错，由 Rows 的 Result 标记。
// 外部信号只能配 time_mode=historical-close 的数据集。
func LoadSignals(raw []byte, meta Metadata) (*SignalSet, error) {
	if meta.TimeMode != TimeModeHistorical {
		return nil, inputFault("", "数据集 time_mode 须为 %s，得到 %s", TimeModeHistorical, meta.TimeMode)
	}
	lines, err := strictLines(raw)
	if err != nil {
		return nil, err
	}
	if msg := headerMismatch(lines[0], SignalsHeader); msg != "" {
		return nil, inputFault("1", "%s", msg)
	}
	type rec struct {
		row  domain.Signal
		line int
	}
	recs := make([]rec, 0, len(lines)-1)
	for i, line := range lines[1:] {
		lineNo := i + 2
		fields := splitFields(line)
		if len(fields) != len(SignalsHeader) {
			return nil, inputFault(strconv.Itoa(lineNo), "须为 %d 个字段，得到 %d", len(SignalsHeader), len(fields))
		}
		row, err := parseSignalFields(fields, meta)
		if err != nil {
			return nil, inputFault(strconv.Itoa(lineNo), "%v", err)
		}
		recs = append(recs, rec{row: row, line: lineNo})
	}
	// 磁盘行序不代表到达顺序：按 (available, source, id) 排序，source 与 id 取 ASCII 字节序。
	// 稳定排序使同键的重复行紧随原行，文件行号即第四稳定键。
	sort.SliceStable(recs, func(a, b int) bool {
		x, y := recs[a].row, recs[b].row
		if x.AvailableAtMS != y.AvailableAtMS {
			return x.AvailableAtMS < y.AvailableAtMS
		}
		if x.Source != y.Source {
			return x.Source < y.Source
		}
		return x.ID < y.ID
	})
	set := &SignalSet{Fingerprint: SHA256Hex(raw)}
	first := map[string]int{}           // (source,id) → 首次出现者在 Rows 中的下标
	lineOf := make([]int, 0, len(recs)) // 与 Rows 对齐的原始行号
	for _, r := range recs {
		row := r.row
		key := row.Source + "\x00" + row.ID
		if idx, ok := first[key]; ok {
			// 数值字段按解析后的值比较：文本不同但值相同的重复行仍记 duplicate。
			if sameSignalValues(set.Rows[idx], row) {
				row.Result = domain.ResultDuplicate
			} else {
				return nil, inputFault(strconv.Itoa(r.line),
					"相同键不同值（source=%s id=%s，第 %d 行与第 %d 行冲突）",
					row.Source, row.ID, lineOf[idx], r.line)
			}
		} else {
			first[key] = len(set.Rows)
			// 区间判断优先按数据集声明的 [from_ms,to_ms]，两端含端点。
			if row.AvailableAtMS < meta.FromMS || row.AvailableAtMS > meta.ToMS {
				row.Result = domain.ResultOutsideWindow
			}
		}
		set.Rows = append(set.Rows, row)
		lineOf = append(lineOf, r.line)
	}
	return set, nil
}

// sameSignalValues 比较两条同键信号的业务字段（不含 Result 与 Reason）。
func sameSignalValues(a, b domain.Signal) bool {
	return a.EventTimeMS == b.EventTimeMS && a.AvailableAtMS == b.AvailableAtMS && a.Target == b.Target
}

func parseSignalFields(f []string, meta Metadata) (domain.Signal, error) {
	var s domain.Signal
	s.Source, s.ID = f[0], f[1]
	if !signalKeyRE.MatchString(s.Source) {
		return s, fmt.Errorf("source %q 须为 1–64 个 ASCII 字母、数字、点、下划线或连字符", s.Source)
	}
	if !signalKeyRE.MatchString(s.ID) {
		return s, fmt.Errorf("id %q 须为 1–64 个 ASCII 字母、数字、点、下划线或连字符", s.ID)
	}
	if f[2] != meta.Market {
		return s, fmt.Errorf("market 须为 %q（与数据集一致），得到 %q", meta.Market, f[2])
	}
	if f[3] != meta.Instrument {
		return s, fmt.Errorf("instrument 须为 %q（与数据集一致），得到 %q", meta.Instrument, f[3])
	}
	var err error
	if s.EventTimeMS, err = parseMS("event_time_ms", f[4]); err != nil {
		return s, err
	}
	if s.AvailableAtMS, err = parseMS("available_at_ms", f[5]); err != nil {
		return s, err
	}
	if s.AvailableAtMS < s.EventTimeMS {
		return s, fmt.Errorf("available_at_ms %d 早于 event_time_ms %d", s.AvailableAtMS, s.EventTimeMS)
	}
	if s.Target, err = domain.ParseFixed(f[6]); err != nil {
		return s, fmt.Errorf("target_base: %v", err)
	}
	return s, nil
}
