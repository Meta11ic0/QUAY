package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 本文件是 S2 复核后补充的命令层用例：校验顺序、信号级优先级贯穿到输出、
// 报错文本逐字核对、输出路径被文件占用、名义额越界。

func recordedDataset(t *testing.T, w *ws, name string) string {
	t.Helper()
	lines := w.goldenBarLines(t)
	for i := 1; i < len(lines); i++ {
		f := strings.Split(lines[i], ",")
		f[3] = f[2] // received_at_ms 取可用时刻
		lines[i] = strings.Join(f, ",")
	}
	d := filepath.Join(w.root, name)
	writeDataset(t, d, lines[1:], "dense", "recorded-receive", at(0), at(5), 0, 5)
	return d
}

// overflowInputs 准备一套会在运行期溢出的输入：初始现金取定点上限，成交后价格上行使净值越界。
func overflowInputs(t *testing.T, w *ws) (data, cfg, sig string) {
	t.Helper()
	data = filepath.Join(w.root, "rise")
	writeDataset(t, data, []string{flatBar(0, "120"), flatBar(1, "120"), flatBar(2, "120"), flatBar(3, "200")},
		"dense", "historical-close", at(0), at(4), 0, 4)
	cfg = w.write(t, "max.json", `{`+strings.Replace(signalsConfigBase, `"1000"`, `"92233720368.54775807"`, 1)+`,"fee_bps":10,"slippage_bps":5,"latency_ms":0}`)
	sig = w.write(t, "s.csv", signalHeader+signalLine("buy-1", at(1), "0.01000000"))
	return data, cfg, sig
}

// strategyConfigBase 是 strategy 模式下除 strategy 对象以外的合法字段。
const strategyConfigBase = `"initial_cash":"1000","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0`

// 校验顺序：每对相邻阶段构造一个两边都出错的输入，报出的一定是靠前阶段的错误。
// 顺序为：flag 契约、数据集、配置、组合（mode 与 flags、time_mode）、signals 文件、运行、建目录写文件。
func TestBacktestValidationOrder(t *testing.T) {
	badSignals := func(t *testing.T, w *ws) string {
		return w.write(t, "bad.csv", strings.Replace(signalHeader, "target_base", "target", 1))
	}
	cases := []struct {
		desc     string
		prepare  func(t *testing.T, w *ws) []string
		exit     int
		usage    bool
		want     []string
		notWant  []string
		emptyOut bool // 预先存在的输出目录应保持为空
	}{
		{"缺 --config 且数据集不存在：先报用法错误", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", filepath.Join(w.root, "nope"), "--out", filepath.Join(w.root, "o")}
		}, 2, true, []string{"缺少必填参数 --config"}, nil, false},
		{"数据集与配置都不存在：先报数据集", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", filepath.Join(w.root, "nope"), "--config", filepath.Join(w.root, "nope.json"), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--dataset "}, []string{"--config "}, false},
		{"数据集与信号文件都不存在：先报数据集", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", filepath.Join(w.root, "nope"), "--config", goldenSignalsSettings, "--signals", filepath.Join(w.root, "nope.csv"), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--dataset "}, []string{"--signals "}, false},
		{"数据集正常、配置含未知字段、信号文件表头错：先报配置", func(t *testing.T, w *ws) []string {
			cfg := w.write(t, "c.json", `{"mode":"signals","extra":1,`+signalsConfigBase[len(`"mode":"signals",`):]+`}`)
			return []string{"--dataset", w.data, "--config", cfg, "--signals", badSignals(t, w), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--config ", "未知字段 extra"}, []string{"--signals "}, false},
		{"信号文件第 4 行出错、数据集会在运行期溢出：先报信号文件", func(t *testing.T, w *ws) []string {
			data, cfg, _ := overflowInputs(t, w)
			// 表头与前两行合法，第 4 行（表头计为第 1 行）少一列；若不先在读文件时报错，运行期会溢出并退出 4。
			sig := w.write(t, "late-bad.csv", signalHeader+signalLine("a", at(1), "1")+signalLine("b", at(3), "0")+
				"fixture,c,fixture-spot,BTC-USDT,1735689660000,1735689660000\n")
			return []string{"--dataset", data, "--config", cfg, "--signals", sig, "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"--signals ", ":4: 须为 7 个字段，得到 6"}, []string{"内部错误"}, false},
		{"strategy 配置带 --signals、数据集为 recorded-receive、信号文件表头错：先报 mode 组合", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", recordedDataset(t, w, "recorded"), "--config", goldenSMASettings, "--signals", badSignals(t, w), "--out", filepath.Join(w.root, "o")}
		}, 2, true, []string{"mode=strategy 时不得提供 --signals"}, nil, false},
		{"recorded-receive 数据集且信号文件表头错：先报 time_mode", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", recordedDataset(t, w, "recorded"), "--config", goldenSignalsSettings, "--signals", badSignals(t, w), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"数据集 time_mode 须为 historical-close"}, []string{"表头"}, false},
		// 这一行才有区分力：加载器内部也先查 time_mode，上一行去掉前置检查后结果不变；
		// 信号文件不存在时，前置检查在就报 time_mode，不在就报「文件不存在」。
		{"recorded-receive 数据集且信号文件不存在：先报 time_mode", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", recordedDataset(t, w, "recorded"), "--config", goldenSignalsSettings, "--signals", filepath.Join(w.root, "nope.csv"), "--out", filepath.Join(w.root, "o")}
		}, 2, false, []string{"数据集 time_mode 须为 historical-close"}, []string{"文件不存在"}, false},
		{"strategy 配置带 --signals 且信号文件不存在：先报 mode 组合", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", w.data, "--config", goldenSMASettings, "--signals", filepath.Join(w.root, "nope.csv"), "--out", filepath.Join(w.root, "o")}
		}, 2, true, []string{"mode=strategy 时不得提供 --signals"}, []string{"文件不存在"}, false},
		{"运行期溢出且 --out 已存在：第一行是运行错误，第二行含输出目录已存在", func(t *testing.T, w *ws) []string {
			data, cfg, sig := overflowInputs(t, w)
			o := filepath.Join(w.root, "o")
			if err := os.Mkdir(o, 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{"--dataset", data, "--config", cfg, "--signals", sig, "--out", o}
		}, 4, false, []string{"内部错误", "超出 8 位定点范围", "失败详情未写出：", "输出目录已存在", overflowHint},
			[]string{"失败详情已写入"}, true},
		{"输入全部正常但 --out 已存在：到建目录时才报", func(t *testing.T, w *ws) []string {
			o := filepath.Join(w.root, "o")
			if err := os.Mkdir(o, 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{"--dataset", w.data, "--config", goldenSMASettings, "--out", o}
		}, 4, false, []string{"输出目录已存在"}, nil, true},
		{"多余位置参数：先于一切输入检查", func(t *testing.T, w *ws) []string {
			return []string{"--dataset", filepath.Join(w.root, "nope"), "--config", filepath.Join(w.root, "nope.json"), "--out", filepath.Join(w.root, "o"), "extra"}
		}, 2, true, []string{"未知的参数"}, []string{"--dataset "}, false},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			w := newWS(t)
			args := c.prepare(t, w)
			stdout, stderr, code := runBT(t, args...)
			if code != c.exit || stdout != "" {
				t.Fatalf("code=%d（应为 %d） stdout=%q stderr:\n%s", code, c.exit, stdout, stderr)
			}
			for _, s := range c.want {
				if !strings.Contains(stderr, s) {
					t.Errorf("stderr 应含 %q:\n%s", s, stderr)
				}
			}
			for _, s := range c.notWant {
				if strings.Contains(stderr, s) {
					t.Errorf("stderr 不应含 %q（靠后阶段的错误被先报）:\n%s", s, stderr)
				}
			}
			if strings.Contains(stderr, "查看用法") != c.usage {
				t.Errorf("help 尾注的有无不符:\n%s", stderr)
			}
			var outPath string
			for i, a := range args {
				if a == "--out" {
					outPath = args[i+1]
				}
			}
			if c.emptyOut {
				entries, err := os.ReadDir(outPath)
				if err != nil || len(entries) != 0 {
					t.Errorf("预先存在的输出目录应保持为空: %v %v", err, entries)
				}
			} else if _, err := os.Stat(outPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("失败后不应留下输出目录 %s", outPath)
			}
		})
	}
}

// 信号级判定优先级贯穿到输出。一份混合信号文件里：
// 区间外且为负→outside_window；原行 accepted 后紧跟文本不同的 duplicate；
// 区间内超限→rejected,target_limit；区间外→outside_window。行序按 (可用时刻, source, id)。
func TestBacktestMixedSignalsFile(t *testing.T) {
	w := newWS(t)
	sig := w.write(t, "mixed.csv", signalHeader+
		signalLine("out", at(9), "1")+
		signalLine("over", at(1), "5")+
		signalLine("buy-1", at(1), "1.00000000")+
		signalLine("buy-1", at(1), "1.0")+
		signalLine("neg-out", at(9), "-1"))
	out := filepath.Join(w.root, "mixed-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings, "--signals", sig, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=signals bars=5 signals=5 fills=1 final_equity=1007.78900000\n"; stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	row := func(id string, avail int64, target, result, reason string) string {
		return fmt.Sprintf("fixture,%s,%d,%d,%s,%s,%s\n", id, avail, avail, target, result, reason)
	}
	wantFiles(t, out, map[string]string{
		"signals.csv": signalsHeader +
			row("buy-1", at(1), "1.00000000", "accepted", "") +
			row("buy-1", at(1), "1.00000000", "duplicate", "") +
			row("over", at(1), "5.00000000", "rejected", "target_limit") +
			row("neg-out", at(9), "-1.00000000", "outside_window", "") +
			row("out", at(9), "1.00000000", "outside_window", ""),
		"orders.csv": ordersHeader + "fixture,buy-1,1.00000000,buy,1.00000000,filled,,0\n",
		"fills.csv":  fillsHeader + strings.SplitAfter(goldenExternalFills, "\n")[1],
		"equity.csv": equityHeader +
			fmt.Sprintf("%d,%d,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(0), at(1)) +
			fmt.Sprintf("%d,%d,101.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(1), at(2)) +
			fmt.Sprintf("%d,%d,110.00000000,887.78900000,1.00000000,997.78900000,0.00221100\n", at(2), at(3)) +
			fmt.Sprintf("%d,%d,120.00000000,887.78900000,1.00000000,1007.78900000,0.00000000\n", at(3), at(4)) +
			fmt.Sprintf("%d,%d,120.00000000,887.78900000,1.00000000,1007.78900000,0.00000000\n", at(4), at(5)),
	})
}

// 稀疏缺口内的信号：可用时刻相同的两条各自判定，都记 gap_skipped，即使其中一条超限；
// 订单文件只有表头。
func TestBacktestSignalsInSparseGap(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "sparse")
	writeDataset(t, d, []string{flatBar(0, "100"), flatBar(1, "100"), flatBar(3, "100"), flatBar(4, "100")},
		"sparse", "historical-close", at(0), at(5), 1, 4)
	gapAt := at(2) + 30000
	sig := w.write(t, "s.csv", signalHeader+signalLine("g1", gapAt, "1")+signalLine("g2", gapAt, "5"))
	out := filepath.Join(w.root, "gap-run")
	stdout, stderr, code := runBT(t, "--dataset", d, "--config", goldenSignalsSettings, "--signals", sig, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=signals bars=4 signals=2 fills=0 final_equity=1000.00000000\n"; stdout != want {
		t.Fatalf("stdout 不符: %q", stdout)
	}
	flatEquity := equityHeader
	for _, m := range []int{0, 1, 3, 4} {
		flatEquity += fmt.Sprintf("%d,%d,100.00000000,1000.00000000,0.00000000,1000.00000000,0.00000000\n", at(m), at(m+1))
	}
	wantFiles(t, out, map[string]string{
		"signals.csv": signalsHeader +
			fmt.Sprintf("fixture,g1,%d,%d,1.00000000,gap_skipped,\n", gapAt, gapAt) +
			fmt.Sprintf("fixture,g2,%d,%d,5.00000000,gap_skipped,\n", gapAt, gapAt),
		"orders.csv": ordersHeader,
		"fills.csv":  fillsHeader,
		"equity.csv": flatEquity,
	})
}

// 报错文本逐字核对：定位只出现一次，行号紧贴路径，语法错误带字节位置。
func TestBacktestErrorMessages(t *testing.T) {
	withSMA := func(strategy string) string {
		return `{"mode":"strategy","strategy":` + strategy + `,` + strategyConfigBase + `}`
	}
	cases := []struct {
		desc    string
		cfg     string // 配置内容；空串表示沿用黄金信号配置
		signals string // 信号文件内容；空串表示沿用黄金信号文件
		want    func(cfgPath, sigPath string) string
	}{
		{"字段值越界：消息不重复字段名", `{` + signalsConfigBase + `,"fee_bps":1001,"slippage_bps":1,"latency_ms":0}`, "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": fee_bps: 须为 0–1000 的整数，得到 1001\n"
			}},
		{"嵌套字段缺失：定位写点路径", withSMA(`{"params":{"period":2,"long_target_base":"0.01"}}`), "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": strategy.id: 缺少必填字段 id\n"
			}},
		{"params 内的未知键", withSMA(`{"id":"sma-target-v1","params":{"period":2,"extra":1,"long_target_base":"0.01"}}`), "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": strategy.params.extra: 未知字段 extra\n"
			}},
		{"strategy 下直接出现的未知键", withSMA(`{"id":"sma-target-v1","extra":1,"params":{"period":2,"long_target_base":"0.01"}}`), "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": strategy.extra: 未知字段 extra\n"
			}},
		{"params 内的参数越界", withSMA(`{"id":"sma-target-v1","params":{"period":1,"long_target_base":"0.01"}}`), "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": strategy.params.period: 须为 2–1000 的整数，得到 1\n"
			}},
		{"配置被截断：带字节位置", `{"mode":`, "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": mode: JSON 在第 8 字节处意外结束（文件被截断）\n"
			}},
		{"信号行出错：行号紧贴路径", "", signalHeader + "fixture,a,fixture-spot,BTC-USDT,1735689660000,1735689660000\n",
			func(_, sigPath string) string {
				return "quay backtest: --signals " + sigPath + ":2: 须为 7 个字段，得到 6\n"
			}},
		{"目标小于最小下单量：加载配置时拒绝", smaSettingsWith(t, `"min_order_base": "0.00000001"`, `"min_order_base": "0.02000000"`,
			`"max_position_base": "0.01000000"`, `"max_position_base": "0.05000000"`), "",
			func(cfgPath, _ string) string {
				return "quay backtest: --config " + cfgPath + ": strategy.params.long_target_base: 不得小于 min_order_base (0.02000000)，得到 0.01000000；买入数量小于最小下单量会被整单拒绝，该策略无法建仓\n"
			}},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			w := newWS(t)
			cfgPath, sigPath := goldenSignalsSettings, goldenSignalsCSV
			if c.cfg != "" {
				cfgPath = w.write(t, "c.json", c.cfg)
			}
			if c.signals != "" {
				sigPath = w.write(t, "s.csv", c.signals)
			}
			args := []string{"--dataset", w.data, "--config", cfgPath, "--out", filepath.Join(w.root, "o")}
			if strings.Contains(c.cfg, `"mode":"strategy"`) {
				// strategy 模式不得带 --signals。
				sigPath = ""
			} else {
				args = append(args, "--signals", sigPath)
			}
			stdout, stderr, code := runBT(t, args...)
			if code != 2 || stdout != "" {
				t.Fatalf("code=%d stdout=%q stderr:\n%s", code, stdout, stderr)
			}
			if want := c.want(cfgPath, sigPath); stderr != want {
				t.Fatalf("stderr 不符:\n got %q\nwant %q", stderr, want)
			}
		})
	}
}

// --out 被一个普通文件占用：文案说明是文件而不是目录，原文件不被改动。
func TestBacktestOutIsRegularFile(t *testing.T) {
	w := newWS(t)
	out := w.write(t, "occupied", "keep me")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", out)
	if code != 4 || stdout != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := "quay backtest: 输出路径已被一个文件占用: " + out + "\n请换一个新的目录名（如追加 -2）重试\n"
	if stderr != want {
		t.Fatalf("stderr 不符:\n got %q\nwant %q", stderr, want)
	}
	if got := mustRead(t, out); got != "keep me" {
		t.Fatalf("原文件被改动: %q", got)
	}
}

// 名义额越界在命令层：数量与价格各 1e6 时精确名义额超出定点范围，
// 报内部错误退出 4，stdout 为空，并写出失败目录（七个条目，无 report.html）。
func TestBacktestNotionalOverflow(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "huge")
	writeDataset(t, d, []string{flatBar(0, "1000000"), flatBar(1, "1000000"), flatBar(2, "1000000")},
		"dense", "historical-close", at(0), at(3), 0, 3)
	cfg := w.write(t, "c.json", `{`+strings.Replace(signalsConfigBase, `"max_position_base":"1"`, `"max_position_base":"2000000"`, 1)+`,"fee_bps":1,"slippage_bps":1,"latency_ms":0}`)
	sig := w.write(t, "s.csv", signalHeader+signalLine("big", at(1), "1000000"))
	out := filepath.Join(w.root, "huge-run")
	stdout, stderr, code := runBT(t, "--dataset", d, "--config", cfg, "--signals", sig, "--out", out)
	if code != 4 || stdout != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := "quay backtest: 内部错误: 名义成交额 1000100000000.00000000 超出 8 位定点范围（约 922 亿）" +
		"（第 3 根，开盘 2025-01-01T00:02:00Z）\n" +
		"失败详情已写入 " + out + "：账本只到出错之前最后一根完整的 K 线（第 2 根，2025-01-01T00:01:00Z），未生成 report.html\n" +
		overflowHint + "\n"
	if stderr != want {
		t.Fatalf("stderr 不符:\n got %q\nwant %q", stderr, want)
	}
	wantFailureDir(t, out)
	// 出错那根的成交与信号一律不出现；之前的意向记 cancelled/session_interrupted。
	if strings.Contains(mustRead(t, filepath.Join(out, "fills.csv")), "\nfixture") {
		t.Errorf("出错那根的成交不应出现")
	}
	if !strings.Contains(mustRead(t, filepath.Join(out, "orders.csv")), "cancelled,session_interrupted,0") {
		t.Errorf("待执行意向应记 cancelled/session_interrupted: %s", mustRead(t, filepath.Join(out, "orders.csv")))
	}
}

// smaSettingsWith 返回替换了若干字段后的黄金 SMA 配置文本。
func smaSettingsWith(t *testing.T, pairs ...string) string {
	t.Helper()
	s := mustRead(t, goldenSMASettings)
	for i := 0; i+1 < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("黄金 SMA 配置里找不到 %s", pairs[i])
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

// 最小下单量等于目标仓位时放行，且能正常成交；输出与黄金 SMA 运行逐字节相同。
func TestBacktestMinOrderEqualFills(t *testing.T) {
	w := newWS(t)
	cfg := w.write(t, "c.json", smaSettingsWith(t, `"min_order_base": "0.00000001"`, `"min_order_base": "0.01000000"`))
	out := filepath.Join(w.root, "equal-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", cfg, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=strategy bars=5 signals=1 fills=1 final_equity=999.99819940\n"; stdout != want {
		t.Fatalf("stdout 不符: %q", stdout)
	}
	wantFiles(t, out, goldenSMAFiles)
}

// --out 指向悬空的符号链接：那里既没有目录也没有文件，文案不说「目录已存在」。
func TestBacktestOutIsDanglingSymlink(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "dangling")
	if err := os.Symlink(filepath.Join(w.root, "nowhere"), out); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", out)
	if code != 4 || stdout != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := "quay backtest: 输出路径已存在: " + out + "\n请换一个新的目录名（如追加 -2）重试\n"
	if stderr != want {
		t.Fatalf("stderr 不符:\n got %q\nwant %q", stderr, want)
	}
}
