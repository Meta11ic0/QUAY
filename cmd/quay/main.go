// quay 是本地行情策略研究与模拟回测工具，位于 VoyageFeed 的下游。
// 本文件承载顶层分发、各子命令参数契约校验与退出码；sample 与 validate
// 分别负责本地样本、数据集校验、回测和历史行情下载。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/source/okx"
	"example.com/quay/internal/source/voyage"
)

const (
	appName       = "quay"
	appVersion    = "v0.1.0"
	schemaVersion = "1"
)

func versionLine() string {
	return fmt.Sprintf("%s %s schema=%s", appName, appVersion, schemaVersion)
}

const topLevelUsage = `quay 是本地行情策略研究与模拟回测工具（位于 VoyageFeed 下游）。

用法:
  quay <command> [flags]

命令:
  sample     生成内置五根 K 线黄金样本数据集
  validate   校验数据集的元数据、CSV 内容与指纹
  fetch      从 OKX 或 VoyageFeed 拉取已结束区间的历史 1m K 线
  backtest   对数据集或实时录制会话运行回测，输出明细与报告
  paper      连接 OKX 实时行情进行模拟交易，并录制可回放的会话
  version    打印版本信息

示例:
  quay sample --out out/golden-data
  quay validate --dataset out/golden-data
  quay backtest --dataset out/golden-data --config testdata/golden/sma-settings.json --out out/sma-run
  quay paper --config testdata/golden/sma-settings.json --max-bars 6 --out out/okx-paper
  quay backtest --capture out/okx-paper/capture --out out/okx-paper-replay

运行 "quay <command> --help" 查看各命令参数。
`

func main() {
	os.Exit(run(os.Stdout, os.Stderr, os.Args[1:]))
}

func run(stdout, stderr io.Writer, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, topLevelUsage)
		return 2
	}
	switch args[0] {
	case "-h", "--help":
		fmt.Fprint(stdout, topLevelUsage)
		return 0
	case "version":
		return runVersion(stdout, stderr, args[1:])
	case "sample":
		return runSample(stdout, stderr, args[1:])
	case "validate":
		return runValidate(stdout, stderr, args[1:])
	case "fetch":
		return runFetch(stdout, stderr, args[1:])
	case "backtest":
		return runBacktest(stdout, stderr, args[1:])
	case "paper":
		return runPaper(stdout, stderr, args[1:])
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(stderr, "quay: 未知的选项 %q\n运行 'quay --help' 查看用法。\n", args[0])
		return 2
	}
	fmt.Fprintf(stderr, "quay: 未知的命令 %q\n运行 'quay --help' 查看用法。\n", args[0])
	return 2
}

func runVersion(stdout, stderr io.Writer, args []string) int {
	if len(args) > 0 {
		fmt.Fprintf(stderr, "quay version: 未知的参数 %q\n运行 'quay --help' 查看用法。\n", args[0])
		return 2
	}
	fmt.Fprintln(stdout, versionLine())
	return 0
}

// newQuietFlagSet 建立静音的 FlagSet：包内错误输出全部丢弃，
// 错误信息从 Parse 返回值取得，usage 由本包按场景输出。
func newQuietFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// wasSet 报告名为 name 的 flag 是否在本次命令行中显式出现。
func wasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// rejectPositional 在子命令收到多余位置参数时报错并返回退出码 2，
// 其余情况返回 0。
func rejectPositional(cmd string, fs *flag.FlagSet, stderr io.Writer) int {
	if extra := fs.Args(); len(extra) > 0 {
		fmt.Fprintf(stderr, "quay %s: 未知的参数 %q\n运行 'quay %s --help' 查看用法。\n", cmd, extra[0], cmd)
		return 2
	}
	return 0
}

func writeCommandUsage(w io.Writer, name, desc string, fs *flag.FlagSet) {
	fmt.Fprintf(w, "用法: quay %s [flags]\n\n%s\n\n参数:\n", name, desc)
	fs.SetOutput(w)
	fs.PrintDefaults()
}

// parseTimeArg 校验 RFC3339 UTC 且对齐分钟的时刻参数，失败时返回带原因的错误。
func parseTimeArg(name, value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s 不是有效的 RFC3339 时间（示例 2025-01-01T00:00:00Z）: %q", name, value)
	}
	if _, off := t.Zone(); off != 0 {
		return time.Time{}, fmt.Errorf("%s 须为 UTC（以 Z 或 +00:00 结尾）: %s", name, value)
	}
	if t.Second() != 0 || t.Nanosecond() != 0 {
		return time.Time{}, fmt.Errorf("%s 须对齐分钟（秒与更小单位为零）: %s", name, value)
	}
	return t, nil
}

// parseLastMinutes 校验 <N>m 形式的正整数分钟参数。
func parseLastMinutes(s string) (int, bool) {
	if len(s) < 2 || s[len(s)-1] != 'm' {
		return 0, false
	}
	digits := s[:len(s)-1]
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func runSample(stdout, stderr io.Writer, args []string) int {
	fs := newQuietFlagSet("sample")
	out := fs.String("out", "", "输出目录（必填），独占创建，父目录须先存在")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeCommandUsage(stdout, "sample", "生成内置五根 K 线黄金样本数据集。", fs)
			return 0
		}
		fmt.Fprintf(stderr, "quay sample: %v\n运行 'quay sample --help' 查看用法。\n", err)
		return 2
	}
	if code := rejectPositional("sample", fs, stderr); code != 0 {
		return code
	}
	if *out == "" {
		fmt.Fprintln(stderr, "quay sample: 缺少必填参数 --out\n运行 'quay sample --help' 查看用法。")
		return 2
	}
	if err := dataset.CreateSample(*out); err != nil {
		fmt.Fprintf(stderr, "quay sample: %v\n", err)
		return domain.ExitCodeOf(err)
	}
	meta := dataset.SampleMetadata()
	fmt.Fprintf(stdout, "created %s rows=%d source=%s\n", *out, meta.RowCount, meta.Source)
	return 0
}

func runValidate(stdout, stderr io.Writer, args []string) int {
	fs := newQuietFlagSet("validate")
	dir := fs.String("dataset", "", "数据集目录（必填），含 dataset.json 与 bars.csv")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeCommandUsage(stdout, "validate", "校验数据集的元数据、CSV 内容与指纹。", fs)
			return 0
		}
		fmt.Fprintf(stderr, "quay validate: %v\n运行 'quay validate --help' 查看用法。\n", err)
		return 2
	}
	if code := rejectPositional("validate", fs, stderr); code != 0 {
		return code
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "quay validate: 缺少必填参数 --dataset\n运行 'quay validate --help' 查看用法。")
		return 2
	}
	ds, err := dataset.Load(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "quay validate: %v\n", err)
		return domain.ExitCodeOf(err)
	}
	missing := dataset.CountMissing(ds.Meta.FromMS, ds.Meta.ToMS, ds.Bars)
	fmt.Fprintf(stdout, "ok rows=%d missing=%d source=%s\n", len(ds.Bars), missing, ds.Meta.Source)
	return 0
}

func runFetch(stdout, stderr io.Writer, args []string) int {
	fs := newQuietFlagSet("fetch")
	source := fs.String("source", "", "数据源（必填）：okx 或 voyagefeed")
	from := fs.String("from", "", "起始时刻（okx 必填；voyagefeed 与 --last 二选一），RFC3339 UTC 且对齐分钟，如 2025-01-01T00:00:00Z")
	to := fs.String("to", "", "结束时刻（半开区间的右端点），须晚于 --from 且不晚于数据源时钟")
	out := fs.String("out", "", "输出目录（必填），独占创建，父目录须先存在；成功时含 bars.csv、dataset.json 与 raw/（每次请求的元数据与响应正文），失败时只留 raw/ 与 failure.json（内部错误只有 raw/；failure.json 写不出时两者都可能没有）")
	market := fs.String("market", "", "市场 ID（voyagefeed 必填，如 one-piece-dev）")
	instrument := fs.String("instrument", "", "标的代码（voyagefeed 必填）")
	last := fs.String("last", "", "最近区间（仅 voyagefeed，替代 --from/--to），<N>m 形式且 N 为 1–1440，如 30m")
	base := fs.String("base-url", "", "API 基址（可选）：只有协议与主机，可带端口，不得带用户信息、路径（末尾单独一个斜杠除外）、查询或片段；okx 须为 https://（其他地区按 OKX 文档替换为对应的通用端点），voyagefeed 可用 http:// 或 https://；默认按 --source：okx 为 https://openapi.okx.com，voyagefeed 为 http://127.0.0.1:8787")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeCommandUsage(stdout, "fetch", "从 OKX 或 VoyageFeed 拉取已结束区间的 1m K 线并生成数据集。\n"+
				"单次至多 31 天。OKX 固定 BTC-USDT 现货，每分钟须有一根。VoyageFeed 按模拟时钟确定窗口，允许缺分钟。\n\n"+
				"OKX：quay fetch --source okx --from 2025-01-01T00:00:00Z --to 2025-01-01T06:00:00Z --out out/btc-20250101\n"+
				"VoyageFeed：quay fetch --source voyagefeed --market one-piece-dev --instrument D14001F4649BOP --last 30m --out out/voyage-bars", fs)
			return 0
		}
		fmt.Fprintf(stderr, "quay fetch: %v\n运行 'quay fetch --help' 查看用法。\n", err)
		return 2
	}
	if code := rejectPositional("fetch", fs, stderr); code != 0 {
		return code
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "quay fetch: "+format+"\n运行 'quay fetch --help' 查看用法。\n", a...)
		return 2
	}
	switch *source {
	case "okx", "voyagefeed":
	default:
		if *source == "" {
			return fail("缺少必填参数 --source（okx 或 voyagefeed）")
		}
		return fail("--source 须为 okx 或 voyagefeed，得到 %q", *source)
	}
	if *out == "" {
		return fail("缺少必填参数 --out")
	}
	var lastMinutes int
	if *source == "okx" {
		for _, name := range []string{"last", "market"} {
			if wasSet(fs, name) {
				return fail("--source okx 不支持 --%s（该参数属于 voyagefeed）", name)
			}
		}
		if wasSet(fs, "instrument") {
			return fail("okx 源固定拉取 BTC-USDT，不接受 --instrument")
		}
		if *from == "" {
			return fail("缺少必填参数 --from")
		}
		if *to == "" {
			return fail("缺少必填参数 --to")
		}
	} else {
		if *market == "" {
			return fail("缺少必填参数 --market")
		}
		if *instrument == "" {
			return fail("缺少必填参数 --instrument")
		}
		hasRange := wasSet(fs, "from") || wasSet(fs, "to")
		hasLast := wasSet(fs, "last")
		if hasRange && hasLast {
			return fail("--last 与 --from/--to 互斥，只能提供其一")
		}
		if !hasRange && !hasLast {
			return fail("时间范围须提供 --from/--to 或 --last 之一")
		}
		if hasRange && (*from == "" || *to == "") {
			return fail("--from 与 --to 须成对提供")
		}
		if hasLast {
			var ok bool
			lastMinutes, ok = parseLastMinutes(*last)
			if !ok || lastMinutes > 1440 {
				return fail("--last 须为 <N>m 形式且 N 为 1–1440（如 30m），得到 %q", *last)
			}
		}
	}
	var fromT, toT time.Time
	if *from != "" {
		var err error
		if fromT, err = parseTimeArg("--from", *from); err != nil {
			return fail("%v", err)
		}
		if toT, err = parseTimeArg("--to", *to); err != nil {
			return fail("%v", err)
		}
		if !fromT.Before(toT) {
			return fail("--from 须早于 --to")
		}
	}
	if *source == "okx" {
		line, err := runFetchWith(fetchInput{
			out: *out, fromMS: fromT.UnixMilli(), toMS: toT.UnixMilli(), baseRaw: *base,
			limits: okx.DefaultLimits(), fs: outdir.OSFS{}, clock: clock.NewReal(),
		})
		if err != nil {
			fetchFailure(stderr, err)
			return domain.ExitCodeOf(err)
		}
		fmt.Fprintln(stdout, line)
		return 0
	}
	if err := voyage.ValidateIDs(*market, *instrument); err != nil {
		return fail("%v", err)
	}
	baseURL, err := voyage.ParseBaseURL(*base)
	if err != nil {
		return fail("%v", err)
	}
	var fromMS, toMS int64
	if lastMinutes == 0 {
		if fromT.UnixMilli() < 0 || toT.Sub(fromT) > 31*24*time.Hour {
			return fail("VoyageFeed 的 --from 须不早于 1970-01-01T00:00:00Z，单次时间范围最多 31 天")
		}
		fromMS, toMS = fromT.UnixMilli(), toT.UnixMilli()
	}
	line, err := runFetchVoyage(*out, voyage.Input{
		Base: baseURL, Market: *market, Instrument: *instrument,
		FromMS: fromMS, ToMS: toMS, LastMinutes: lastMinutes,
	})
	if err != nil {
		fetchFailure(stderr, err)
		return domain.ExitCodeOf(err)
	}
	fmt.Fprintln(stdout, line)
	return 0
}

func runBacktest(stdout, stderr io.Writer, args []string) int {
	fs := newQuietFlagSet("backtest")
	out := fs.String("out", "", "输出目录（必填），独占创建，父目录须先存在；写入 run.json、signals.csv、orders.csv、fills.csv、equity.csv、report.html、summary.json")
	dir := fs.String("dataset", "", "输入数据集目录（与 --capture 二选一；使用时须给 --config）")
	capture := fs.String("capture", "", "实时录制会话的 capture 目录（与 --dataset 二选一，只运行内置策略）")
	config := fs.String("config", "", "settings.json 配置文件路径（--dataset 必填，回放默认取父目录 run.json；回放时显式给出属于另一次实验）")
	signals := fs.String("signals", "", "外部目标仓位 CSV 路径（mode=signals 时必填，mode=strategy 时不得提供）；输入表头为 source,id,market,instrument,event_time_ms,available_at_ms,target_base")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeCommandUsage(stdout, "backtest", "对数据集或实时录制运行回测，输出逐笔明细、运行记录与离线 HTML 报告。\n示例:\n  quay backtest --dataset out/golden-data --config testdata/golden/sma-settings.json --out out/sma-run\n  quay backtest --capture out/okx-paper/capture --out out/okx-paper-replay", fs)
			return 0
		}
		fmt.Fprintf(stderr, "quay backtest: %v\n运行 'quay backtest --help' 查看用法。\n", err)
		return 2
	}
	if code := rejectPositional("backtest", fs, stderr); code != 0 {
		return code
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "quay backtest: "+format+"\n运行 'quay backtest --help' 查看用法。\n", a...)
		return 2
	}
	if *out == "" {
		return fail("缺少必填参数 --out")
	}
	if *dir != "" && *capture != "" {
		return fail("--dataset 与 --capture 只能提供其一")
	}
	if *dir == "" && *capture == "" {
		return fail("须提供 --dataset 或 --capture 之一")
	}
	if *dir != "" && *config == "" {
		return fail("使用 --dataset 时缺少必填参数 --config")
	}
	var line string
	var err error
	if *capture != "" {
		if *signals != "" {
			return fail("使用 --capture 时不得提供 --signals")
		}
		line, err = replayCapture(*capture, *config, *out, outdir.OSFS{})
	} else {
		line, err = runBacktestWith(backtestInput{
			out: *out, datasetDir: *dir, configPath: *config, signalsPath: *signals, fs: outdir.OSFS{},
		})
	}
	if err != nil {
		backtestFailure(stderr, err)
		return domain.ExitCodeOf(err)
	}
	fmt.Fprintln(stdout, line)
	return 0
}

func runPaper(stdout, stderr io.Writer, args []string) int {
	fs := newQuietFlagSet("paper")
	config := fs.String("config", "", "settings.json 配置文件路径（必填，只运行 BTC-USDT 的内置策略）")
	out := fs.String("out", "", "输出目录（必填），独占创建，父目录须先存在；写入 run.json、capture/（bars.csv、raw/、start.json、dataset.json）、账本、report.html 与 summary.json；用 quay backtest --capture <本目录>/capture --out <新目录> 回放")
	maxBars := fs.Int("max-bars", 0, "收到并处理的确认 K 线数量上限（默认 0 表示不限制，须为 0 或正整数）")
	ws := fs.String("ws-url", okx.DefaultWSURL, "OKX WebSocket 端点（完整 wss 地址；按所在地区替换，默认通用地址。不要用带 8443 端口的地址，当前版本会在握手后把它当作断线）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeCommandUsage(stdout, "paper", "连接 OKX 实时行情进行模拟交易并录制可回放会话。\n用 Ctrl-C 中断时退出 130，已录到的部分仍可回放。\n成功行里的 unconfirmed_skipped 是未收盘 K 线的推送行数（通常远大于 K 线根数），duplicates_ignored 是重复的 K 线行数；都只是记录，丢了多少 K 线看 capture/dataset.json 的 missing_count。", fs)
			return 0
		}
		fmt.Fprintf(stderr, "quay paper: %v\n运行 'quay paper --help' 查看用法。\n", err)
		return 2
	}
	if code := rejectPositional("paper", fs, stderr); code != 0 {
		return code
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "quay paper: "+format+"\n运行 'quay paper --help' 查看用法。\n", a...)
		return 2
	}
	if *config == "" {
		return fail("缺少必填参数 --config")
	}
	if *out == "" {
		return fail("缺少必填参数 --out")
	}
	if *maxBars < 0 {
		return fail("--max-bars 须为 0 或正整数，得到 %d", *maxBars)
	}
	endpoint, fault := okx.ParseWSURL(*ws)
	if fault != nil {
		return fail("%s", fault.Message)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	line, left, err := (paperInput{
		out: *out, configPath: *config, fs: outdir.OSFS{}, stderr: stderr,
		stream: okx.LiveInput{URL: endpoint.String(), MaxBars: *maxBars, Now: clock.NewReal().Now, Timer: clock.NewTimer},
	}).run(ctx)
	if err != nil {
		for _, text := range paperFailureReport(*out, err, left) {
			fmt.Fprintln(stderr, text)
		}
		if paperCanceled(err) {
			return 130
		}
		return domain.ExitCodeOf(err)
	}
	fmt.Fprintln(stdout, line)
	return 0
}
