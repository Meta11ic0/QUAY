package dataset

import (
	"fmt"
	"strings"

	"example.com/quay/internal/domain"
)

// Metadata 对应 dataset.json 的全部 16 个字段，字段顺序即 JSON 序列化顺序。
type Metadata struct {
	SchemaVersion      int    `json:"schema_version"`
	Source             string `json:"source"`
	Market             string `json:"market"`
	Instrument         string `json:"instrument"`
	BaseUnit           string `json:"base_unit"`
	QuoteUnit          string `json:"quote_unit"`
	BarMS              int64  `json:"bar_ms"`
	FromMS             int64  `json:"from_ms"`
	ToMS               int64  `json:"to_ms"`
	RowCount           int64  `json:"row_count"`
	TimeMode           string `json:"time_mode"`
	GapPolicy          string `json:"gap_policy"`
	MissingCount       int64  `json:"missing_count"`
	DuplicatesIgnored  int64  `json:"duplicates_ignored"`
	UnconfirmedSkipped int64  `json:"unconfirmed_skipped"`
	BarsSHA256         string `json:"bars_sha256"`
}

// 枚举与固定值。
const (
	SchemaVersionCurrent = 1

	SourceFixture    = "fixture"
	SourceOKXRest    = "okx-rest"
	SourceOKXPaper   = "okx-paper"
	SourceVoyageREST = "voyagefeed-rest"

	TimeModeHistorical = "historical-close"
	TimeModeRecorded   = "recorded-receive"

	GapPolicyDense  = "dense"
	GapPolicySparse = "sparse"
)

var validSources = map[string]bool{
	SourceFixture: true, SourceOKXRest: true, SourceOKXPaper: true, SourceVoyageREST: true,
}

// validateEnums 检查与数据内容无关的元数据硬性条款。
// from/to/row_count/missing 等与 CSV 的交叉核对由 Load 承担。
func (m Metadata) validateEnums() error {
	if m.SchemaVersion != SchemaVersionCurrent {
		return fmt.Errorf("dataset.json: schema_version: 须为 %d，得到 %d", SchemaVersionCurrent, m.SchemaVersion)
	}
	if !validSources[m.Source] {
		return fmt.Errorf("dataset.json: source: 非法值 %q", m.Source)
	}
	switch m.TimeMode {
	case TimeModeHistorical, TimeModeRecorded:
	default:
		return fmt.Errorf("dataset.json: time_mode: 非法值 %q", m.TimeMode)
	}
	switch m.GapPolicy {
	case GapPolicyDense, GapPolicySparse:
	default:
		return fmt.Errorf("dataset.json: gap_policy: 非法值 %q", m.GapPolicy)
	}
	if m.BarMS != 60000 {
		return fmt.Errorf("dataset.json: bar_ms: 须为 60000，得到 %d", m.BarMS)
	}
	if m.DuplicatesIgnored < 0 || m.UnconfirmedSkipped < 0 || m.MissingCount < 0 {
		return fmt.Errorf("dataset.json: 计数字段须非负（missing=%d duplicates=%d unconfirmed=%d）",
			m.MissingCount, m.DuplicatesIgnored, m.UnconfirmedSkipped)
	}
	if m.Source == SourceFixture {
		// D1 定论：duplicates_ignored/unconfirmed_skipped 为生产者统计，
		// fixture 无上游重复与未确认行，validate 恒验 0。
		if m.DuplicatesIgnored != 0 || m.UnconfirmedSkipped != 0 {
			return fmt.Errorf("dataset.json: fixture 数据集的 duplicates_ignored/unconfirmed_skipped 须为 0（得到 %d/%d）",
				m.DuplicatesIgnored, m.UnconfirmedSkipped)
		}
		for field, got := range map[string]string{
			"market": m.Market, "instrument": m.Instrument,
			"base_unit": m.BaseUnit, "quote_unit": m.QuoteUnit,
		} {
			want := map[string]string{
				"market": "fixture-spot", "instrument": "BTC-USDT",
				"base_unit": "BTC", "quote_unit": "USDT",
			}[field]
			if got != want {
				return fmt.Errorf("dataset.json: %s: fixture 数据集须为 %q，得到 %q", field, want, got)
			}
		}
	}
	if m.Source == SourceOKXRest {
		for _, f := range []struct{ field, got, want string }{
			{"market", m.Market, "SPOT"},
			{"instrument", m.Instrument, "BTC-USDT"},
			{"base_unit", m.BaseUnit, "BTC"},
			{"quote_unit", m.QuoteUnit, "USDT"},
			{"time_mode", m.TimeMode, TimeModeHistorical},
			{"gap_policy", m.GapPolicy, GapPolicyDense},
		} {
			if f.got != f.want {
				return fmt.Errorf("dataset.json: %s: okx-rest 数据集须为 %q，得到 %q", f.field, f.want, f.got)
			}
		}
	}
	if m.Source == SourceVoyageREST {
		for _, f := range []struct{ field, value string }{
			{"market", m.Market},
			{"instrument", m.Instrument},
		} {
			if strings.TrimSpace(f.value) == "" {
				return fmt.Errorf("dataset.json: %s: voyagefeed-rest 数据集须为非空文本", f.field)
			}
		}
		for _, f := range []struct{ field, got, want string }{
			{"base_unit", m.BaseUnit, "SHARE"},
			{"quote_unit", m.QuoteUnit, "SIM"},
			{"time_mode", m.TimeMode, TimeModeHistorical},
			{"gap_policy", m.GapPolicy, GapPolicySparse},
		} {
			if f.got != f.want {
				return fmt.Errorf("dataset.json: %s: voyagefeed-rest 数据集须为 %q，得到 %q", f.field, f.want, f.got)
			}
		}
	}
	return nil
}

// metadataKeys 是 dataset.json 的全部 16 个键，顺序即契约顺序。
var metadataKeys = []string{
	"schema_version", "source", "market", "instrument", "base_unit", "quote_unit",
	"bar_ms", "from_ms", "to_ms", "row_count", "time_mode", "gap_policy",
	"missing_count", "duplicates_ignored", "unconfirmed_skipped", "bars_sha256",
}

var metadataSchema = domain.Schema{"": metadataKeys}

// decodeMetadata 严格解码 dataset.json：逐层重复键、任意 null、未知字段（键名精确匹配，
// 大小写不同即拒绝）、尾随内容均拒绝，且 16 个字段必须全部出现。
func decodeMetadata(raw []byte) (Metadata, error) {
	if err := domain.WalkStrict(raw, metadataSchema.Accept); err != nil {
		return Metadata{}, fmt.Errorf("dataset.json: %v", err)
	}
	f, err := domain.Fields(raw)
	if err != nil {
		return Metadata{}, fmt.Errorf("dataset.json: 须为 JSON 对象")
	}
	if miss := domain.Missing(f, metadataKeys...); len(miss) > 0 {
		return Metadata{}, fmt.Errorf("dataset.json: 缺少必填字段 %s", miss[0])
	}
	var m Metadata
	str := func(key string, dst *string) error {
		v, err := domain.DecodeString(f[key])
		if err != nil {
			return fmt.Errorf("dataset.json: %s: %v", key, err)
		}
		*dst = v
		return nil
	}
	num := func(key string, dst *int64) error {
		v, err := domain.DecodeInt(f[key])
		if err != nil {
			return fmt.Errorf("dataset.json: %s: %v", key, err)
		}
		*dst = v
		return nil
	}
	var schema int64
	if err := num("schema_version", &schema); err != nil {
		return Metadata{}, err
	}
	m.SchemaVersion = int(schema)
	for _, step := range []struct {
		key string
		dst *string
	}{
		{"source", &m.Source}, {"market", &m.Market}, {"instrument", &m.Instrument},
		{"base_unit", &m.BaseUnit}, {"quote_unit", &m.QuoteUnit},
		{"time_mode", &m.TimeMode}, {"gap_policy", &m.GapPolicy}, {"bars_sha256", &m.BarsSHA256},
	} {
		if err := str(step.key, step.dst); err != nil {
			return Metadata{}, err
		}
	}
	for _, step := range []struct {
		key string
		dst *int64
	}{
		{"bar_ms", &m.BarMS}, {"from_ms", &m.FromMS}, {"to_ms", &m.ToMS}, {"row_count", &m.RowCount},
		{"missing_count", &m.MissingCount}, {"duplicates_ignored", &m.DuplicatesIgnored},
		{"unconfirmed_skipped", &m.UnconfirmedSkipped},
	} {
		if err := num(step.key, step.dst); err != nil {
			return Metadata{}, err
		}
	}
	return m, nil
}
