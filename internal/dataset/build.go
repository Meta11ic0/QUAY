package dataset

import (
	"fmt"
	"strings"
	"time"

	"example.com/quay/internal/domain"
)

// BuildInput 是生成一个数据集所需的全部事实，由 fetch 命令在用法校验与下载之后给出。
type BuildInput struct {
	Source, Market, Instrument string
	BaseUnit, QuoteUnit        string
	// GapPolicy 为空时按 dense 校验。sparse 允许缺口，但至少须有一根确认 K 线。
	GapPolicy string
	// FromMS 与 ToMS 是请求区间 [FromMS, ToMS)，两端对齐分钟。
	FromMS, ToMS int64
	// Bars 是 Merge 的结果：升序、每键一行、都落在区间内。
	Bars []domain.Candle
	// DuplicatesIgnored 与 UnconfirmedSkipped 取自 MergeStats。
	DuplicatesIgnored  int64
	UnconfirmedSkipped int64
	// UnconfirmedAt 是 Merge 记下的被丢弃的未确认行的开盘时刻，用来解释尾段缺口。
	UnconfirmedAt []int64
}

// BuildFiles 是 Build 的产出：两个文件的字节与回填后的元数据。
type BuildFiles struct {
	BarsCSV     []byte
	DatasetJSON []byte
	Meta        Metadata
}

// barsHeaderLine 是 bars.csv 固定的表头行。
const barsHeaderLine = "open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume\n"

// Build 由合并后的 K 线生成规范化的数据集：核对首尾与缺口，回填元数据，渲染 bars.csv 与 dataset.json。
// 它只做计算，不碰文件；dense 有缺口或 sparse 没有确认 K 线时返回 *GapError。
// time_mode 固定为 historical-close。
// 缺口数在去重与全部校验之后计算，所以 duplicates_ignored 不影响 missing_count。
func Build(in BuildInput) (BuildFiles, error) {
	if in.FromMS < 0 || in.ToMS <= in.FromMS || in.FromMS%domain.BarMs != 0 || in.ToMS%domain.BarMs != 0 {
		return BuildFiles{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"数据集的区间 [%d,%d) 须对齐分钟且结束晚于开始", in.FromMS, in.ToMS)
	}
	gapPolicy := in.GapPolicy
	switch gapPolicy {
	case "":
		gapPolicy = GapPolicyDense
	case GapPolicyDense, GapPolicySparse:
	default:
		return BuildFiles{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant,
			"", "生成数据集的 gap_policy 非法：%q", gapPolicy)
	}
	for _, b := range in.Bars {
		// 行校验在适配器里做过了；这里再不过就是缺陷，不是上游数据的问题。
		if err := b.Validate(); err != nil || b.OpenTimeMS < in.FromMS || b.OpenTimeMS >= in.ToMS {
			return BuildFiles{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant,
				fmt.Sprint(b.OpenTimeMS), "合并后的 K 线不合法或落在区间之外: %v", err)
		}
	}
	missing := CountMissing(in.FromMS, in.ToMS, in.Bars)
	if len(in.Bars) == 0 || (gapPolicy == GapPolicyDense && missing > 0) {
		return BuildFiles{}, newGapError(in)
	}
	var b strings.Builder
	b.Grow(len(barsHeaderLine) + len(in.Bars)*96)
	b.WriteString(barsHeaderLine)
	for _, c := range in.Bars {
		fmt.Fprintf(&b, "%d,%d,%d,,%s,%s,%s,%s,%s\n",
			c.OpenTimeMS, c.CloseTimeMS, c.AvailableAtMS, c.Open, c.High, c.Low, c.Close, c.Volume)
	}
	barsCSV := []byte(b.String())
	meta := Metadata{
		SchemaVersion:      SchemaVersionCurrent,
		Source:             in.Source,
		Market:             in.Market,
		Instrument:         in.Instrument,
		BaseUnit:           in.BaseUnit,
		QuoteUnit:          in.QuoteUnit,
		BarMS:              domain.BarMs,
		FromMS:             in.FromMS,
		ToMS:               in.ToMS,
		RowCount:           int64(len(in.Bars)),
		TimeMode:           TimeModeHistorical,
		GapPolicy:          gapPolicy,
		MissingCount:       missing,
		DuplicatesIgnored:  in.DuplicatesIgnored,
		UnconfirmedSkipped: in.UnconfirmedSkipped,
		BarsSHA256:         SHA256Hex(barsCSV),
	}
	datasetJSON, err := domain.EncodeJSON(meta)
	if err != nil {
		return BuildFiles{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"序列化 dataset.json 失败: %v", err)
	}
	return BuildFiles{BarsCSV: barsCSV, DatasetJSON: datasetJSON, Meta: meta}, nil
}

// GapError 是 dense 数据集有缺口或 sparse 数据集没有确认 K 线。它带着拼文案要用的全部事实：
// 缺口各段、其中上游给了未确认行的根数、首根的开盘与末根的收盘。Fault() 把它变成结构化错误。
type GapError struct {
	FromMS, ToMS int64 // 请求区间
	Gaps         []Gap // 各段缺口，按时间升序
	// Unconfirmed 是缺口槽位里上游给了未确认行的根数。
	Unconfirmed int64
	// FirstOpenMS 与 LastCloseMS 是首根的开盘时刻与末根的收盘时刻；区间里一根都没有时都是 0。
	FirstOpenMS int64
	LastCloseMS int64
}

func newGapError(in BuildInput) *GapError {
	e := &GapError{FromMS: in.FromMS, ToMS: in.ToMS, Gaps: Gaps(in.FromMS, in.ToMS, in.Bars)}
	if len(in.Bars) > 0 {
		e.FirstOpenMS, e.LastCloseMS = in.Bars[0].OpenTimeMS, in.Bars[len(in.Bars)-1].CloseTimeMS
	}
	for _, ms := range in.UnconfirmedAt {
		for _, g := range e.Gaps {
			if g.Contains(ms) {
				e.Unconfirmed++
				break
			}
		}
	}
	return e
}

func (e *GapError) Error() string {
	return fmt.Sprintf("区间 [%d,%d) 缺 %d 根、共 %d 段，首个缺口 %d", e.FromMS, e.ToMS, e.missing(), len(e.Gaps), e.Gaps[0].StartMS)
}

// slots 是区间里的分钟槽位数，missing 是其中没有 K 线的根数。
func (e *GapError) slots() int64   { return (e.ToMS - e.FromMS) / domain.BarMs }
func (e *GapError) missing() int64 { return e.slots() - e.got() }

func (e *GapError) got() int64 {
	var n int64
	for _, g := range e.Gaps {
		n += g.Minutes()
	}
	return e.slots() - n
}

// listedGaps 是消息里最多列出的缺口段数。
const listedGaps = 5

// Fault 生成结构化错误：数据契约错误（退出 2），原因码 data_gap，位置是首个缺口槽位的开盘毫秒。
// 消息先写「应有、实得、缺」，再按整段、首段、尾段、中段、多段写出能直接用于调整 --from 或 --to 的事实。
func (e *GapError) Fault() *domain.Fault {
	head := fmt.Sprintf("区间 %s 至 %s 应有 %d 根，实得 %d 根，缺 %d 根",
		formatUTCSecond(e.FromMS), formatUTCSecond(e.ToMS), e.slots(), e.got(), e.missing())
	none := e.LastCloseMS == 0
	lead := func() string { return "最早一根开盘于 " + formatUTCSecond(e.FirstOpenMS) + "，晚于 --from" }
	tail := func() string {
		s := "最后一根收盘于 " + formatUTCSecond(e.LastCloseMS) + "，未到 --to " + formatUTCSecond(e.ToMS)
		if none {
			s = "区间内没有任何已确认的 K 线"
		}
		if e.Unconfirmed > 0 {
			s += fmt.Sprintf("；其中 %d 根上游尚未确认（confirm=\"0\"）", e.Unconfirmed)
		}
		return s
	}
	var detail string
	first, last := e.Gaps[0], e.Gaps[len(e.Gaps)-1]
	switch {
	case none:
		detail = "（整个区间）: " + tail()
	case len(e.Gaps) == 1 && first.StartMS == e.FromMS:
		detail = "（首段）: " + lead()
		if e.Unconfirmed > 0 {
			detail += fmt.Sprintf("；其中 %d 根上游尚未确认（confirm=\"0\"）", e.Unconfirmed)
		}
	case len(e.Gaps) == 1 && last.EndMS == e.ToMS:
		detail = "（尾段）: " + tail()
	case len(e.Gaps) == 1:
		detail = fmt.Sprintf("（中段）: %s（%d 根）", formatUTCSecond(first.StartMS), first.Minutes())
	default:
		parts := make([]string, 0, listedGaps)
		for _, g := range e.Gaps[:min(len(e.Gaps), listedGaps)] {
			parts = append(parts, fmt.Sprintf("%s（%d 根）", formatUTCSecond(g.StartMS), g.Minutes()))
		}
		detail = fmt.Sprintf("、共 %d 段: %s", len(e.Gaps), strings.Join(parts, "、"))
		if more := len(e.Gaps) - listedGaps; more > 0 {
			detail += fmt.Sprintf("；另有 %d 段", more)
		}
		if first.StartMS == e.FromMS {
			detail += "；含首段: " + lead()
		}
		if last.EndMS == e.ToMS {
			detail += "；含尾段: " + tail()
		} else if e.Unconfirmed > 0 {
			detail += fmt.Sprintf("；其中 %d 根上游尚未确认（confirm=\"0\"）", e.Unconfirmed)
		}
	}
	return domain.NewFault(domain.FaultInput, domain.ReasonDataGap, fmt.Sprint(first.StartMS), "%s%s", head, detail)
}

func formatUTCSecond(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")
}
