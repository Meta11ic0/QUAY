package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/report"
)

const (
	goldenSignalsSettings = "../../testdata/golden/signals-settings.json"
	goldenSMASettings     = "../../testdata/golden/sma-settings.json"
	goldenSignalsCSV      = "../../testdata/golden/signals.csv"
)

// 三份黄金输入文件的 SHA-256。
var goldenInputFingerprints = map[string]string{
	goldenSignalsSettings: "7192bc469110796ec6b49cc442944755ed2205d5a2701a8a834d6d7d383ffb74",
	goldenSMASettings:     "6a2090527cbe7486a264bc71e68a3cb763aa5b31e8bae525549cc4110dbffa43",
	goldenSignalsCSV:      "a59f52080d78ac84759c2bc3c19368a48dd647944fb7ce410326463b5fe5ef0b",
}

// 黄金期望值是按设计书第 8 节手算后写下的整文件文本（含表头与末尾换行），只在此处存放。
const goldenExternalSignals = `source,id,event_time_ms,available_at_ms,target_base,result,reason
fixture,buy-1,1735689660000,1735689660000,1.00000000,accepted,
fixture,sell-1,1735689780000,1735689780000,0.00000000,accepted,
`

const goldenExternalOrders = `source,signal_id,target_base,side,qty,status,reason,zero_volume_skips
fixture,buy-1,1.00000000,buy,1.00000000,filled,,0
fixture,sell-1,0.00000000,sell,1.00000000,filled,,0
`

const goldenExternalFills = `source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after
fixture,buy-1,buy,1.00000000,111.10000000,111.10000000,1.11100000,1735689720000,1735689780000,887.78900000,1.00000000
fixture,sell-1,sell,1.00000000,118.80000000,118.80000000,1.18800000,1735689840000,1735689900000,1005.40100000,0.00000000
`

const goldenExternalEquity = `bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown
1735689600000,1735689660000,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000
1735689660000,1735689720000,101.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000
1735689720000,1735689780000,110.00000000,887.78900000,1.00000000,997.78900000,0.00221100
1735689780000,1735689840000,120.00000000,887.78900000,1.00000000,1007.78900000,0.00000000
1735689840000,1735689900000,120.00000000,1005.40100000,0.00000000,1005.40100000,0.00236954
`

const goldenSMAOutSignals = `source,id,event_time_ms,available_at_ms,target_base,result,reason
sma-target-v1,1735689660000,1735689720000,1735689720000,0.01000000,accepted,
`

const goldenSMAOrders = `source,signal_id,target_base,side,qty,status,reason,zero_volume_skips
sma-target-v1,1735689660000,0.01000000,buy,0.01000000,filled,,0
`

const goldenSMAFills = `source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after
sma-target-v1,1735689660000,buy,0.01000000,120.06000000,1.20060000,0.00120060,1735689780000,1735689840000,998.79819940,0.01000000
`

const goldenSMAEquity = `bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown
1735689600000,1735689660000,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000
1735689660000,1735689720000,101.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000
1735689720000,1735689780000,110.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000
1735689780000,1735689840000,120.00000000,998.79819940,0.01000000,999.99819940,0.00000180
1735689840000,1735689900000,120.00000000,998.79819940,0.01000000,999.99819940,0.00000180
`

const (
	signalsHeader = "source,id,event_time_ms,available_at_ms,target_base,result,reason\n"
	ordersHeader  = "source,signal_id,target_base,side,qty,status,reason,zero_volume_skips\n"
	fillsHeader   = "source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after\n"
	equityHeader  = "bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown\n"
)

var goldenExternalFiles = map[string]string{
	"signals.csv": goldenExternalSignals, "orders.csv": goldenExternalOrders,
	"fills.csv": goldenExternalFills, "equity.csv": goldenExternalEquity,
}

var goldenSMAFiles = map[string]string{
	"signals.csv": goldenSMAOutSignals, "orders.csv": goldenSMAOrders,
	"fills.csv": goldenSMAFills, "equity.csv": goldenSMAEquity,
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum)
}

// at 返回黄金样本第 minute 分钟的毫秒时刻。
func at(minute int) int64 { return 1735689600000 + int64(minute)*60000 }

func TestGoldenInputFingerprints(t *testing.T) {
	for path, want := range goldenInputFingerprints {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := sha256Hex(raw); got != want {
			t.Errorf("%s 的指纹变为 %s（期望 %s）；改黄金输入须同步更新本测试与 RECORD", path, got, want)
		}
		if strings.ContainsRune(string(raw), '\r') {
			t.Errorf("%s 含 CR", path)
		}
	}
}

// ws 是一个临时工作区，内含由 sample 生成的黄金数据集。
type ws struct {
	root string
	data string
}

func newWS(t *testing.T) *ws {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "golden-data")
	var out, errb bytes.Buffer
	if code := runSample(&out, &errb, []string{"--out", data}); code != 0 {
		t.Fatalf("准备黄金数据集失败: %d %s", code, errb.String())
	}
	return &ws{root: root, data: data}
}

// write 在工作区写一个文件并返回路径。
func (w *ws) write(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(w.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// goldenBarLines 返回黄金数据集 bars.csv 的各行（含表头）。
func (w *ws) goldenBarLines(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(mustRead(t, filepath.Join(w.data, "bars.csv")), "\n"), "\n")
}

func runBT(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	code = runBacktest(&out, &errb, args)
	return out.String(), errb.String(), code
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return string(raw)
}

// wantFiles 逐字节比较输出目录里的四个账本 CSV，并核对目录恰好是成功运行的七个文件与账本不变量。
// 七个文件按名集断言：有 report.html、没有 failure.json，没有临时文件残留。
func wantFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	for name, w := range want {
		if got := mustRead(t, filepath.Join(dir, name)); got != w {
			t.Errorf("%s 与手算期望不符:\n got:\n%s\nwant:\n%s", name, got, w)
		}
	}
	if len(want) != len(report.LedgerFiles) {
		t.Errorf("期望应恰好列出四个账本 CSV: %v", want)
	}
	wantNames(t, dir, report.SuccessFiles)
	checkLedger(t, dir)
}

// wantNames 核对目录里的条目名恰为 names（顺序不计），且没有 .tmp 残留。
func wantNames(t *testing.T, dir string, names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = true
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("输出目录有临时文件残留: %s", e.Name())
		}
	}
	if len(entries) != len(names) {
		t.Errorf("输出目录应恰好 %d 个条目，得到 %d: %v", len(names), len(entries), entries)
	}
	for _, n := range names {
		if !got[n] {
			t.Errorf("输出目录缺少 %s", n)
		}
		delete(got, n)
	}
	for extra := range got {
		t.Errorf("输出目录含多余条目: %s", extra)
	}
}

// checkLedger 是输出文件的共用不变量：signals.csv 的 accepted 数等于 orders.csv 行数
// 等于各终态之和，fills.csv 行数等于 filled 数。
func checkLedger(t *testing.T, dir string) {
	t.Helper()
	dataRows := func(name string) []string {
		lines := strings.Split(strings.TrimSuffix(mustRead(t, filepath.Join(dir, name)), "\n"), "\n")
		return lines[1:]
	}
	accepted, term := 0, map[string]int{}
	for _, l := range dataRows("signals.csv") {
		if strings.Split(l, ",")[5] == "accepted" {
			accepted++
		}
	}
	orders := dataRows("orders.csv")
	for _, l := range orders {
		term[strings.Split(l, ",")[5]]++
	}
	fills := len(dataRows("fills.csv"))
	if accepted != len(orders) || fills != term["filled"] {
		t.Fatalf("账本不变量破坏: accepted=%d orders=%d fills=%d filled=%d", accepted, len(orders), fills, term["filled"])
	}
}

// writeDataset 在 dir 写一个两文件数据集；bars 为数据行（不含表头）。
func writeDataset(t *testing.T, dir string, bars []string, gapPolicy, timeMode string, from, to, missing, rows int64) {
	t.Helper()
	var b strings.Builder
	b.WriteString("open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume\n")
	for _, l := range bars {
		b.WriteString(l + "\n")
	}
	raw := []byte(b.String())
	meta := fmt.Sprintf(`{
  "schema_version": 1,
  "source": "fixture",
  "market": "fixture-spot",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bar_ms": 60000,
  "from_ms": %d,
  "to_ms": %d,
  "row_count": %d,
  "time_mode": "%s",
  "gap_policy": "%s",
  "missing_count": %d,
  "duplicates_ignored": 0,
  "unconfirmed_skipped": 0,
  "bars_sha256": "%s"
}
`, from, to, rows, timeMode, gapPolicy, missing, sha256Hex(raw))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bars.csv"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dataset.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
}

// flatBar 是一根开盘、最高、最低、收盘同价的 K 线行。
func flatBar(minute int, price string) string {
	return fmt.Sprintf("%d,%d,%d,,%s,%s,%s,%s,10.00000000",
		at(minute), at(minute+1), at(minute+1), price, price, price, price)
}

const signalHeader = "source,id,market,instrument,event_time_ms,available_at_ms,target_base\n"

func signalLine(id string, avail int64, target string) string {
	return fmt.Sprintf("fixture,%s,fixture-spot,BTC-USDT,%d,%d,%s\n", id, avail, avail, target)
}

// ---- 黄金路径 ----

func TestBacktestGoldenExternal(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "golden-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", goldenSignalsCSV, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=signals bars=5 signals=2 fills=2 final_equity=1005.40100000\n"; stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	wantFiles(t, out, goldenExternalFiles)
}

func TestBacktestGoldenSMA(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "sma-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=strategy bars=5 signals=1 fills=1 final_equity=999.99819940\n"; stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	wantFiles(t, out, goldenSMAFiles)
}

// 同一输入连跑两次七个文件逐字节一致；换工作目录用绝对路径结果不变；输入的指纹不变。
func TestBacktestRepeatable(t *testing.T) {
	w := newWS(t)
	// 换工作目录前先把相对路径转成绝对路径。
	abs := func(p string) string {
		x, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	cfgPath, sigPath, dataPath := abs(goldenSignalsSettings), abs(goldenSignalsCSV), abs(w.data)
	inputs := []string{cfgPath, sigPath, filepath.Join(dataPath, "bars.csv"), filepath.Join(dataPath, "dataset.json")}
	before := map[string]string{}
	for _, p := range inputs {
		before[p] = sha256Hex([]byte(mustRead(t, p)))
	}
	a, b := filepath.Join(w.root, "run-a"), filepath.Join(w.root, "run-b")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", cfgPath,
		"--signals", sigPath, "--out", a); code != 0 {
		t.Fatal(stderr)
	}
	t.Chdir(t.TempDir())
	if _, stderr, code := runBT(t, "--dataset", dataPath, "--config", cfgPath,
		"--signals", sigPath, "--out", abs(b)); code != 0 {
		t.Fatal(stderr)
	}
	// 按目录清单比较七个文件，不按硬编码列表。
	entries, err := os.ReadDir(a)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(report.SuccessFiles) {
		t.Fatalf("输出目录应恰好 %d 个文件: %v", len(report.SuccessFiles), entries)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("输出目录里不应有子目录: %s", e.Name())
		}
		if mustRead(t, filepath.Join(a, e.Name())) != mustRead(t, filepath.Join(b, e.Name())) {
			t.Errorf("%s 两次运行不一致", e.Name())
		}
	}
	for p, want := range before {
		if sha256Hex([]byte(mustRead(t, p))) != want {
			t.Errorf("输入 %s 在运行后被修改", p)
		}
	}
}

// 磁盘行序不代表到达顺序：打乱黄金 signals.csv 的行序，四个文件不变。
func TestBacktestSignalRowOrderIndependent(t *testing.T) {
	w := newWS(t)
	lines := strings.Split(strings.TrimSuffix(mustRead(t, goldenSignalsCSV), "\n"), "\n")
	shuffled := w.write(t, "shuffled.csv", lines[0]+"\n"+lines[2]+"\n"+lines[1]+"\n")
	out := filepath.Join(w.root, "shuffled-run")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", shuffled, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	wantFiles(t, out, goldenExternalFiles)
}

// 零成交是合法结果。
func TestBacktestZeroTrades(t *testing.T) {
	w := newWS(t)
	empty := w.write(t, "empty.csv", signalHeader)
	out := filepath.Join(w.root, "zero-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings, "--signals", empty, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	flatEquity := equityHeader
	for i := 0; i < 5; i++ {
		close := []string{"100", "101", "110", "120", "120"}[i]
		flatEquity += fmt.Sprintf("%d,%d,%s.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(i), at(i+1), close)
	}
	wantFiles(t, out, map[string]string{
		"signals.csv": signalsHeader, "orders.csv": ordersHeader, "fills.csv": fillsHeader, "equity.csv": flatEquity,
	})
	if want := "ok out=" + out + " mode=signals bars=5 signals=0 fills=0 final_equity=1000.00000000\n"; stdout != want {
		t.Fatalf("stdout 不符: %q", stdout)
	}
}

// ---- 负向矩阵：非 0 退出时 stdout 为空，且不留下本次创建的输出目录 ----

type negCase struct {
	desc     string
	prepare  func(t *testing.T, w *ws) []string // 返回完整的 backtest 参数（含 --out）
	wantExit int
	usage    bool     // 是否应带 help 尾注
	want     []string // stderr 须包含的子串
	keptOut  bool     // 输出目录是预先创建的，失败后应原样保留
}

const signalsConfigBase = `"mode":"signals","initial_cash":"1000","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001"`

func TestBacktestNegativeMatrix(t *testing.T) {
	cases := []negCase{
		// 组合错误属用法错误，带 help 尾注。
		{"strategy 模式给出 --signals", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSMASettings, "--signals", goldenSignalsCSV, "--out", filepath.Join(w.root, "o")}
		}, 2, true, []string{"mode=strategy 时不得提供 --signals"}, false},
		{"signals 模式缺 --signals", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSignalsSettings, "--out", filepath.Join(w.root, "o")}
		}, 2, true, []string{"mode=signals 时须提供 --signals"}, false},
	}
	// 配置：设计书第 4 节的五类解码错误，加键名大小写变体；报错含路径与 JSON 路径。
	for _, c := range []struct{ desc, body, want string }{
		{"重复两个 fee_bps", `{` + signalsConfigBase + `,"fee_bps":1,"slippage_bps":1,"latency_ms":0,"fee_bps":2}`, "c.json: fee_bps: 重复的键"},
		{"遗漏必填", `{` + signalsConfigBase + `,"slippage_bps":1,"latency_ms":0}`, "缺少必填字段 fee_bps"},
		{"尾随第二个对象", `{` + signalsConfigBase + `,"fee_bps":1,"slippage_bps":1,"latency_ms":0} {"mode":"signals"}`, "尾随多余的 JSON 内容"},
		{"含未知字段", `{"mode":"signals","extra":1,` + signalsConfigBase[len(`"mode":"signals",`):] + `,"fee_bps":1,"slippage_bps":1,"latency_ms":0}`, "extra: 未知字段 extra"},
		{"键名大小写变体", `{` + signalsConfigBase + `,"Fee_Bps":1,"slippage_bps":1,"latency_ms":0}`, "Fee_Bps: 未知字段 Fee_Bps"},
	} {
		c := c
		cases = append(cases, negCase{"配置" + c.desc, func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", w.write(t, "c.json", c.body), "--signals", goldenSignalsCSV, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--config ", c.want}, false})
	}
	cases = append(cases, negCase{"配置嵌套参数重名", func(t *testing.T, w *ws) []string {
		return []string{"--dataset", w.data, "--config", w.write(t, "c.json", `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":2,"period":3,"long_target_base":"0.01"}},"initial_cash":"1000","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`), "--out", filepath.Join(w.root, "o")}
	}, 2, false, []string{"c.json: strategy.params.period: 重复的键"}, false})

	// 信号文件。
	for _, c := range []struct{ desc, body, want string }{
		{"表头字段名不符", strings.Replace(signalHeader, "target_base", "target", 1) + signalLine("a", at(1), "1"), `s.csv:1: 表头第 7 列须为 "target_base"`},
		{"数据行少一列", signalHeader + "fixture,a,fixture-spot,BTC-USDT,1735689660000,1735689660000\n", "s.csv:2: 须为 7 个字段，得到 6"},
		{"可用时刻早于事件时刻", signalHeader + fmt.Sprintf("fixture,a,fixture-spot,BTC-USDT,%d,%d,1\n", at(2), at(1)), "s.csv:2: available_at_ms 1735689660000 早于 event_time_ms 1735689720000"},
		{"目标超过 8 位小数", signalHeader + signalLine("a", at(1), "1.000000001"), `s.csv:2: target_base: 金额 "1.000000001" 小数超过 8 位`},
		{"市场与数据集不符", signalHeader + "fixture,a,SPOT,BTC-USDT,1735689660000,1735689660000,1\n", `s.csv:2: market 须为 "fixture-spot"（与数据集一致），得到 "SPOT"`},
		{"同键不同值", signalHeader + signalLine("a", at(1), "1") + signalLine("a", at(1), "2"), "s.csv:3: 相同键不同值（source=fixture id=a，第 2 行与第 3 行冲突）"},
		{"零字节文件", "", "s.csv: 文件为空"},
		{"CRLF 行尾", strings.Replace(signalHeader, "\n", "\r\n", -1), "s.csv: 第 70 字节含 CR"},
	} {
		c := c
		cases = append(cases, negCase{"信号" + c.desc, func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSignalsSettings, "--signals", w.write(t, "s.csv", c.body), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--signals ", c.want}, false})
	}
	// 输入文件的其他形态。
	cases = append(cases,
		negCase{"配置文件不存在", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", filepath.Join(w.root, "nope.json"), "--signals", goldenSignalsCSV, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--config ", "nope.json: 文件不存在"}, false},
		negCase{"配置路径是目录", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", w.root, "--signals", goldenSignalsCSV, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--config ", ": 是目录而非文件"}, false},
		negCase{"信号路径是目录", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSignalsSettings, "--signals", w.root, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--signals ", ": 是目录而非文件"}, false},
		negCase{"篡改的数据集", func(t *testing.T, w *ws) []string {
			d := filepath.Join(w.root, "tampered")
			lines := w.goldenBarLines(t)
			lines[3] = strings.Replace(lines[3], ",110.00000000,110.00000000,110.00000000,110.00000000,",
				",111.00000000,110.00000000,110.00000000,110.00000000,", 1)
			writeDataset(t, d, lines[1:], "dense", "historical-close", at(0), at(5), 0, 5)
			// 再把 dataset.json 里的指纹改成别的值：等价于 bars.csv 被改而清单未更新。
			if err := os.WriteFile(filepath.Join(d, "dataset.json"),
				[]byte(strings.Replace(mustRead(t, filepath.Join(w.data, "dataset.json")), "650cc9f7", "00000000", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--dataset", d, "--config", goldenSMASettings, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--dataset ", "tampered: dataset.json: bars_sha256"}, false},
		negCase{"recorded-receive 数据集配外部信号", func(t *testing.T, w *ws) []string {
			d := filepath.Join(w.root, "recorded")
			lines := w.goldenBarLines(t)
			for i := 1; i < len(lines); i++ {
				f := strings.Split(lines[i], ",")
				f[3] = f[2] // received_at_ms 取可用时刻
				lines[i] = strings.Join(f, ",")
			}
			writeDataset(t, d, lines[1:], "dense", "recorded-receive", at(0), at(5), 0, 5)
			return []string{"--dataset", d, "--config", goldenSignalsSettings, "--signals", goldenSignalsCSV, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--signals ", "signals.csv: 数据集 time_mode 须为 historical-close，得到 recorded-receive"}, false},
	)
	// 输出目录与存根。
	cases = append(cases,
		negCase{"输出目录已存在", func(t *testing.T, w *ws) []string {
			o := filepath.Join(w.root, "exists")
			if err := os.Mkdir(o, 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{"--dataset", w.data, "--config", goldenSMASettings, "--out", o}
		}, 4, false, []string{"输出目录已存在", "请换一个新的目录名"}, true},
		negCase{"输出目录的父目录不存在", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSMASettings, "--out", filepath.Join(w.root, "no", "o")}
		}, 4, false, []string{"父目录不存在", "请先创建父目录"}, false},
		negCase{"--capture 存根", func(t *testing.T, w *ws) []string {
			return []string{"--capture", filepath.Join(w.root, "cap"), "--out", filepath.Join(w.root, "o")}
		}, 4, false, []string{"not implemented yet (--capture replay planned in S6; use --dataset)"}, false},
	)
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			w := newWS(t)
			args := c.prepare(t, w)
			stdout, stderr, code := runBT(t, args...)
			if code != c.wantExit {
				t.Fatalf("退出码应为 %d，得到 %d:\n%s", c.wantExit, code, stderr)
			}
			if stdout != "" {
				t.Errorf("失败时 stdout 应为空，得到 %q", stdout)
			}
			for _, s := range c.want {
				if !strings.Contains(stderr, s) {
					t.Errorf("stderr 应含 %q:\n%s", s, stderr)
				}
			}
			if strings.Contains(stderr, "查看用法") != c.usage {
				t.Errorf("help 尾注的有无应 为 %v:\n%s", c.usage, stderr)
			}
			var outPath string
			for i, a := range args {
				if a == "--out" {
					outPath = args[i+1]
				}
			}
			_, statErr := os.Stat(outPath)
			if c.keptOut {
				// 预先存在的目录应原样保留且保持为空。
				entries, _ := os.ReadDir(outPath)
				if statErr != nil || len(entries) != 0 {
					t.Errorf("预先存在的输出目录应原样保留: %v %v", statErr, entries)
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("失败后不应留下输出目录 %s", outPath)
			}
		})
	}
}

// 写入失败：以可注入的文件操作构造，断言退出 4、目录被清理、stdout 为空。
// btFailingFS 在第 failAt 次写入时失败，并记录写入序列与清理调用。
type btFailingFS struct {
	failAt  int
	writes  int
	names   []string
	removed []string
	rmErr   error
}

func (f *btFailingFS) Mkdir(string) error { return nil }

func (f *btFailingFS) Stat(string) (fs.FileInfo, error) { return nil, os.ErrNotExist }

func (f *btFailingFS) WriteFile(name string, _ []byte) error {
	f.writes++
	f.names = append(f.names, filepath.Base(name))
	if f.writes == f.failAt {
		return errors.New("disk full")
	}
	return nil
}

func (f *btFailingFS) Remove(string) error { return nil }

func (f *btFailingFS) RemoveAll(name string) error {
	f.removed = append(f.removed, name)
	return f.rmErr
}

// 写入失败：第 1 至 7 次写入失败各一例。以可注入的文件操作构造，
// 断言退出 4、stdout 为空、stderr 点名失败的文件并说明已清理、清理恰一次、失败后不再继续写。
func TestBacktestWriteFailure(t *testing.T) {
	for failAt := 1; failAt <= len(report.SuccessFiles); failAt++ {
		w := newWS(t)
		fs := &btFailingFS{failAt: failAt}
		line, err := runBacktestWith(backtestInput{
			out: "/o/x", datasetDir: w.data, configPath: goldenSMASettings, fs: fs,
		})
		if err == nil || line != "" || domain.ExitCodeOf(err) != 4 {
			t.Fatalf("第 %d 次写入失败应退 4 且无 stdout: %v %q", failAt, err, line)
		}
		wantName := report.SuccessFiles[failAt-1]
		if fs.writes != failAt || strings.Join(fs.names, ",") != strings.Join(report.SuccessFiles[:failAt], ",") {
			t.Fatalf("第 %d 次写入失败后不应继续写: %v", failAt, fs.names)
		}
		if len(fs.removed) != 1 || fs.removed[0] != "/o/x" {
			t.Fatalf("第 %d 次写入失败后应清理输出目录恰一次: %v", failAt, fs.removed)
		}
		var errb bytes.Buffer
		backtestFailure(&errb, err)
		want := "quay backtest: 写入 " + wantName + " 失败: disk full\n已删除不完整的输出目录 /o/x，修正后可用同一目录名重试\n"
		if errb.String() != want {
			t.Errorf("第 %d 次写入失败的 stderr 不符:\n got %q\nwant %q", failAt, errb.String(), want)
		}
	}
}

// 清理失败：留下半成品目录，stderr 如实说明去哪里手动删除，不写「已删除」，也不提示同名重试。
func TestBacktestWriteFailureCleanupFails(t *testing.T) {
	w := newWS(t)
	fs := &btFailingFS{failAt: 2, rmErr: errors.New("device busy")}
	line, err := runBacktestWith(backtestInput{
		out: "/o/x", datasetDir: w.data, configPath: goldenSMASettings, fs: fs,
	})
	if err == nil || line != "" || domain.ExitCodeOf(err) != 4 {
		t.Fatalf("写入失败应退 4 且无 stdout: %v %q", err, line)
	}
	var errb bytes.Buffer
	backtestFailure(&errb, err)
	want := "quay backtest: 写入 signals.csv 失败: disk full\n清理输出目录 /o/x 失败: device busy，请手动删除\n"
	if errb.String() != want {
		t.Errorf("stderr 不符:\n got %q\nwant %q", errb.String(), want)
	}
}

// 稀疏数据集端到端：中段空缺，缺口前的意向被取消，缺失分钟不写净值行。
func TestBacktestSparseDataset(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "sparse")
	writeDataset(t, d, []string{flatBar(0, "100"), flatBar(1, "100"), flatBar(3, "100"), flatBar(4, "100")},
		"sparse", "historical-close", at(0), at(5), 1, 4)
	var vout, verr bytes.Buffer
	if code := runValidate(&vout, &verr, []string{"--dataset", d}); code != 0 || vout.String() != "ok rows=4 missing=1 source=fixture\n" {
		t.Fatalf("validate: code=%d out=%q err=%q", code, vout.String(), verr.String())
	}
	sig := w.write(t, "s.csv", signalHeader+signalLine("buy-1", at(2), "1"))
	out := filepath.Join(w.root, "sparse-run")
	stdout, stderr, code := runBT(t, "--dataset", d, "--config", goldenSignalsSettings, "--signals", sig, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=signals bars=4 signals=1 fills=0 final_equity=1000.00000000\n"; stdout != want {
		t.Fatalf("stdout 不符: %q", stdout)
	}
	equity := equityHeader
	for _, m := range []int{0, 1, 3, 4} {
		equity += fmt.Sprintf("%d,%d,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(m), at(m+1))
	}
	wantFiles(t, out, map[string]string{
		"signals.csv": signalsHeader + fmt.Sprintf("fixture,buy-1,%d,%d,1.00000000,accepted,\n", at(2), at(2)),
		"orders.csv":  ordersHeader + "fixture,buy-1,1.00000000,buy,1.00000000,cancelled,gap_cancelled,0\n",
		"fills.csv":   fillsHeader,
		"equity.csv":  equity,
	})
}

// 内部错误（执行期溢出）退出 4，stdout 为空；失败目录有七个条目（无 report.html、有 failure.json）。
// 逐字节的整目录期望见 backtest_s3_test.go 的失败运行夹具。
func TestBacktestInternalOverflow(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "rise")
	writeDataset(t, d, []string{flatBar(0, "120"), flatBar(1, "120"), flatBar(2, "120"), flatBar(3, "200")},
		"dense", "historical-close", at(0), at(4), 0, 4)
	cfg := w.write(t, "max.json", `{`+strings.Replace(signalsConfigBase, `"1000"`, `"92233720368.54775807"`, 1)+`,"fee_bps":10,"slippage_bps":5,"latency_ms":0}`)
	sig := w.write(t, "s.csv", signalHeader+signalLine("buy-1", at(1), "0.01000000"))
	out := filepath.Join(w.root, "overflow")
	stdout, stderr, code := runBT(t, "--dataset", d, "--config", cfg, "--signals", sig, "--out", out)
	if code != 4 || stdout != "" || !strings.Contains(stderr, "quay backtest: 内部错误: ") ||
		!strings.Contains(stderr, "超出 8 位定点范围") || !strings.Contains(stderr, overflowHint) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	wantFailureDir(t, out)
	if !strings.Contains(stderr, "失败详情已写入 "+out+"：账本只到出错之前最后一根完整的 K 线（第 3 根，2025-01-01T00:02:00Z）") {
		t.Errorf("stderr 第二行应说明失败详情的位置: %q", stderr)
	}
}

// CLI 层的完整与截断对照（strategy 模式）：截断运行的结果是完整运行在截断点之前的部分。
func TestBacktestTruncatedComparison(t *testing.T) {
	w := newWS(t)
	full := filepath.Join(w.root, "full-run")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", full); code != 0 {
		t.Fatal(stderr)
	}
	lines := w.goldenBarLines(t)
	d := filepath.Join(w.root, "trunc-data")
	writeDataset(t, d, lines[1:4], "dense", "historical-close", at(0), at(3), 0, 3)
	trunc := filepath.Join(w.root, "trunc-run")
	if _, stderr, code := runBT(t, "--dataset", d, "--config", goldenSMASettings, "--out", trunc); code != 0 {
		t.Fatal(stderr)
	}
	// 净值：截断运行的 3 行等于完整运行的前 3 行。
	fullEquity := strings.SplitAfter(goldenSMAEquity, "\n")
	if got, want := mustRead(t, filepath.Join(trunc, "equity.csv")), strings.Join(fullEquity[:4], ""); got != want {
		t.Errorf("截断运行的净值应等于完整运行的前缀:\n got %q\nwant %q", got, want)
	}
	// 信号：截断点之前发出的那一条相同。
	if got, want := mustRead(t, filepath.Join(trunc, "signals.csv")), strings.Join(strings.SplitAfter(goldenSMAOutSignals, "\n")[:2], ""); got != want {
		t.Errorf("截断运行的信号应等于完整运行的前缀:\n got %q\nwant %q", got, want)
	}
	// 截断点之前没有成交；订单在截断运行里期末过期，在完整运行里成交。
	if got := mustRead(t, filepath.Join(trunc, "fills.csv")); got != fillsHeader {
		t.Errorf("截断运行不应有成交: %q", got)
	}
	if got := mustRead(t, filepath.Join(trunc, "orders.csv")); !strings.Contains(got, "expired,expired_end,0") {
		t.Errorf("截断运行的订单终态应为 expired/expired_end: %q", got)
	}
}

// help：去掉「由后续版本检查」，写明七个输出文件与报告、7 列输入表头，标注 --capture 计划 S6。
func TestBacktestHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runBacktest(&out, &errb, []string{"--help"}); code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, errb.String())
	}
	for _, s := range []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "report.html", "summary.json",
		"HTML 报告",
		"source,id,market,instrument,event_time_ms,available_at_ms,target_base", "计划 S6",
		"mode=strategy 时不得提供"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("help 应含 %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String(), "由后续版本检查") {
		t.Errorf("help 仍含过时的「由后续版本检查」")
	}
}
