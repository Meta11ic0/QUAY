package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/report"
)

// 本文件是 S3 的命令层用例：两条黄金路径的 run.json 与 summary.json 整文件比较、
// 失败运行的整目录期望、可重复性与大额运行的字节层探针。
// report.html 的六层结构断言在 backtest_s3_html_test.go。

// maxFixedText 是定点上限，按 8 位小数书写。
const maxFixedText = "92233720368.54775807"

// overflowHint 的第三行与失败详情所在行，见 failedRun。
const (
	failureDetailPrefix = "失败详情已写入 "
	overflowLine        = "通常是 initial_cash 或目标仓位的数量级写错；核对后请换一个新的输出目录重试"
)

// wantFailureDir 核对失败运行的目录恰为七个条目：有 failure.json、没有 report.html。
func wantFailureDir(t *testing.T, dir string) {
	t.Helper()
	wantNames(t, dir, report.FailureFiles)
}

// ---- 共用的交叉核对 ----

// dataRows 返回一个账本 CSV 的数据行（不含表头）。
func dataRows(t *testing.T, dir, name string) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(mustRead(t, filepath.Join(dir, name)), "\n"), "\n")[1:]
}

// units 把 8 位小数文本解析成定点整数（大整数，测试自身不依赖被测的算术）。
func units(t *testing.T, s string) *big.Int {
	t.Helper()
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, ok := strings.Cut(s, ".")
	if !ok || len(frac) != 8 {
		t.Fatalf("不是 8 位小数: %q", s)
	}
	v, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok {
		t.Fatalf("解析金额 %q", s)
	}
	if neg {
		v.Neg(v)
	}
	return v
}

// textUnits 把定点整数写成 8 位小数。
func textUnits(v *big.Int) string {
	neg := v.Sign() < 0
	q, r := new(big.Int).QuoRem(new(big.Int).Abs(v), big.NewInt(100_000_000), new(big.Int))
	s := fmt.Sprintf("%s.%08d", q.String(), r.Int64())
	if neg {
		return "-" + s
	}
	return s
}

// ratioUnits 独立实现「num/den 四舍五入到 8 位小数」。
func ratioUnits(num, den *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(new(big.Int).Mul(num, big.NewInt(100_000_000)), den, new(big.Int))
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// topKeys 按 text 里缩进两格的键列出顶层键序。
func topKeys(text string) []string {
	var keys []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, `  "`) {
			keys = append(keys, strings.SplitN(strings.TrimPrefix(line, `  "`), `"`, 2)[0])
		}
	}
	return keys
}

// checkRunJSON 交叉核对 run.json：键序固定；三个指纹等于输入文件字节的指纹（测试独立计算）；
// dataset 子对象的八个键逐键等于 dataset.json；config 能被 ParseConfig 原样解析。
func checkRunJSON(t *testing.T, out, dataDir, configPath, signalsPath string) {
	t.Helper()
	text := mustRead(t, filepath.Join(out, "run.json"))
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &top); err != nil {
		t.Fatalf("run.json 不是合法 JSON: %v", err)
	}
	wantKeys := "schema_version,app_version,run_mode,source,market,instrument,base_unit,quote_unit,bars_sha256," +
		"signals_sha256,config_sha256,dataset,config"
	if got := strings.Join(topKeys(text), ","); got != wantKeys {
		t.Errorf("run.json 的键序不符: %s", got)
	}
	for key, path := range map[string]string{
		"config_sha256":  configPath,
		"signals_sha256": signalsPath,
		"bars_sha256":    filepath.Join(dataDir, "bars.csv"),
	} {
		var got string
		if err := json.Unmarshal(top[key], &got); err != nil {
			t.Fatal(err)
		}
		want := ""
		if path != "" {
			want = sha256Hex([]byte(mustRead(t, path)))
		}
		if got != want {
			t.Errorf("%s 应等于 %s 字节的指纹: %q != %q", key, path, got, want)
		}
	}
	var dsRun, dsFile map[string]any
	if err := json.Unmarshal(top["dataset"], &dsRun); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(dataDir, "dataset.json"))), &dsFile); err != nil {
		t.Fatal(err)
	}
	if len(dsRun) != 8 {
		t.Errorf("dataset 子对象应恰有八个键: %v", dsRun)
	}
	for _, k := range []string{"from_ms", "to_ms", "row_count", "missing_count", "duplicates_ignored", "unconfirmed_skipped", "gap_policy", "time_mode"} {
		if fmt.Sprint(dsRun[k]) != fmt.Sprint(dsFile[k]) {
			t.Errorf("dataset.%s 应逐键等于 dataset.json: %v != %v", k, dsRun[k], dsFile[k])
		}
	}
	if _, err := engine.ParseConfig(top["config"]); err != nil {
		t.Errorf("run.json 的 config 应能被 ParseConfig 原样解析: %v", err)
	}
}

// checkSummary 是摘要的词法与交叉核对：键集精确、计数字段为整数、金额字段为 8 位小数；
// 各计数等于对应 CSV 的行数；末行净值等于 final_equity；回撤列最大值等于 max_drawdown_ratio；
// 收益率等于末行减首行除以首行；手续费列之和等于 total_fees；
// 有成交时末笔成交的现金与持仓等于 final_cash 与 final_position，否则取净值末行。
func checkSummary(t *testing.T, dir string) map[string]string {
	t.Helper()
	text := mustRead(t, filepath.Join(dir, "summary.json"))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		t.Fatal(err)
	}
	// 取值时先剥掉 JSON 引号，再按整数与 8 位小数两种形态分别断言。
	sum := map[string]string{}
	for k, v := range raw {
		sum[k] = strings.Trim(string(v), `"`)
	}
	wantOrder := "schema_version,status,bars_processed,signals_count,fills_count,initial_cash,final_cash,final_position," +
		"final_equity,total_fees,return_ratio,max_drawdown_ratio,last_bar_open_time_ms,stop_reason"
	if got := strings.Join(topKeys(text), ","); got != wantOrder {
		t.Errorf("summary.json 的键集或键序不符: %s", got)
	}
	intRe, moneyRe := regexp.MustCompile(`^-?[0-9]+$`), regexp.MustCompile(`^-?[0-9]+\.[0-9]{8}$`)
	for _, k := range []string{"schema_version", "bars_processed", "signals_count", "fills_count", "last_bar_open_time_ms"} {
		if sum[k] == "" || !intRe.MatchString(sum[k]) {
			t.Errorf("summary.json 的 %s 应为整数: %q", k, sum[k])
		}
	}
	for _, k := range []string{"initial_cash", "final_cash", "final_position", "final_equity", "total_fees", "return_ratio", "max_drawdown_ratio"} {
		if !moneyRe.MatchString(sum[k]) {
			t.Errorf("summary.json 的 %s 应为 8 位小数字符串: %q", k, sum[k])
		}
	}
	equity := dataRows(t, dir, "equity.csv")
	fills := dataRows(t, dir, "fills.csv")
	signals := dataRows(t, dir, "signals.csv")
	if sum["bars_processed"] != fmt.Sprint(len(equity)) || sum["signals_count"] != fmt.Sprint(len(signals)) ||
		sum["fills_count"] != fmt.Sprint(len(fills)) {
		t.Errorf("计数应等于各 CSV 的行数: bars=%s( %d ) signals=%s( %d ) fills=%s( %d )",
			sum["bars_processed"], len(equity), sum["signals_count"], len(signals), sum["fills_count"], len(fills))
	}
	fees := new(big.Int)
	for _, l := range fills {
		fees.Add(fees, units(t, strings.Split(l, ",")[6]))
	}
	if textUnits(fees) != sum["total_fees"] {
		t.Errorf("手续费列之和 %s 应等于 total_fees %s", textUnits(fees), sum["total_fees"])
	}
	if len(fills) > 0 {
		f := strings.Split(fills[len(fills)-1], ",")
		if f[9] != sum["final_cash"] || f[10] != sum["final_position"] {
			t.Errorf("末笔成交的现金与持仓应等于 final_cash 与 final_position: %s %s", f[9], f[10])
		}
	}
	if len(equity) > 0 {
		last := strings.Split(equity[len(equity)-1], ",")
		if last[5] != sum["final_equity"] {
			t.Errorf("末行净值 %s 应等于 final_equity %s", last[5], sum["final_equity"])
		}
		if last[0] != sum["last_bar_open_time_ms"] {
			t.Errorf("last_bar_open_time_ms %s 应等于末行 K 线 %s", sum["last_bar_open_time_ms"], last[0])
		}
		maxDD := new(big.Int)
		for _, l := range equity {
			if dd := units(t, strings.Split(l, ",")[6]); dd.Cmp(maxDD) > 0 {
				maxDD.Set(dd)
			}
		}
		if textUnits(maxDD) != sum["max_drawdown_ratio"] {
			t.Errorf("回撤列最大值 %s 应等于 max_drawdown_ratio %s", textUnits(maxDD), sum["max_drawdown_ratio"])
		}
		first := units(t, strings.Split(equity[0], ",")[5])
		ret := ratioUnits(new(big.Int).Sub(units(t, sum["final_equity"]), first), first)
		if textUnits(ret) != sum["return_ratio"] {
			t.Errorf("收益率应为末行减首行除以首行: %s != %s", textUnits(ret), sum["return_ratio"])
		}
		if len(fills) == 0 {
			c := strings.Split(equity[len(equity)-1], ",")
			if c[3] != sum["final_cash"] || c[4] != sum["final_position"] {
				t.Errorf("无成交时现金与持仓应等于净值末行")
			}
		}
	}
	return sum
}

// checkLexical 是对所有运行生效的词法断言：每个文本文件末尾有换行、不含 CR 与模板残留；
// run.json 与 summary.json 的键集精确。
func checkLexical(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw := []byte(mustRead(t, filepath.Join(dir, e.Name())))
		if !bytes.HasSuffix(raw, []byte("\n")) || bytes.Contains(raw, []byte("\r")) {
			t.Errorf("%s 应以换行结束且不含 CR", e.Name())
		}
	}
	for name, want := range map[string]map[string]bool{
		"summary.json": {"schema_version": true, "status": true, "bars_processed": true, "signals_count": true,
			"fills_count": true, "initial_cash": true, "final_cash": true, "final_position": true, "final_equity": true,
			"total_fees": true, "return_ratio": true, "max_drawdown_ratio": true, "last_bar_open_time_ms": true, "stop_reason": true},
		"run.json": {"schema_version": true, "app_version": true, "run_mode": true, "source": true, "market": true,
			"instrument": true, "base_unit": true, "quote_unit": true, "bars_sha256": true, "signals_sha256": true,
			"config_sha256": true, "dataset": true, "config": true},
	} {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(dir, name))), &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for k := range m {
			if !want[k] {
				t.Errorf("%s 含多余的键 %q", name, k)
			}
			delete(want, k)
		}
		for k := range want {
			t.Errorf("%s 缺少键 %q", name, k)
		}
	}
}

// compareDirs 逐字节比较两个目录里 names 列出的文件。
func compareDirs(t *testing.T, a, b string, names []string) {
	t.Helper()
	for _, n := range names {
		if mustRead(t, filepath.Join(a, n)) != mustRead(t, filepath.Join(b, n)) {
			t.Errorf("%s 在两个目录里不一致", n)
		}
	}
}

// ---- 黄金路径的整文件期望（手写） ----

const goldenExternalRunJSON = `{
  "schema_version": 1,
  "app_version": "v0.1.0",
  "run_mode": "replay",
  "source": "fixture",
  "market": "fixture-spot",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bars_sha256": "650cc9f7ee0df235658aa896e91d458dc522d1b5f244b575674dd94ca21f22bd",
  "signals_sha256": "a59f52080d78ac84759c2bc3c19368a48dd647944fb7ce410326463b5fe5ef0b",
  "config_sha256": "7192bc469110796ec6b49cc442944755ed2205d5a2701a8a834d6d7d383ffb74",
  "dataset": {
    "from_ms": 1735689600000,
    "to_ms": 1735689900000,
    "row_count": 5,
    "missing_count": 0,
    "duplicates_ignored": 0,
    "unconfirmed_skipped": 0,
    "gap_policy": "dense",
    "time_mode": "historical-close"
  },
  "config": {
    "mode": "signals",
    "initial_cash": "1000.00000000",
    "max_position_base": "1.00000000",
    "qty_step_base": "0.00000001",
    "price_step_quote": "0.01000000",
    "min_order_base": "0.00000001",
    "fee_bps": 100,
    "slippage_bps": 100,
    "latency_ms": 0
  }
}
`

const goldenExternalSummaryJSON = `{
  "schema_version": 1,
  "status": "completed",
  "bars_processed": 5,
  "signals_count": 2,
  "fills_count": 2,
  "initial_cash": "1000.00000000",
  "final_cash": "1005.40100000",
  "final_position": "0.00000000",
  "final_equity": "1005.40100000",
  "total_fees": "2.29900000",
  "return_ratio": "0.00540100",
  "max_drawdown_ratio": "0.00236954",
  "last_bar_open_time_ms": 1735689840000,
  "stop_reason": "completed"
}
`

const goldenSMARunJSON = `{
  "schema_version": 1,
  "app_version": "v0.1.0",
  "run_mode": "replay",
  "source": "fixture",
  "market": "fixture-spot",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bars_sha256": "650cc9f7ee0df235658aa896e91d458dc522d1b5f244b575674dd94ca21f22bd",
  "signals_sha256": "",
  "config_sha256": "6a2090527cbe7486a264bc71e68a3cb763aa5b31e8bae525549cc4110dbffa43",
  "dataset": {
    "from_ms": 1735689600000,
    "to_ms": 1735689900000,
    "row_count": 5,
    "missing_count": 0,
    "duplicates_ignored": 0,
    "unconfirmed_skipped": 0,
    "gap_policy": "dense",
    "time_mode": "historical-close"
  },
  "config": {
    "mode": "strategy",
    "strategy": {
      "id": "sma-target-v1",
      "params": {
        "period": 2,
        "long_target_base": "0.01000000"
      }
    },
    "initial_cash": "1000.00000000",
    "max_position_base": "0.01000000",
    "qty_step_base": "0.00000001",
    "price_step_quote": "0.01000000",
    "min_order_base": "0.00000001",
    "fee_bps": 10,
    "slippage_bps": 5,
    "latency_ms": 0
  }
}
`

const goldenSMASummaryJSON = `{
  "schema_version": 1,
  "status": "completed",
  "bars_processed": 5,
  "signals_count": 1,
  "fills_count": 1,
  "initial_cash": "1000.00000000",
  "final_cash": "998.79819940",
  "final_position": "0.01000000",
  "final_equity": "999.99819940",
  "total_fees": "0.00120060",
  "return_ratio": "-0.00000180",
  "max_drawdown_ratio": "0.00000180",
  "last_bar_open_time_ms": 1735689840000,
  "stop_reason": "completed"
}
`

// 黄金外部信号运行：run.json 与 summary.json 与手写的整文件文本逐字节比较。
func TestS3GoldenExternalJSON(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "golden-report")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", goldenSignalsCSV, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	if got := mustRead(t, filepath.Join(out, "run.json")); got != goldenExternalRunJSON {
		t.Errorf("run.json 与手写期望不符:\n got:\n%s\nwant:\n%s", got, goldenExternalRunJSON)
	}
	if got := mustRead(t, filepath.Join(out, "summary.json")); got != goldenExternalSummaryJSON {
		t.Errorf("summary.json 与手写期望不符:\n got:\n%s\nwant:\n%s", got, goldenExternalSummaryJSON)
	}
	wantNames(t, out, report.SuccessFiles)
	checkRunJSON(t, out, w.data, goldenSignalsSettings, goldenSignalsCSV)
	checkSummary(t, out)
	checkLexical(t, out)
}

// 黄金 SMA 运行：含负收益率与无信号文件时的空指纹。
func TestS3GoldenSMAJSON(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "sma-report")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	if got := mustRead(t, filepath.Join(out, "run.json")); got != goldenSMARunJSON {
		t.Errorf("run.json 与手写期望不符:\n got:\n%s\nwant:\n%s", got, goldenSMARunJSON)
	}
	if got := mustRead(t, filepath.Join(out, "summary.json")); got != goldenSMASummaryJSON {
		t.Errorf("summary.json 与手写期望不符:\n got:\n%s\nwant:\n%s", got, goldenSMASummaryJSON)
	}
	wantNames(t, out, report.SuccessFiles)
	checkRunJSON(t, out, w.data, goldenSMASettings, "")
	checkSummary(t, out)
	checkLexical(t, out)
}

// ---- 可重复性 ----

// 两次运行（不同输出目录名、不同工作目录、替换 time.Local）七个文件逐字节相等；
// 三个 JSON 与 HTML 里不得出现输入或输出路径。
func TestS3Repeatable(t *testing.T) {
	w := newWS(t)
	abs := func(p string) string {
		x, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	cfgPath, sigPath, dataPath := abs(goldenSignalsSettings), abs(goldenSignalsCSV), abs(w.data)
	a := filepath.Join(w.root, "report-a")
	b := filepath.Join(w.root, "another-name")
	run := func(out string) {
		if _, stderr, code := runBT(t, "--dataset", dataPath, "--config", cfgPath, "--signals", sigPath, "--out", out); code != 0 {
			t.Fatal(stderr)
		}
	}
	run(a)
	// 把 time.Local 换成非 UTC 时区：Go 在首次用到本地时区时缓存 TZ，进程内设置环境变量可能不生效。
	// 中途失败也要把时区恢复，不泄漏给后续用例。
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })
	time.Local = time.FixedZone("Nowhere", 14*3600+1800)
	t.Chdir(t.TempDir())
	run(b)
	compareDirs(t, a, b, report.SuccessFiles)
	for _, name := range []string{"run.json", "summary.json", "report.html"} {
		content := mustRead(t, filepath.Join(a, name))
		for _, p := range []string{dataPath, cfgPath, sigPath, a, b} {
			if strings.Contains(content, p) {
				t.Errorf("%s 里出现了路径 %s", name, p)
			}
		}
	}
}

// .config 提取后复跑的判据：其余六个文件逐字节相同，run.json 只差 config_sha256。
// report.html 的数据质量块按共识也列出 config_sha256，所以它只差这一个指纹值。
func TestS3RerunWithExtractedConfig(t *testing.T) {
	w := newWS(t)
	first := filepath.Join(w.root, "first")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", first); code != 0 {
		t.Fatal(stderr)
	}
	// 从 run.json 里原样取出 config 子对象：从它的键那一行起到对应的闭括号。
	lines := strings.Split(mustRead(t, filepath.Join(first, "run.json")), "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, `  "config": {`) {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("run.json 里找不到 config 子对象")
	}
	end := start
	for i := start + 1; i < len(lines); i++ {
		if lines[i] == "  }" {
			end = i
			break
		}
	}
	var extracted []string
	for _, l := range lines[start : end+1] {
		extracted = append(extracted, strings.TrimPrefix(strings.TrimPrefix(l, `  "config": `), "  "))
	}
	cfg := w.write(t, "extracted.config", strings.Join(extracted, "\n")+"\n")
	second := filepath.Join(w.root, "second")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", cfg, "--out", second); code != 0 {
		t.Fatalf("提取的配置应能复跑: %s", stderr)
	}
	for _, name := range []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv", "summary.json"} {
		if mustRead(t, filepath.Join(first, name)) != mustRead(t, filepath.Join(second, name)) {
			t.Errorf("%s 复跑后应逐字节相同", name)
		}
	}
	oldSHA := sha256Hex([]byte(mustRead(t, goldenSMASettings)))
	newSHA := sha256Hex([]byte(mustRead(t, cfg)))
	if oldSHA == newSHA {
		t.Fatal("准备数据有误：提取的配置与原文件字节相同，判据没有区分力")
	}
	runA := mustRead(t, filepath.Join(first, "run.json"))
	runB := mustRead(t, filepath.Join(second, "run.json"))
	if runA == runB {
		t.Fatal("run.json 应因 config_sha256 不同而不同")
	}
	if strings.Replace(runA, oldSHA, newSHA, 1) != runB {
		t.Errorf("run.json 应只差 config_sha256")
	}
	if html := mustRead(t, filepath.Join(first, "report.html")); !strings.Contains(html, oldSHA) {
		t.Errorf("准备数据有误：报告里应列出 config_sha256")
	}
	if got, want := mustRead(t, filepath.Join(second, "report.html")),
		strings.Replace(mustRead(t, filepath.Join(first, "report.html")), oldSHA, newSHA, 1); got != want {
		t.Errorf("report.html 应只差 config_sha256 这一个值")
	}
}

// 初始现金取定点上限的大额成功运行：全部金额贴近 int64 上限，作为浮点绕行的字节层探针。
func TestS3LargeCashRun(t *testing.T) {
	w := newWS(t)
	cfg := w.write(t, "max.json", strings.Replace(mustRead(t, goldenSMASettings), `"1000.00000000"`, `"`+maxFixedText+`"`, 1))
	out := filepath.Join(w.root, "large-run")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", cfg, "--out", out); code != 0 {
		t.Fatalf("大额运行应成功: %s", stderr)
	}
	wantNames(t, out, report.SuccessFiles)
	sum := checkSummary(t, out)
	checkLexical(t, out)
	// 手推：第 4 根以 120.06 买入 0.01，现金减 1.2018006；之后每根净值 = 现金 + 1.2。
	for k, want := range map[string]string{
		"initial_cash": maxFixedText, "final_cash": "92233720367.34595747", "final_position": "0.01000000",
		"final_equity": "92233720368.54595747", "total_fees": "0.00120060", "return_ratio": "0.00000000",
		"max_drawdown_ratio": "0.00000000",
	} {
		if sum[k] != want {
			t.Errorf("%s 应为 %s: %s", k, want, sum[k])
		}
	}
	// 净值纵轴：范围 92233720368.54595747 至 92233720368.54775807，跨 0.0018006，步长 0.0005；
	// 区间内 4 条刻度，两端各补一条，共 6 条，从 92233720368.5455 到 92233720368.5480，全部完整写出。
	html := mustRead(t, filepath.Join(out, "report.html"))
	for _, s := range []string{"92233720368.5455", "92233720368.5460", "92233720368.5475", "92233720368.5480"} {
		if !strings.Contains(html, s) {
			t.Errorf("大额运行的净值纵轴刻度应含 %s", s)
		}
	}
	if strings.Contains(html, "9.22337") || strings.Contains(html, "e+10") {
		t.Errorf("金额不得以科学计数法或浮点形式出现")
	}
}

// ---- 失败运行 ----

// ohlcBar 是一根自定义开高低收的 K 线数据行。
func ohlcBar(minute int, o, h, l, c string) string {
	return fmt.Sprintf("%d,%d,%d,,%s,%s,%s,%s,10.00000000", at(minute), at(minute+1), at(minute+1), o, h, l, c)
}

// failFixture 是一个失败运行夹具：输入、失败账本的根数，与手推的整目录期望。
type failFixture struct {
	desc     string
	bars     []string
	settings string
	signals  string // 信号文件内容；策略模式为空
	prefix   int    // 出错根之前的 K 线根数，即失败账本的根数
	// 稀疏夹具：缺口策略、缺失根数与区间终点（分钟）。零值表示 dense、无缺口、区间终点等于 K 线根数。
	gapPolicy string
	missing   int64
	window    int
	// 期望的六个文件。run.json 的 dataset 子对象与指纹由夹具参数和输入字节拼出，同样逐字节比较。
	configJSON string // run.json 里 config 子对象的全文（已缩进四格）
	want       map[string]string
}

// 夹具用的三份配置，写成紧凑 JSON；run.json 里的快照是规范化的，期望另行手写。
const (
	maxSignalsSettings = `{"mode":"signals","initial_cash":"92233720368.54775807","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":10,"slippage_bps":5,"latency_ms":0}`
	maxSMASettings     = `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":2,"long_target_base":"0.01"}},"initial_cash":"92233720368.54775807","max_position_base":"0.01","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":10,"slippage_bps":5,"latency_ms":0}`
	bigSignalsSettings = `{"mode":"signals","initial_cash":"1000","max_position_base":"2000000","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`
)

const (
	maxSignalsConfigJSON = `    "mode": "signals",
    "initial_cash": "92233720368.54775807",
    "max_position_base": "1.00000000",
    "qty_step_base": "0.00000001",
    "price_step_quote": "0.01000000",
    "min_order_base": "0.00000001",
    "fee_bps": 10,
    "slippage_bps": 5,
    "latency_ms": 0`
	maxSMAConfigJSON = `    "mode": "strategy",
    "strategy": {
      "id": "sma-target-v1",
      "params": {
        "period": 2,
        "long_target_base": "0.01000000"
      }
    },
    "initial_cash": "92233720368.54775807",
    "max_position_base": "0.01000000",
    "qty_step_base": "0.00000001",
    "price_step_quote": "0.01000000",
    "min_order_base": "0.00000001",
    "fee_bps": 10,
    "slippage_bps": 5,
    "latency_ms": 0`
	bigSignalsConfigJSON = `    "mode": "signals",
    "initial_cash": "1000.00000000",
    "max_position_base": "2000000.00000000",
    "qty_step_base": "0.00000001",
    "price_step_quote": "0.01000000",
    "min_order_base": "0.00000001",
    "fee_bps": 1,
    "slippage_bps": 1,
    "latency_ms": 0`
)

// failureText 手写 failure.json。
func failureText(location, message string) string {
	return fmt.Sprintf(`{
  "schema_version": 1,
  "command": "backtest",
  "source": "fixture",
  "exit_code": 4,
  "location": "%s",
  "reason": "fixed_point_overflow",
  "message": "%s"
}
`, location, message)
}

// failFixtures 是失败运行的四个夹具，覆盖共识点名的出错位置。期望全部手推：
//
//	E1 名义额溢出（第 3 步）：2 根、1 条信号、0 笔成交、期末 1000.00000000；
//	E3 成交与估值溢出同根（第 5 步）：2 根、0 笔成交，待执行意向记 cancelled/session_interrupted；
//	E4 策略模式，出错根先成交、第 4 步又发出信号：3 根、1 条信号、0 笔成交；
//	E5 外部信号，一条输入在截断点之后才判定：3 根、写出 2 条信号、2 张订单、1 笔成交。
func failFixtures() []failFixture {
	// 初始现金为上限、价格 120、费率 10bp、滑点 5bp 时买入 0.01 的账本值。
	const (
		cashAfterBuy = "92233720367.34595747"
		buyFill      = "fixture,buy-1,buy,0.01000000,120.06000000,1.20060000,0.00120060,1735689720000,1735689780000," +
			cashAfterBuy + ",0.01000000\n"
		maxEquityRow = ",120.00000000," + maxFixedText + ",0.00000000," + maxFixedText + ",0.00000000\n"
	)
	flat120 := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = flatBar(i, "120")
		}
		return out
	}
	maxEquity := func(n int) string {
		s := equityHeader
		for i := 0; i < n; i++ {
			s += fmt.Sprintf("%d,%d", at(i), at(i+1)) + maxEquityRow
		}
		return s
	}
	return []failFixture{
		{
			// 稀疏数据集：K 线在分钟 0、1、3、4，缺分钟 2。买入在分钟 1 成交；缺口里的信号记 gap_skipped；
			// 分钟 3 收盘后第二张买单进入席位，分钟 4 以 200.10 加仓后收盘估值越界。
			// 手推：3 根、3 条信号（含一条 gap_skipped）、2 张订单、1 笔成交。
			desc: "E6 稀疏数据集上的估值溢出", prefix: 3, gapPolicy: "sparse", missing: 1, window: 5,
			bars:     []string{flatBar(0, "120"), flatBar(1, "120"), flatBar(3, "120"), flatBar(4, "200")},
			settings: maxSignalsSettings,
			signals: signalHeader + signalLine("buy-1", at(0), "0.01000000") +
				fmt.Sprintf("fixture,skipped,fixture-spot,BTC-USDT,%d,%d,1.00000000\n", at(2)+30000, at(2)+30000) +
				signalLine("add", at(3), "0.02000000"),
			configJSON: maxSignalsConfigJSON,
			want: map[string]string{
				"signals.csv": signalsHeader +
					"fixture,buy-1,1735689600000,1735689600000,0.01000000,accepted,\n" +
					"fixture,skipped,1735689750000,1735689750000,1.00000000,gap_skipped,\n" +
					"fixture,add,1735689780000,1735689780000,0.02000000,accepted,\n",
				"orders.csv": ordersHeader + "fixture,buy-1,0.01000000,buy,0.01000000,filled,,0\n" +
					"fixture,add,0.02000000,buy,0.01000000,cancelled,session_interrupted,0\n",
				"fills.csv": fillsHeader + "fixture,buy-1,buy,0.01000000,120.06000000,1.20060000,0.00120060,1735689660000,1735689720000," + cashAfterBuy + ",0.01000000\n",
				"equity.csv": equityHeader +
					"1735689600000,1735689660000,120.00000000," + maxFixedText + ",0.00000000," + maxFixedText + ",0.00000000\n" +
					"1735689660000,1735689720000,120.00000000," + cashAfterBuy + ",0.01000000,92233720368.54595747,0.00000000\n" +
					"1735689780000,1735689840000,120.00000000," + cashAfterBuy + ",0.01000000,92233720368.54595747,0.00000000\n",
				"failure.json": failureText("1735689840000", "净值 92233720369.34295647 超出 8 位定点范围（约 922 亿）（第 4 根，开盘 2025-01-01T00:04:00Z）"),
				"summary.json": `{
  "schema_version": 1,
  "status": "failed",
  "bars_processed": 3,
  "signals_count": 3,
  "fills_count": 1,
  "initial_cash": "92233720368.54775807",
  "final_cash": "92233720367.34595747",
  "final_position": "0.01000000",
  "final_equity": "92233720368.54595747",
  "total_fees": "0.00120060",
  "return_ratio": "0.00000000",
  "max_drawdown_ratio": "0.00000000",
  "last_bar_open_time_ms": 1735689780000,
  "stop_reason": "internal_error"
}
`,
			},
		},
		{
			desc: "E1 名义额溢出", prefix: 2,
			bars:       []string{flatBar(0, "1000000"), flatBar(1, "1000000"), flatBar(2, "1000000")},
			settings:   bigSignalsSettings,
			signals:    signalHeader + signalLine("big", at(1), "1000000"),
			configJSON: bigSignalsConfigJSON,
			// 买价 = 1000100.00，名义额 = 1000100 × 1000000 = 1000100000000.00000000，超出定点范围。
			want: map[string]string{
				"signals.csv": signalsHeader + "fixture,big,1735689660000,1735689660000,1000000.00000000,accepted,\n",
				"orders.csv":  ordersHeader + "fixture,big,1000000.00000000,buy,1000000.00000000,cancelled,session_interrupted,0\n",
				"fills.csv":   fillsHeader,
				"equity.csv": equityHeader + "1735689600000,1735689660000,1000000.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n" +
					"1735689660000,1735689720000,1000000.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n",
				"failure.json": failureText("1735689720000", "名义成交额 1000100000000.00000000 超出 8 位定点范围（约 922 亿）（第 3 根，开盘 2025-01-01T00:02:00Z）"),
				"summary.json": `{
  "schema_version": 1,
  "status": "failed",
  "bars_processed": 2,
  "signals_count": 1,
  "fills_count": 0,
  "initial_cash": "1000.00000000",
  "final_cash": "1000.00000000",
  "final_position": "0.00000000",
  "final_equity": "1000.00000000",
  "total_fees": "0.00000000",
  "return_ratio": "0.00000000",
  "max_drawdown_ratio": "0.00000000",
  "last_bar_open_time_ms": 1735689660000,
  "stop_reason": "internal_error"
}
`,
			},
		},
		{
			desc: "E3 成交与估值溢出同根", prefix: 2,
			bars:       []string{flatBar(0, "120"), flatBar(1, "120"), ohlcBar(2, "120", "200", "120", "200")},
			settings:   maxSignalsSettings,
			signals:    signalHeader + signalLine("buy-1", at(1), "0.01000000"),
			configJSON: maxSignalsConfigJSON,
			// 第 3 根开盘成交后，收盘估值 = 现金 92233720367.34595747 + 0.01 × 200，超出定点范围。
			want: map[string]string{
				"signals.csv":  signalsHeader + "fixture,buy-1,1735689660000,1735689660000,0.01000000,accepted,\n",
				"orders.csv":   ordersHeader + "fixture,buy-1,0.01000000,buy,0.01000000,cancelled,session_interrupted,0\n",
				"fills.csv":    fillsHeader,
				"equity.csv":   maxEquity(2),
				"failure.json": failureText("1735689720000", "净值 92233720369.34595747 超出 8 位定点范围（约 922 亿）（第 3 根，开盘 2025-01-01T00:02:00Z）"),
				"summary.json": `{
  "schema_version": 1,
  "status": "failed",
  "bars_processed": 2,
  "signals_count": 1,
  "fills_count": 0,
  "initial_cash": "92233720368.54775807",
  "final_cash": "92233720368.54775807",
  "final_position": "0.00000000",
  "final_equity": "92233720368.54775807",
  "total_fees": "0.00000000",
  "return_ratio": "0.00000000",
  "max_drawdown_ratio": "0.00000000",
  "last_bar_open_time_ms": 1735689660000,
  "stop_reason": "internal_error"
}
`,
			},
		},
		{
			desc: "E4 策略模式出错根先成交再发信号", prefix: 3,
			bars:       []string{flatBar(0, "900"), flatBar(1, "1000"), flatBar(2, "1000"), ohlcBar(3, "100", "500", "100", "500")},
			settings:   maxSMASettings,
			configJSON: maxSMAConfigJSON,
			// 第 2 根收盘 1000 × 2 > 900 + 1000，发出买入信号；第 4 根开盘以 100.05 成交，
			// 收盘 500 × 2 < 1000 + 500 又发出卖出信号；估值 = 92233720367.54625757 + 0.01 × 500，超出定点范围。
			want: map[string]string{
				"signals.csv": signalsHeader + "sma-target-v1,1735689660000,1735689720000,1735689720000,0.01000000,accepted,\n",
				"orders.csv":  ordersHeader + "sma-target-v1,1735689660000,0.01000000,buy,0.01000000,cancelled,session_interrupted,0\n",
				"fills.csv":   fillsHeader,
				"equity.csv": equityHeader + "1735689600000,1735689660000,900.00000000," + maxFixedText + ",0.00000000," + maxFixedText + ",0.00000000\n" +
					"1735689660000,1735689720000,1000.00000000," + maxFixedText + ",0.00000000," + maxFixedText + ",0.00000000\n" +
					"1735689720000,1735689780000,1000.00000000," + maxFixedText + ",0.00000000," + maxFixedText + ",0.00000000\n",
				"failure.json": failureText("1735689780000", "净值 92233720372.54625757 超出 8 位定点范围（约 922 亿）（第 4 根，开盘 2025-01-01T00:03:00Z）"),
				"summary.json": `{
  "schema_version": 1,
  "status": "failed",
  "bars_processed": 3,
  "signals_count": 1,
  "fills_count": 0,
  "initial_cash": "92233720368.54775807",
  "final_cash": "92233720368.54775807",
  "final_position": "0.00000000",
  "final_equity": "92233720368.54775807",
  "total_fees": "0.00000000",
  "return_ratio": "0.00000000",
  "max_drawdown_ratio": "0.00000000",
  "last_bar_open_time_ms": 1735689720000,
  "stop_reason": "internal_error"
}
`,
			},
		},
		{
			desc: "E5 外部信号一条在截断点之后判定", prefix: 3,
			bars:     append(flat120(3), flatBar(3, "200")),
			settings: maxSignalsSettings,
			signals: signalHeader + signalLine("buy-1", at(1), "0.01000000") + signalLine("sell-1", at(3), "0.00000000") +
				signalLine("later", at(4), "0.02000000"),
			configJSON: maxSignalsConfigJSON,
			// 第 3 根开盘以 120.06 买入 0.01；sell-1 在第 3 根收盘后进入席位；later 在第 4 根才判定，截断后不写。
			// 第 4 根估值 = 92233720367.34595747 + 0.01 × 200，超出定点范围。
			want: map[string]string{
				"signals.csv": signalsHeader + "fixture,buy-1,1735689660000,1735689660000,0.01000000,accepted,\n" +
					"fixture,sell-1,1735689780000,1735689780000,0.00000000,accepted,\n",
				"orders.csv": ordersHeader + "fixture,buy-1,0.01000000,buy,0.01000000,filled,,0\n" +
					"fixture,sell-1,0.00000000,sell,0.01000000,cancelled,session_interrupted,0\n",
				"fills.csv":    fillsHeader + buyFill,
				"equity.csv":   maxEquity(2) + "1735689720000,1735689780000,120.00000000," + cashAfterBuy + ",0.01000000,92233720368.54595747,0.00000000\n",
				"failure.json": failureText("1735689780000", "净值 92233720369.34595747 超出 8 位定点范围（约 922 亿）（第 4 根，开盘 2025-01-01T00:03:00Z）"),
				"summary.json": `{
  "schema_version": 1,
  "status": "failed",
  "bars_processed": 3,
  "signals_count": 2,
  "fills_count": 1,
  "initial_cash": "92233720368.54775807",
  "final_cash": "92233720367.34595747",
  "final_position": "0.01000000",
  "final_equity": "92233720368.54595747",
  "total_fees": "0.00120060",
  "return_ratio": "0.00000000",
  "max_drawdown_ratio": "0.00000000",
  "last_bar_open_time_ms": 1735689720000,
  "stop_reason": "internal_error"
}
`,
			},
		},
	}
}

// prepareFailure 按夹具在临时工作区里准备数据集、配置与信号文件，返回它们的路径。
func prepareFailure(t *testing.T, w *ws, bars []string, settings, signals string) (data, cfg, sig string) {
	t.Helper()
	data = filepath.Join(w.root, "data")
	writeDataset(t, data, bars, "dense", "historical-close", at(0), at(len(bars)), 0, int64(len(bars)))
	cfg = w.write(t, "c.json", settings)
	if signals != "" {
		sig = w.write(t, "s.csv", signals)
	}
	return data, cfg, sig
}

// e5Fixture 按名称取出 E5 夹具，不依赖它在列表里的下标。
func e5Fixture(t *testing.T) failFixture {
	t.Helper()
	for _, fx := range failFixtures() {
		if strings.HasPrefix(fx.desc, "E5 ") {
			return fx
		}
	}
	t.Fatal("找不到 E5 夹具")
	return failFixture{}
}

// prepareFixture 按夹具准备输入：dense 夹具的区间终点等于 K 线根数，稀疏夹具用自己的缺口策略与区间终点。
func prepareFixture(t *testing.T, w *ws, fx failFixture) (data, cfg, sig string) {
	t.Helper()
	policy, window, missing := fx.gapPolicy, fx.window, fx.missing
	if policy == "" {
		policy, window = "dense", len(fx.bars)
	}
	data = filepath.Join(w.root, "data")
	writeDataset(t, data, fx.bars, policy, "historical-close", at(0), at(window), missing, int64(len(fx.bars)))
	cfg = w.write(t, "c.json", fx.settings)
	if fx.signals != "" {
		sig = w.write(t, "s.csv", fx.signals)
	}
	return data, cfg, sig
}

// openMinuteOfRow 取一个 K 线数据行的开盘分钟数（相对黄金样本起点）。
func openMinuteOfRow(t *testing.T, row string) int {
	t.Helper()
	return int((parseInt64(t, strings.Split(row, ",")[0]) - 1735689600000) / 60000)
}

func failureArgs(data, cfg, sig, out string) []string {
	args := []string{"--dataset", data, "--config", cfg}
	if sig != "" {
		args = append(args, "--signals", sig)
	}
	return append(args, "--out", out)
}

func utcOf(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }

// wantFailureRunJSON 拼出失败运行的 run.json 期望：它自述的是完整输入（数据集子对象取自夹具参数），
// 三个指纹由测试独立计算，配置快照按夹具手写。
func wantFailureRunJSON(t *testing.T, dataDir, cfgPath, sigPath string, fx failFixture, configJSON string) string {
	t.Helper()
	fp := func(p string) string {
		if p == "" {
			return ""
		}
		return sha256Hex([]byte(mustRead(t, p)))
	}
	policy, window := fx.gapPolicy, fx.window
	if policy == "" {
		policy, window = "dense", len(fx.bars)
	}
	return fmt.Sprintf(`{
  "schema_version": 1,
  "app_version": "v0.1.0",
  "run_mode": "replay",
  "source": "fixture",
  "market": "fixture-spot",
  "instrument": "BTC-USDT",
  "base_unit": "BTC",
  "quote_unit": "USDT",
  "bars_sha256": "%s",
  "signals_sha256": "%s",
  "config_sha256": "%s",
  "dataset": {
    "from_ms": %d,
    "to_ms": %d,
    "row_count": %d,
    "missing_count": %d,
    "duplicates_ignored": 0,
    "unconfirmed_skipped": 0,
    "gap_policy": "%s",
    "time_mode": "historical-close"
  },
  "config": {
%s
  }
}
`, fp(filepath.Join(dataDir, "bars.csv")), fp(sigPath), fp(cfgPath), at(0), at(window), len(fx.bars), fx.missing, policy, configJSON)
}

// checkFailureInvariants 是失败运行的不变量：每条写出的信号都有枚举内的 result，每张订单都有终态，
// 各计数相等，摘要与 CSV 交叉核对，failure.json 的 exit_code 等于进程退出码、消息与 stderr 第一行同源。
func checkFailureInvariants(t *testing.T, dir, stderr string, code int) map[string]string {
	t.Helper()
	results := map[string]bool{"accepted": true, "unchanged": true, "duplicate": true, "rejected": true,
		"ignored": true, "outside_window": true, "gap_skipped": true}
	statuses := map[string]bool{"filled": true, "rejected": true, "cancelled": true, "expired": true}
	for _, l := range dataRows(t, dir, "signals.csv") {
		if f := strings.Split(l, ","); !results[f[5]] {
			t.Errorf("写出的信号须有枚举内的 result: %s", l)
		}
	}
	for _, l := range dataRows(t, dir, "orders.csv") {
		if f := strings.Split(l, ","); !statuses[f[5]] {
			t.Errorf("每张订单都须有终态: %s", l)
		}
	}
	sum := checkSummary(t, dir)
	if sum["status"] != "failed" || sum["stop_reason"] != "internal_error" {
		t.Errorf("失败运行的摘要应为 failed 加 internal_error: %v", sum)
	}
	checkLedger(t, dir)
	var fRaw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(dir, "failure.json"))), &fRaw); err != nil {
		t.Fatal(err)
	}
	f := map[string]string{}
	for k, v := range fRaw {
		f[k] = strings.Trim(string(v), `"`)
	}
	if want := "schema_version,command,source,exit_code,location,reason,message"; strings.Join(topKeys(mustRead(t, filepath.Join(dir, "failure.json"))), ",") != want {
		t.Errorf("failure.json 的键集不符")
	}
	if f["exit_code"] != fmt.Sprint(code) {
		t.Errorf("failure.json 的 exit_code %s 应等于进程退出码 %d", f["exit_code"], code)
	}
	if f["command"] != "backtest" || f["source"] != "fixture" || f["schema_version"] != "1" {
		t.Errorf("failure.json 的固定字段不符: %v", f)
	}
	if f["reason"] != "fixed_point_overflow" && f["reason"] != "engine_invariant" {
		t.Errorf("failure.json 的原因码须在封闭清单内: %s", f["reason"])
	}
	const prefix = "quay backtest: 内部错误: "
	if first := strings.SplitN(stderr, "\n", 2)[0]; !strings.HasPrefix(first, prefix) || strings.TrimPrefix(first, prefix) != f["message"] {
		t.Errorf("stderr 第一行应与 failure.json 的 message 同源:\n stderr %q\n file %q", first, f["message"])
	}
	if _, err := os.Stat(filepath.Join(dir, "report.html")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("失败运行不生成 report.html")
	}
	return sum
}

// referenceLedger 用引擎直接算参照账本：同一配置与区间，只喂出错根之前的 K 线，再按中断收尾。
// 返回四个 CSV 的文本；信号行按与实现相同的规则只保留已判定的。
func referenceLedger(t *testing.T, dataDir, cfgPath, sigPath string, prefix int) map[string]string {
	t.Helper()
	ds, err := dataset.Load(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := engine.ParseConfig([]byte(mustRead(t, cfgPath)))
	if err != nil {
		t.Fatal(err)
	}
	var rows []domain.Signal
	if sigPath != "" {
		set, err := dataset.LoadSignals([]byte(mustRead(t, sigPath)), ds.Meta)
		if err != nil {
			t.Fatal(err)
		}
		rows = set.Rows
	}
	eng, err := engine.New(cfg, cfg.Strategy, engine.Window{FromMS: ds.Meta.FromMS, ToMS: ds.Meta.ToMS,
		Sparse: ds.Meta.GapPolicy == dataset.GapPolicySparse}, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ds.Bars[:prefix] {
		if err := eng.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := eng.Finish(engine.StopInterrupted); err != nil {
		t.Fatal(err)
	}
	res, err := eng.Result()
	if err != nil {
		t.Fatal(err)
	}
	var judged []domain.Signal
	for _, r := range res.Signals {
		if r.Result != "" {
			judged = append(judged, r)
		}
	}
	return map[string]string{
		"signals.csv": string(report.SignalsCSV(judged)),
		"orders.csv":  string(report.OrdersCSV(res.Orders)),
		"fills.csv":   string(report.FillsCSV(res.Fills)),
		"equity.csv":  string(report.EquityCSV(res.Equity)),
	}
}

// ledgerDiff 返回目录里与期望不一致的账本文件名。
func ledgerDiff(t *testing.T, dir string, want map[string]string) []string {
	t.Helper()
	var diffs []string
	for _, name := range report.LedgerFiles {
		if mustRead(t, filepath.Join(dir, name)) != want[name] {
			diffs = append(diffs, name)
		}
	}
	return diffs
}

// 失败运行的整目录期望：七个文件逐字节比较，stderr 三行逐字核对，并与参照账本差分（比较器带自检）。
func TestS3FailureRunFixtures(t *testing.T) {
	for _, fx := range failFixtures() {
		t.Run(fx.desc, func(t *testing.T) {
			w := newWS(t)
			data, cfg, sig := prepareFixture(t, w, fx)
			out := filepath.Join(w.root, "failed-run")
			stdout, stderr, code := runBT(t, failureArgs(data, cfg, sig, out)...)
			if code != 4 || stdout != "" {
				t.Fatalf("code=%d stdout=%q stderr:\n%s", code, stdout, stderr)
			}
			wantFailureDir(t, out)
			for name, want := range fx.want {
				if got := mustRead(t, filepath.Join(out, name)); got != want {
					t.Errorf("%s 与手推的期望不符:\n got:\n%s\nwant:\n%s", name, got, want)
				}
			}
			if got, want := mustRead(t, filepath.Join(out, "run.json")),
				wantFailureRunJSON(t, data, cfg, sig, fx, fx.configJSON); got != want {
				t.Errorf("run.json 与期望不符:\n got:\n%s\nwant:\n%s", got, want)
			}
			// stderr：第一行是运行错误，第二行说明失败详情的位置，第三行是溢出指引。
			wantStderr := "quay backtest: 内部错误: " + fx.want["failure.json"][strings.Index(fx.want["failure.json"], `"message": "`)+len(`"message": "`):strings.LastIndex(fx.want["failure.json"], `"`)] + "\n" +
				fmt.Sprintf("%s%s：账本只到出错之前最后一根完整的 K 线（第 %d 根，%s），未生成 report.html\n",
					failureDetailPrefix, out, fx.prefix, utcOf(at(openMinuteOfRow(t, fx.bars[fx.prefix-1])))) +
				overflowLine + "\n"
			if stderr != wantStderr {
				t.Errorf("stderr 不符:\n got %q\nwant %q", stderr, wantStderr)
			}
			sum := checkFailureInvariants(t, out, stderr, code)
			checkLexical(t, out)
			if sum["bars_processed"] != fmt.Sprint(fx.prefix) {
				t.Errorf("账本应为 %d 根: %s", fx.prefix, sum["bars_processed"])
			}
			// 差分：失败账本的四个 CSV 等于参照账本。它只能检出截断点多一根或少一根、收尾方式用错、过滤用错；
			// 账本内容对不对靠上面的手推期望。
			ref := referenceLedger(t, data, cfg, sig, fx.prefix)
			if d := ledgerDiff(t, out, ref); len(d) > 0 {
				t.Errorf("失败账本与参照账本不一致: %v", d)
			}
			// 比较器自检：四类输出各篡改一次，必须报出来。
			for name, tampered := range map[string]string{
				"signals.csv": ref["signals.csv"] + "fixture,x,0,0,0.00000000,accepted,\n",
				"orders.csv":  strings.Replace(ref["orders.csv"], "\n", ",x\n", 1),
				"fills.csv":   ref["fills.csv"] + "fixture,x,buy,0,0,0,0,0,0,0,0\n",
				"equity.csv":  strings.TrimSuffix(ref["equity.csv"], "\n"),
			} {
				bad := map[string]string{}
				for k, v := range ref {
					bad[k] = v
				}
				bad[name] = tampered
				if d := ledgerDiff(t, out, bad); len(d) == 0 {
					t.Errorf("比较器自检失败：篡改 %s 后没有报出", name)
				}
			}
		})
	}
}

// 失败账本只写已判定的信号行：加载期已判定的 outside_window、duplicate 行即使可用时刻在截断点之后也全部写出；
// 游标没走到的 later 不写；signals_count 等于写出的行数。
func TestS3FailureRunKeepsPrejudgedRows(t *testing.T) {
	w := newWS(t)
	e5 := e5Fixture(t)
	signals := e5.signals + signalLine("out", at(9), "1.00000000") +
		"fixture,buy-1,fixture-spot,BTC-USDT,1735689660000,1735689660000,0.0100\n"
	data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, signals)
	out := filepath.Join(w.root, "failed-run")
	stdout, stderr, code := runBT(t, failureArgs(data, cfg, sig, out)...)
	if code != 4 || stdout != "" {
		t.Fatalf("code=%d stdout=%q stderr:\n%s", code, stdout, stderr)
	}
	wantSignals := signalsHeader +
		"fixture,buy-1,1735689660000,1735689660000,0.01000000,accepted,\n" +
		"fixture,buy-1,1735689660000,1735689660000,0.01000000,duplicate,\n" +
		"fixture,sell-1,1735689780000,1735689780000,0.00000000,accepted,\n" +
		"fixture,out,1735690140000,1735690140000,1.00000000,outside_window,\n"
	if got := mustRead(t, filepath.Join(out, "signals.csv")); got != wantSignals {
		t.Errorf("signals.csv 不符:\n got:\n%s\nwant:\n%s", got, wantSignals)
	}
	if strings.Contains(mustRead(t, filepath.Join(out, "signals.csv")), "later") {
		t.Errorf("截断后才判定的信号不应写出")
	}
	for _, name := range []string{"orders.csv", "fills.csv", "equity.csv", "failure.json"} {
		if got := mustRead(t, filepath.Join(out, name)); got != e5.want[name] {
			t.Errorf("%s 应与 E5 相同:\n got:\n%s\nwant:\n%s", name, got, e5.want[name])
		}
	}
	sum := checkFailureInvariants(t, out, stderr, code)
	if sum["signals_count"] != "4" {
		t.Errorf("signals_count 应等于写出的 4 行: %s", sum["signals_count"])
	}
}

// 失败目录连跑两次一致。
func TestS3FailureRunRepeatable(t *testing.T) {
	w := newWS(t)
	e5 := e5Fixture(t)
	data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
	a, b := filepath.Join(w.root, "failed-a"), filepath.Join(w.root, "failed-b")
	_, stderrA, code := runBT(t, failureArgs(data, cfg, sig, a)...)
	_, stderrB, code2 := runBT(t, failureArgs(data, cfg, sig, b)...)
	if code != 4 || code2 != 4 {
		t.Fatalf("code=%d %d", code, code2)
	}
	compareDirs(t, a, b, report.FailureFiles)
	// 两次 stderr 只差输出目录名。
	if strings.Replace(stderrA, a, "X", -1) != strings.Replace(stderrB, b, "X", -1) {
		t.Errorf("两次 stderr 应只差目录名:\n%s\n%s", stderrA, stderrB)
	}
}

// snapshot 记录一个目录的全部条目、每个文件的字节与修改时间。
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name()] = fmt.Sprintf("%d|%s", info.ModTime().UnixNano(), mustRead(t, filepath.Join(dir, e.Name())))
	}
	return got
}

// 共识第 12 条：运行期内部错误发生时 --out 已存在（空目录、装着一次成功运行、装着一次失败运行），
// 不写任何文件：stderr 第一行仍是运行错误，第二行说明失败详情未写出及原因，预存目录的条目、字节与修改时间都不动。
func TestS3FailureRunWithExistingOut(t *testing.T) {
	w := newWS(t)
	e5 := e5Fixture(t)
	data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
	successful := filepath.Join(w.root, "successful")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", successful); code != 0 {
		t.Fatal(stderr)
	}
	failed := filepath.Join(w.root, "failed")
	if _, _, code := runBT(t, failureArgs(data, cfg, sig, failed)...); code != 4 {
		t.Fatal("准备失败目录时应退出 4")
	}
	empty := filepath.Join(w.root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		desc, dir string
	}{{"空目录", empty}, {"装着一次成功运行", successful}, {"装着一次失败运行", failed}} {
		t.Run(c.desc, func(t *testing.T) {
			before := snapshot(t, c.dir)
			stdout, stderr, code := runBT(t, failureArgs(data, cfg, sig, c.dir)...)
			if code != 4 || stdout != "" {
				t.Fatalf("code=%d stdout=%q stderr:\n%s", code, stdout, stderr)
			}
			lines := strings.Split(stderr, "\n")
			want2 := "失败详情未写出：输出目录已存在: " + c.dir + "；请换一个新的目录名（如追加 -2）重试"
			if len(lines) != 4 || !strings.HasPrefix(lines[0], "quay backtest: 内部错误: 净值 ") ||
				lines[1] != want2 || lines[2] != overflowLine || lines[3] != "" {
				t.Errorf("stderr 不符:\n%s", stderr)
			}
			if after := snapshot(t, c.dir); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Errorf("预存目录的条目、字节与修改时间应不变")
			}
			if c.dir != failed {
				if _, err := os.Stat(filepath.Join(c.dir, "failure.json")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("不应新增 failure.json")
				}
			}
		})
	}
}

// 共识第 13 条：失败输出自身写失败时清理目录（清理失败时如实说明），
// stderr 第一行仍是运行错误，另起一行说明失败详情未写出，退出码仍为 4。失败输出的第 1 至 7 次写入失败各一例。
func TestS3FailureOutputWriteFails(t *testing.T) {
	for failAt := 1; failAt <= len(report.FailureFiles); failAt++ {
		w := newWS(t)
		e5 := e5Fixture(t)
		data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
		fake := &btFailingFS{failAt: failAt}
		line, err := runBacktestWith(backtestInput{
			out: "/o/x", datasetDir: data, configPath: cfg, signalsPath: sig, fs: fake,
		})
		if err == nil || line != "" || domain.ExitCodeOf(err) != 4 {
			t.Fatalf("第 %d 次写入失败应退 4 且无 stdout: %v %q", failAt, err, line)
		}
		wantName := report.FailureFiles[failAt-1]
		if fake.writes != failAt || strings.Join(fake.names, ",") != strings.Join(report.FailureFiles[:failAt], ",") {
			t.Errorf("第 %d 次写入失败后不应继续写: %v", failAt, fake.names)
		}
		if len(fake.removed) != 1 || fake.removed[0] != "/o/x" {
			t.Errorf("应清理输出目录恰一次: %v", fake.removed)
		}
		var errb bytes.Buffer
		backtestFailure(&errb, err)
		lines := strings.Split(errb.String(), "\n")
		want2 := "失败详情未写出：写入 " + wantName + " 失败: disk full；已删除不完整的输出目录 /o/x，修正后可用同一目录名重试"
		if len(lines) != 4 || !strings.HasPrefix(lines[0], "quay backtest: 内部错误: 净值 ") || lines[1] != want2 ||
			lines[2] != overflowLine || lines[3] != "" {
			t.Errorf("第 %d 次写入失败的 stderr 不符:\n got %q\nwant 第二行 %q", failAt, errb.String(), want2)
		}
	}
	// 清理失败：不写「已删除」，说明须手动删除。
	w := newWS(t)
	e5 := e5Fixture(t)
	data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
	fake := &btFailingFS{failAt: 1, rmErr: errors.New("device busy")}
	line, err := runBacktestWith(backtestInput{out: "/o/x", datasetDir: data, configPath: cfg, signalsPath: sig, fs: fake})
	if err == nil || line != "" || domain.ExitCodeOf(err) != 4 {
		t.Fatalf("应退 4 且无 stdout: %v %q", err, line)
	}
	var errb bytes.Buffer
	backtestFailure(&errb, err)
	lines := strings.Split(errb.String(), "\n")
	want2 := "失败详情未写出：写入 run.json 失败: disk full；清理输出目录 /o/x 失败: device busy，请手动删除"
	if len(lines) != 4 || lines[1] != want2 || lines[2] != overflowLine {
		t.Errorf("stderr 不符:\n got %q\nwant 第二行 %q", errb.String(), want2)
	}
	if strings.Contains(errb.String(), "已删除") {
		t.Errorf("清理失败时不得写「已删除」")
	}
}
