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

// slot 是第 i 个分钟槽位的开盘毫秒，与黄金样本同一个起点。
func slot(i int64) int64 { return 1735689600000 + i*domain.BarMs }

func fixed(t *testing.T, s string) domain.Fixed {
	t.Helper()
	v, err := domain.ParseFixed(s)
	if err != nil {
		t.Fatalf("准备数据有误，%s 不是合法的定点数: %v", s, err)
	}
	return v
}

// distinctRows 是五行各列互不相同的行。黄金样本的第 1、3、4、5 根开高低收相同、成交量全是 10，
// 单靠它检不出列接错（比如 open 与 low 对调）；这五行每一列的五个值都不一样，任何两列对调都会报出来。
func distinctRows(t *testing.T) []Row {
	t.Helper()
	type v struct{ o, h, l, c, vol string }
	vals := []v{
		{"100.10", "101.20", "99.30", "100.40", "1.50"},
		{"102.60", "103.70", "101.80", "102.90", "2.61"},
		{"104.11", "105.12", "103.13", "104.14", "3.72000001"},
		{"106.15", "107.16", "105.17", "106.18", "4.8"},
		{"108.19", "109.20", "107.21", "108.22", "5.00000009"},
	}
	rows := make([]Row, len(vals))
	for i, x := range vals {
		rows[i] = Row{OpenMS: slot(int64(i)), Open: fixed(t, x.o), High: fixed(t, x.h), Low: fixed(t, x.l),
			Close: fixed(t, x.c), Volume: fixed(t, x.vol), Confirmed: true, Attempt: 1}
	}
	return rows
}

// goldenRows 把嵌入的黄金样本改写成适配器给出的行（全部已确认）。
func goldenRows(t *testing.T) []Row {
	t.Helper()
	bars, err := parseBarsLines(embeddedSample)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]Row, len(bars))
	for i, b := range bars {
		rows[i] = Row{OpenMS: b.OpenTimeMS, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close,
			Volume: b.Volume, Confirmed: true, Attempt: 1}
	}
	return rows
}

func okxInput(bars []domain.Candle, stats MergeStats, slots int64) BuildInput {
	return BuildInput{
		Source: SourceOKXRest, Market: "SPOT", Instrument: "BTC-USDT", BaseUnit: "BTC", QuoteUnit: "USDT",
		FromMS: slot(0), ToMS: slot(slots), Bars: bars,
		DuplicatesIgnored: stats.DuplicatesIgnored, UnconfirmedSkipped: stats.UnconfirmedSkipped, UnconfirmedAt: stats.UnconfirmedAt,
	}
}

// render 走一遍 Merge 与 Build，返回 bars.csv 的文本；缺口等错误直接让用例失败。
func render(t *testing.T, rows []Row, slots int64) (string, MergeStats) {
	t.Helper()
	bars, stats, conflict := Merge(rows, slot(0), slot(slots))
	if conflict != nil {
		t.Fatalf("准备数据不应冲突: %+v", conflict)
	}
	files, err := Build(okxInput(bars, stats, slots))
	if err != nil {
		t.Fatalf("准备数据应能生成数据集: %v", err)
	}
	return string(files.BarsCSV), stats
}

// 五行各列互不相同的行，按到达顺序给出（新的在前），渲染出的 bars.csv 等于手写的期望：升序、
// 三列时间由数据集生成、数值写成 8 位小数。整数价格文本与 6 至 8 位小数的成交量都原样成值。
func TestMergeDistinctColumns(t *testing.T) {
	rows := distinctRows(t)
	got, stats := render(t, []Row{rows[4], rows[2], rows[0], rows[3], rows[1]}, 5)
	want := barsHeaderLine +
		"1735689600000,1735689660000,1735689660000,,100.10000000,101.20000000,99.30000000,100.40000000,1.50000000\n" +
		"1735689660000,1735689720000,1735689720000,,102.60000000,103.70000000,101.80000000,102.90000000,2.61000000\n" +
		"1735689720000,1735689780000,1735689780000,,104.11000000,105.12000000,103.13000000,104.14000000,3.72000001\n" +
		"1735689780000,1735689840000,1735689840000,,106.15000000,107.16000000,105.17000000,106.18000000,4.80000000\n" +
		"1735689840000,1735689900000,1735689900000,,108.19000000,109.20000000,107.21000000,108.22000000,5.00000009\n"
	if got != want {
		t.Errorf("bars.csv 不符:\n got:\n%s\nwant:\n%s", got, want)
	}
	if !isZero(stats) {
		t.Errorf("没有重复与未确认时计数应为零: %+v", stats)
	}
}

// 三行的全部六种排列渲染出同一份 bars.csv：结果与到达顺序无关。
func TestMergeArrivalOrderIrrelevant(t *testing.T) {
	rows := distinctRows(t)[:3]
	want, _ := render(t, rows, 3)
	perm := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	for _, p := range perm {
		got, _ := render(t, []Row{rows[p[0]], rows[p[1]], rows[p[2]]}, 3)
		if got != want {
			t.Errorf("到达顺序 %v 的结果不同:\n%s", p, got)
		}
	}
}

// 两个计数：重复按「同键同值的多余行数」计，未确认按「窗口内被丢弃的未确认行数」计，窗口外的行什么都不计。
// 各例的计数互不相同，对调两个计数会报出来。
func TestMergeCounts(t *testing.T) {
	rows := distinctRows(t)
	unconfirmed := func(base Row) Row { r := base; r.Confirmed = false; return r }
	otherClose := func(base Row) Row { r := base; r.Close = fixed(t, "55.55"); return r }
	cases := []struct {
		desc         string
		rows         []Row
		dups, unconf int64
	}{
		{"页内一份重复", []Row{rows[0], rows[1], rows[2], rows[3], rows[4], rows[2]}, 1, 0},
		{"跨页两份重复", []Row{rows[0], rows[1], rows[4], rows[2], rows[3], rows[1], rows[4]}, 2, 0},
		{"三份同值只留一份", []Row{rows[0], rows[0], rows[0], rows[1], rows[2], rows[3], rows[4]}, 2, 0},
		{"三份重复加一份未确认", []Row{rows[0], rows[1], rows[1], rows[2], rows[3], rows[3], rows[3], unconfirmed(rows[4]), rows[4]}, 3, 1},
		{"五份重复加两份未确认", []Row{rows[0], rows[0], rows[1], rows[1], rows[1], rows[2], unconfirmed(rows[3]), rows[3], rows[3], unconfirmed(rows[4]), rows[4], rows[4]}, 5, 2},
		{"同键两份未确认异值", []Row{rows[0], rows[1], rows[2], rows[3], rows[4], unconfirmed(rows[4]), unconfirmed(otherClose(rows[4]))}, 0, 2},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			got, stats := render(t, c.rows, 5)
			if stats.DuplicatesIgnored != c.dups || stats.UnconfirmedSkipped != c.unconf {
				t.Errorf("计数应为重复 %d、未确认 %d，得到 %d、%d", c.dups, c.unconf, stats.DuplicatesIgnored, stats.UnconfirmedSkipped)
			}
			if want, _ := render(t, rows, 5); got != want {
				t.Errorf("重复与未确认不应改变渲染结果:\n%s", got)
			}
		})
	}
	// 窗口外的行不计数：早于 from 的（末页会带回来）、不早于 to 的都不算。
	before, after := rows[0], rows[4]
	before.OpenMS, before.Attempt = slot(-1), 2
	after.OpenMS, after.Attempt = slot(5), 2
	outside := []Row{before, after, unconfirmed(before), unconfirmed(after), rows[0], rows[1], rows[2], rows[3], rows[4]}
	if _, stats := render(t, outside, 5); !isZero(stats) {
		t.Errorf("窗口外的行不应计数: %+v", stats)
	}
}

// 同键不同值是冲突：只比开高低收与成交量，只有成交量不同也算；记的是到达顺序里的第一个冲突，
// 两个版本与它们的证据序号都留下。未确认的副本不参与冲突判定。
func TestMergeConflict(t *testing.T) {
	rows := distinctRows(t)
	base := rows[1]
	volDiff := base
	volDiff.Volume = fixed(t, "9.99")
	volDiff.Attempt = 4
	third := base
	third.Close = fixed(t, "88.88")
	third.Attempt = 7
	bars, _, conflict := Merge([]Row{rows[0], base, volDiff, third, rows[2]}, slot(0), slot(5))
	if conflict == nil || conflict.OpenMS != base.OpenMS {
		t.Fatalf("应报开盘 %d 的冲突: %+v", base.OpenMS, conflict)
	}
	if conflict.First != base || conflict.Second != volDiff {
		t.Errorf("应记下到达顺序里的第一个冲突（第 %d、%d 次尝试）: %+v", base.Attempt, volDiff.Attempt, conflict)
	}
	if len(bars) != 3 || bars[1].Open != base.Open || bars[1].Volume != base.Volume {
		t.Errorf("冲突时保留先到的一份: %+v", bars)
	}
	// 同键的已确认行与未确认行并存不算冲突，即使取值不同。
	other := base
	other.Confirmed, other.High, other.Attempt = false, fixed(t, "77.77"), 9
	_, stats, conflict := Merge([]Row{rows[0], rows[2], rows[3], rows[4], base, other}, slot(0), slot(5))
	if conflict != nil || stats.UnconfirmedSkipped != 1 {
		t.Errorf("已确认加未确认异值不应冲突: %+v %+v", conflict, stats)
	}
}

// 黄金锚：黄金五根的 OKX 形态——新的在前，末页带着 from 之前的一行，另有一份跨页重复与一份同键异值的未确认副本。
// 产出的 bars.csv 与 testdata/golden/bars.csv 逐字节相同，dataset.json 是手写的整文件。
func TestBuildGoldenAnchor(t *testing.T) {
	rows := goldenRows(t)
	before := rows[0]
	before.OpenMS, before.Attempt = slot(-1), 2
	unconf := rows[2]
	unconf.Confirmed, unconf.Close, unconf.Attempt = false, fixed(t, "111.11"), 2
	arrive := []Row{before, rows[0], rows[4], unconf, rows[3], rows[2], rows[1], rows[2]}
	arrive[5].Attempt = 2 // 跨页重复：第二页又带回 00:01
	bars, stats, conflict := Merge(arrive, slot(0), slot(5))
	if conflict != nil {
		t.Fatalf("黄金锚不应冲突: %+v", conflict)
	}
	files, err := Build(okxInput(bars, stats, 5))
	if err != nil {
		t.Fatal(err)
	}
	if string(files.BarsCSV) != string(embeddedSample) {
		t.Errorf("bars.csv 应与 testdata/golden/bars.csv 逐字节相同:\n%s", files.BarsCSV)
	}
	want := `{
  "schema_version": 1,
  "source": "okx-rest",
  "market": "SPOT",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bar_ms": 60000,
  "from_ms": 1735689600000,
  "to_ms": 1735689900000,
  "row_count": 5,
  "time_mode": "historical-close",
  "gap_policy": "dense",
  "missing_count": 0,
  "duplicates_ignored": 1,
  "unconfirmed_skipped": 1,
  "bars_sha256": "650cc9f7ee0df235658aa896e91d458dc522d1b5f244b575674dd94ca21f22bd"
}
`
	if string(files.DatasetJSON) != want {
		t.Errorf("dataset.json 不符:\n got:\n%s\nwant:\n%s", files.DatasetJSON, want)
	}
	if files.Meta.RowCount != 5 || files.Meta.Source != SourceOKXRest || files.Meta.MissingCount != 0 {
		t.Errorf("元数据不符: %+v", files.Meta)
	}
}

// Build 的产出写出后能被 Load 原样接受（Build、写出、Load 的往返）；两次 Build 的字节相同。
func TestBuildRoundTrip(t *testing.T) {
	rows := distinctRows(t)
	bars, stats, _ := Merge([]Row{rows[3], rows[0], rows[4], rows[1], rows[2]}, slot(0), slot(5))
	files, err := Build(okxInput(bars, stats, 5))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Build(okxInput(bars, stats, 5))
	if err != nil || string(again.BarsCSV) != string(files.BarsCSV) || string(again.DatasetJSON) != string(files.DatasetJSON) {
		t.Fatalf("两次 Build 应逐字节相同: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "ds")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bars.csv"), files.BarsCSV, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dataset.json"), files.DatasetJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	ds, err := Load(dir)
	if err != nil {
		t.Fatalf("Load 应原样接受 fetch 的产出: %v", err)
	}
	if ds.Meta != files.Meta || len(ds.Bars) != 5 {
		t.Errorf("Load 读回的内容不符: %+v", ds.Meta)
	}
	for i, b := range ds.Bars {
		if b != bars[i] {
			t.Errorf("第 %d 根不符: %+v", i, b)
		}
	}
}

func TestBuildVoyageSparse(t *testing.T) {
	rows := goldenRows(t)
	bars, stats, conflict := Merge([]Row{rows[3], rows[1], rows[3]}, slot(0), slot(5))
	if conflict != nil {
		t.Fatalf("相同重复行不应冲突: %+v", conflict)
	}
	in := BuildInput{
		Source: SourceVoyageREST, Market: "one-piece-dev", Instrument: "D14001F4649BOP",
		BaseUnit: "SHARE", QuoteUnit: "SIM", GapPolicy: GapPolicySparse,
		FromMS: slot(0), ToMS: slot(5), Bars: bars, DuplicatesIgnored: stats.DuplicatesIgnored,
	}
	files, err := Build(in)
	if err != nil {
		t.Fatalf("首、中、尾缺口共存的稀疏数据集应通过: %v", err)
	}
	if files.Meta.GapPolicy != GapPolicySparse || files.Meta.RowCount != 2 ||
		files.Meta.MissingCount != 3 || files.Meta.DuplicatesIgnored != 1 {
		t.Fatalf("稀疏元数据计数不符: %+v", files.Meta)
	}
	dir := t.TempDir()
	for name, data := range map[string][]byte{"bars.csv": files.BarsCSV, "dataset.json": files.DatasetJSON} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := Load(dir)
	if err != nil {
		t.Fatalf("生成的数据集应可重新加载: %v", err)
	}
	if ds.Meta != files.Meta || len(ds.Bars) != 2 || ds.Bars[0].OpenTimeMS != slot(1) || ds.Bars[1].OpenTimeMS != slot(3) {
		t.Fatalf("重载的数据集不符: %+v", ds)
	}

	in.Bars = nil
	files, err = Build(in)
	var gap *GapError
	if !errors.As(err, &gap) || gap.missing() != 5 || gap.Fault().Reason != domain.ReasonDataGap ||
		len(files.BarsCSV) != 0 || len(files.DatasetJSON) != 0 {
		t.Fatalf("没有确认 K 线须拒绝发布: %+v, %v", files, err)
	}
}

// 首、中、尾与多段缺口：返回 *GapError，位置是首个缺口槽位，退出 2，原因码 data_gap；
// 消息按形态给出能直接用于调整 --from 或 --to 的事实。重复与未确认不改变缺口数。
func TestBuildGap(t *testing.T) {
	rows := distinctRows(t)
	unconf := rows[4]
	unconf.Confirmed = false
	long := make([]Row, 9)
	for i := range long {
		long[i] = rows[i%5]
		long[i].OpenMS = slot(int64(i))
	}
	keep := func(idx ...int64) []Row {
		out := make([]Row, len(idx))
		for i, k := range idx {
			out[i] = long[k]
		}
		return out
	}
	cases := []struct {
		desc   string
		rows   []Row
		unconf int64  // 缺口里未确认的根数
		where  string // 位置：首个缺口槽位
		first  int64  // 首根开盘；0 表示没有
		last   int64  // 末根收盘；0 表示没有
		msg    string
	}{
		{"首段", keep(1, 2, 3, 4), 0, "1735689600000", slot(1), slot(5),
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 4 根，缺 1 根（首段）: 最早一根开盘于 2025-01-01T00:01:00Z，晚于 --from"},
		{"尾段", keep(0, 1, 2, 3), 0, "1735689840000", slot(0), slot(4),
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 4 根，缺 1 根（尾段）: 最后一根收盘于 2025-01-01T00:04:00Z，未到 --to 2025-01-01T00:05:00Z"},
		{"尾段且缺口里的那根未确认", append(keep(0, 1, 2, 3), unconf), 1, "1735689840000", slot(0), slot(4),
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 4 根，缺 1 根（尾段）: 最后一根收盘于 2025-01-01T00:04:00Z，未到 --to 2025-01-01T00:05:00Z；其中 1 根上游尚未确认（confirm=\"0\"）"},
		{"中段", keep(0, 1, 3, 4), 0, "1735689720000", slot(0), slot(5),
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 4 根，缺 1 根（中段）: 2025-01-01T00:02:00Z（1 根）"},
		{"两段：中段与尾段", keep(0, 1, 3), 0, "1735689720000", slot(0), slot(4),
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 3 根，缺 2 根、共 2 段: 2025-01-01T00:02:00Z（1 根）、2025-01-01T00:04:00Z（1 根）；含尾段: 最后一根收盘于 2025-01-01T00:04:00Z，未到 --to 2025-01-01T00:05:00Z"},
		{"整个区间没有已确认的 K 线", []Row{unconf}, 1, "1735689600000", 0, 0,
			"区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z 应有 5 根，实得 0 根，缺 5 根（整个区间）: 区间内没有任何已确认的 K 线；其中 1 根上游尚未确认（confirm=\"0\"）"},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			bars, stats, conflict := Merge(c.rows, slot(0), slot(5))
			if conflict != nil {
				t.Fatalf("不应冲突: %+v", conflict)
			}
			_, err := Build(okxInput(bars, stats, 5))
			var ge *GapError
			if !errors.As(err, &ge) {
				t.Fatalf("应返回 *GapError: %v", err)
			}
			fault := ge.Fault()
			var f *domain.Fault
			if !errors.As(fault, &f) || f.Kind != domain.FaultInput || f.Reason != domain.ReasonDataGap || domain.ExitCodeOf(fault) != 2 {
				t.Errorf("应是数据契约错误（退 2、data_gap）: %+v", f)
			}
			if f.Location != c.where || f.Message != c.msg {
				t.Errorf("位置与消息不符:\n got %s %q\nwant %s %q", f.Location, f.Message, c.where, c.msg)
			}
			if ge.FirstOpenMS != c.first || ge.LastCloseMS != c.last || ge.Unconfirmed != c.unconf {
				t.Errorf("缺口事实不符: 首根 %d（应为 %d）末根 %d（应为 %d）未确认 %d（应为 %d）",
					ge.FirstOpenMS, c.first, ge.LastCloseMS, c.last, ge.Unconfirmed, c.unconf)
			}
		})
	}
	// 重复与缺口并存：缺 2 根加 3 份重复，缺口数不受重复影响。
	dup := keep(0, 1, 4)
	dup = append(dup, long[0], long[1], long[1])
	bars, stats, _ := Merge(dup, slot(0), slot(5))
	_, err := Build(okxInput(bars, stats, 5))
	var ge *GapError
	if !errors.As(err, &ge) || ge.missing() != 2 || stats.DuplicatesIgnored != 3 {
		t.Errorf("缺口应为 2 根、重复 3 份: %v %+v", err, stats)
	}
}

// 超过列出的段数时写「另有 N 段」：九根里隔一根缺一根，共 4 段中段缺口加 1 段尾段，共 5 段全部列出；
// 再多一段时只列前 5 段。
func TestBuildGapManySegments(t *testing.T) {
	rows := distinctRows(t)
	mk := func(n int, keep func(i int) bool) *GapError {
		var in []Row
		for i := 0; i < n; i++ {
			if keep(i) {
				r := rows[i%5]
				r.OpenMS = slot(int64(i))
				in = append(in, r)
			}
		}
		bars, stats, _ := Merge(in, slot(0), slot(int64(n)))
		_, err := Build(BuildInput{FromMS: slot(0), ToMS: slot(int64(n)), Bars: bars,
			DuplicatesIgnored: stats.DuplicatesIgnored, UnconfirmedSkipped: stats.UnconfirmedSkipped})
		var ge *GapError
		if !errors.As(err, &ge) {
			t.Fatalf("应有缺口: %v", err)
		}
		t.Logf("段数 %d: %s", len(ge.Gaps), ge.Fault().Message)
		return ge
	}
	if ge := mk(10, func(i int) bool { return i%2 == 0 }); len(ge.Gaps) != 5 || strings.Contains(ge.Fault().Message, "另有") || !strings.Contains(ge.Fault().Message, "含尾段") {
		t.Errorf("5 段应全部列出并注明尾段: %s", ge.Fault().Message)
	}
	if ge := mk(12, func(i int) bool { return i%2 == 0 }); len(ge.Gaps) != 6 || !strings.Contains(ge.Fault().Message, "另有 1 段") || !strings.Contains(ge.Fault().Message, "含尾段") {
		t.Errorf("6 段应只列前 5 段并写另有 1 段: %s", ge.Fault().Message)
	}
}

// 31 天满页是 44,640 根：Build 的结果 row_count 正确，并且足够快（整点检查不设苛刻的上界）。
func TestBuildThirtyOneDays(t *testing.T) {
	const n = 44640
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = Row{OpenMS: slot(int64(i)), Open: fixed(t, "100.10"), High: fixed(t, "101.20"), Low: fixed(t, "99.30"),
			Close: fixed(t, "100.40"), Volume: fixed(t, "1.50"), Confirmed: true}
	}
	start := time.Now()
	bars, stats, conflict := Merge(rows, slot(0), slot(n))
	if conflict != nil {
		t.Fatal("不应冲突")
	}
	files, err := Build(okxInput(bars, stats, n))
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("31 天的合并与渲染过慢: %v", elapsed)
	}
	if files.Meta.RowCount != n || files.Meta.MissingCount != 0 || strings.Count(string(files.BarsCSV), "\n") != n+1 {
		t.Errorf("元数据或行数不符: %+v", files.Meta)
	}
	if _, err := Build(BuildInput{FromMS: slot(0), ToMS: slot(n), Bars: bars[:n-1]}); err == nil {
		t.Errorf("少一根应报缺口")
	}
}

func isZero(s MergeStats) bool {
	return s.DuplicatesIgnored == 0 && s.UnconfirmedSkipped == 0 && len(s.UnconfirmedAt) == 0
}
