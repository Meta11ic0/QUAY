package dataset

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/domain"
)

// S2 追加修正（S1 共识的更正，见 RECORD「S2 评审第二轮」第 1、15 条）：
// sparse 数据集允许首尾与中段留空；dataset.json 以严格规则解码且 16 个字段须全部出现。

func mustLoad(t *testing.T, dir string) *Dataset {
	t.Helper()
	ds, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return ds
}

func loadErr(t *testing.T, dir string) error {
	t.Helper()
	_, err := Load(dir)
	if err == nil {
		t.Fatalf("应报错")
	}
	return err
}

// sparseCase 以黄金样本为基准删除若干数据行，并把元数据改成 sparse。
func sparseCase(t *testing.T, drop []int, mut func(m *Metadata)) string {
	t.Helper()
	return buildDataset(t, func(raw []byte) ([]byte, error) {
		// 从大下标往小下标删，前面的下标不受影响。
		for i := len(drop) - 1; i >= 0; i-- {
			raw = dropBar(t, raw, drop[i])
		}
		return raw, nil
	}, func(m *Metadata) {
		m.GapPolicy = GapPolicySparse
		m.RowCount = int64(5 - len(drop))
		m.MissingCount = int64(len(drop))
		if mut != nil {
			mut(m)
		}
	})
}

func TestLoadSparseGapsAllowed(t *testing.T) {
	cases := []struct {
		desc string
		drop []int
	}{
		{"仅中段空缺", []int{2}},
		{"仅首段空缺", []int{0}},
		{"仅尾段空缺", []int{4}},
		{"首尾空缺", []int{0, 4}},
		{"首中尾空缺", []int{0, 2, 4}},
	}
	for _, c := range cases {
		ds := mustLoad(t, sparseCase(t, c.drop, nil))
		if int64(len(ds.Bars)) != ds.Meta.RowCount || int64(len(c.drop)) != ds.Meta.MissingCount {
			t.Errorf("%s: rows=%d missing=%d", c.desc, len(ds.Bars), ds.Meta.MissingCount)
		}
		if n := CountMissing(ds.Meta.FromMS, ds.Meta.ToMS, ds.Bars); n != ds.Meta.MissingCount {
			t.Errorf("%s: 重算缺口 %d 与声明 %d 不符", c.desc, n, ds.Meta.MissingCount)
		}
	}
}

func TestLoadSparseViolations(t *testing.T) {
	at := func(min int) int64 { return 1735689600000 + int64(min)*60000 }
	cases := []struct {
		desc string
		dir  string
		msg  string
	}{
		{"sparse 的 from 晚于首根开盘", sparseCase(t, nil, func(m *Metadata) { m.FromMS = at(1) }), "之外"},
		{"sparse 的 to 早于末根收盘", sparseCase(t, nil, func(m *Metadata) { m.ToMS = at(4) }), "之外"},
		{"sparse 的区间未对齐分钟", sparseCase(t, nil, func(m *Metadata) { m.FromMS = at(0) + 1 }), "须对齐"},
		{"sparse 的 missing_count 与重算不符", sparseCase(t, []int{2}, func(m *Metadata) { m.MissingCount = 0 }), "missing_count"},
		{"sparse 的 row_count 与实际行数不符", sparseCase(t, []int{2}, func(m *Metadata) { m.RowCount = 5 }), "row_count"},
	}
	for _, c := range cases {
		err := loadErr(t, c.dir)
		var ie *InputError
		if !errors.As(err, &ie) || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: 得到 %v", c.desc, err)
		}
	}
}

func TestMetadataStrictDecoding(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	if err := CreateSample(base); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(base, "dataset.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(base); err != nil {
		t.Fatalf("样本自身的 dataset.json 应通过严格解码: %v", err)
	}
	withMeta := func(t *testing.T, content string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "ds")
		if err := CreateSample(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dataset.json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	s := string(original)
	cases := []struct{ desc, content, msg string }{
		{"重复键", strings.Replace(s, `"row_count": 5`, `"row_count": 5, "row_count": 5`, 1), "row_count: 重复的键"},
		{"键名大小写变体", strings.Replace(s, `"row_count"`, `"Row_count"`, 1), "未知字段 Row_count"},
		{"尾随垃圾", s + " garbage", "尾随"},
		{"尾随第二个对象", s + ` {"schema_version": 1}`, "尾随"},
		{"缺 row_count", strings.Replace(s, `"row_count": 5,`, ``, 1), "缺少必填字段 row_count"},
		{"缺 missing_count（零值字段）", strings.Replace(s, `"missing_count": 0,`, ``, 1), "缺少必填字段 missing_count"},
		{"缺 duplicates_ignored（零值字段）", strings.Replace(s, `"duplicates_ignored": 0,`, ``, 1), "缺少必填字段 duplicates_ignored"},
		{"缺 unconfirmed_skipped（零值字段）", strings.Replace(s, `"unconfirmed_skipped": 0,`, ``, 1), "缺少必填字段 unconfirmed_skipped"},
		{"字段为 null", strings.Replace(s, `"duplicates_ignored": 0`, `"duplicates_ignored": null`, 1), "不允许 null"},
		{"整数写成字符串", strings.Replace(s, `"row_count": 5`, `"row_count": "5"`, 1), "row_count: 须为整数"},
		{"整数带小数", strings.Replace(s, `"bar_ms": 60000`, `"bar_ms": 60000.0`, 1), "bar_ms: 须为整数"},
		{"字符串写成数字", strings.Replace(s, `"source": "fixture"`, `"source": 1`, 1), "source: 须为字符串"},
	}
	for _, c := range cases {
		err := loadErr(t, withMeta(t, c.content))
		var ie *InputError
		if !errors.As(err, &ie) || !strings.Contains(err.Error(), "dataset.json") || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: 得到 %v", c.desc, err)
		}
	}
	// JSON 文件里的 CRLF 是合法空白。
	if _, err := Load(withMeta(t, strings.ReplaceAll(s, "\n", "\r\n"))); err != nil {
		t.Errorf("CRLF 的 dataset.json 应合法: %v", err)
	}
}

// 输入是目录而非文件：归输入错误退 2，与 backtest 对 --config、--signals 的处理一致。
func TestInputIsDirectoryIsInputError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ds")
	if err := CreateSample(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "bars.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "bars.csv"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := loadErr(t, dir)
	var ie *InputError
	if !errors.As(err, &ie) || !strings.Contains(err.Error(), "是目录而非文件") {
		t.Fatalf("bars.csv 是目录应归输入错误: %v", err)
	}
	if _, err := ReadFile(filepath.Join(dir, "bars.csv")); !errors.As(err, &ie) {
		t.Fatalf("ReadFile 对目录应返回输入错误: %v", err)
	}
	// dataset.json 是目录时同理。
	dir = filepath.Join(t.TempDir(), "ds2")
	if err := CreateSample(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "dataset.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dataset.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := loadErr(t, dir); !errors.As(err, &ie) || !strings.Contains(err.Error(), "dataset.json: 是目录而非文件") {
		t.Fatalf("dataset.json 是目录应归输入错误: %v", err)
	}
}

// 区间端点写错（例如把秒当成毫秒）时缺口数与声明不符，必须立即拒绝。
// 缺口数由「槽位总数减已发布根数」算出，不逐槽枚举；若退回枚举，290 亿个槽位要空转数分钟。
func TestHugeSparseWindowRejectedWithoutEnumeration(t *testing.T) {
	at := func(min int) int64 { return 1735689600000 + int64(min)*60000 }
	dir := sparseCase(t, nil, func(m *Metadata) { m.ToMS = at(0) + 60000*29_000_000_000 })
	start := time.Now()
	err := loadErr(t, dir)
	// 逐槽枚举版在本例要跑一分多钟（低于 go test 的默认超时，单靠「会不会挂起」没有检出力），
	// 所以断言耗时上界，让「退回枚举」成为会失败的变异。
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("290 亿槽位的窗口耗时 %v，疑似退回了逐槽枚举", elapsed)
	}
	var ie *InputError
	if !errors.As(err, &ie) || !strings.Contains(err.Error(), "missing_count") {
		t.Fatalf("离谱的大区间应立即以缺口数不符拒绝: %v", err)
	}
}

// atMs 返回黄金样本第 min 分钟的毫秒时刻。
func atMs(min int) int64 { return 1735689600000 + int64(min)*60000 }

// flatBars 返回从 00:00 起 n 根开盘等于收盘的连续 K 线。
func flatBars(n int) []domain.Candle {
	out := make([]domain.Candle, n)
	for i := range out {
		p := domain.MustFixed("100")
		out[i] = domain.Candle{
			OpenTimeMS: atMs(i), CloseTimeMS: atMs(i + 1), AvailableAtMS: atMs(i + 1),
			Open: p, High: p, Low: p, Close: p, Volume: domain.MustFixed("10"),
		}
	}
	return out
}

// Gaps 覆盖首段、中段、尾段与多段空缺；各段分钟数之和等于 CountMissing，
// 首段起点与加载时定位的首个缺口是同一份结果。
func TestGaps(t *testing.T) {
	if got := Gaps(atMs(0), atMs(5), flatBars(5)); len(got) != 0 {
		t.Fatalf("稠密无缺口应返回空: %v", got)
	}
	cases := []struct {
		desc string
		drop []int
		want [][2]int64
	}{
		{"仅首段", []int{0}, [][2]int64{{atMs(0), atMs(1)}}},
		{"仅中段", []int{2}, [][2]int64{{atMs(2), atMs(3)}}},
		{"仅尾段", []int{4}, [][2]int64{{atMs(4), atMs(5)}}},
		{"首尾", []int{0, 4}, [][2]int64{{atMs(0), atMs(1)}, {atMs(4), atMs(5)}}},
		{"中段两处", []int{1, 3}, [][2]int64{{atMs(1), atMs(2)}, {atMs(3), atMs(4)}}},
		{"首中尾", []int{0, 2, 4}, [][2]int64{{atMs(0), atMs(1)}, {atMs(2), atMs(3)}, {atMs(4), atMs(5)}}},
		{"连续多根", []int{1, 2, 3}, [][2]int64{{atMs(1), atMs(4)}}},
	}
	for _, c := range cases {
		all := flatBars(5)
		bars := all[:0]
		for i, b := range all {
			keep := true
			for _, d := range c.drop {
				if i == d {
					keep = false
				}
			}
			if keep {
				bars = append(bars, b)
			}
		}
		gaps := Gaps(atMs(0), atMs(5), bars)
		if len(gaps) != len(c.want) {
			t.Fatalf("%s: 段数 %d, want %d", c.desc, len(gaps), len(c.want))
		}
		var minutes int64
		prevEnd := atMs(0)
		for i, g := range gaps {
			if g.StartMS != c.want[i][0] || g.EndMS != c.want[i][1] {
				t.Errorf("%s: 第 %d 段 [%d,%d), want [%d,%d)", c.desc, i, g.StartMS, g.EndMS, c.want[i][0], c.want[i][1])
			}
			// 升序、不重叠、每段至少一分钟、端点对齐分钟。
			if g.StartMS < prevEnd || g.Minutes() < 1 || g.StartMS%60000 != 0 || g.EndMS%60000 != 0 {
				t.Errorf("%s: 第 %d 段不合法: %+v", c.desc, i, g)
			}
			prevEnd = g.EndMS
			minutes += g.Minutes()
		}
		if minutes != CountMissing(atMs(0), atMs(5), bars) || minutes != int64(len(c.drop)) {
			t.Errorf("%s: 各段分钟数之和 %d 不等于缺口数", c.desc, minutes)
		}
		if gaps[0].StartMS != firstMissingSlot(atMs(0), atMs(5), bars) {
			t.Errorf("%s: 首段起点应等于加载时定位的首个缺口", c.desc)
		}
	}
	// Contains 左闭右开。
	g := Gap{StartMS: atMs(2), EndMS: atMs(3)}
	if !g.Contains(atMs(2)) || !g.Contains(atMs(3)-1) || g.Contains(atMs(3)) || g.Contains(atMs(2)-1) {
		t.Fatal("Contains 应为左闭右开")
	}
}
