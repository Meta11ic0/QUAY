package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/report"
	"example.com/quay/internal/strategy"
)

// backtestInput 是 flag 契约校验之后的一次回测所需的全部输入。
type backtestInput struct {
	out                        string
	datasetDir                 string
	configPath                 string
	signalsPath                string
	captureStatus, captureStop string
	fs                         outdir.FS // 写输出目录的文件操作，测试可注入
}

// flagged 把某一输入对应的错误与命令行参数关联，输出时套用「--<flag> <路径>: 原因」模板。
type flagged struct {
	flag string
	path string
	err  error
}

func (f *flagged) Error() string { return f.err.Error() }

func (f *flagged) Unwrap() error { return f.err }

// plain 标记应原样输出的错误（输出目录与写入失败）。
type plain struct{ err error }

func (p *plain) Error() string { return p.err.Error() }

func (p *plain) Unwrap() error { return p.err }

// runFailure 是运行期内部错误的对外形态：第一行是运行错误，
// 其后各行说明失败详情写到了哪里；溢出另附一行指引。
type runFailure struct {
	err   error
	notes []string
}

func (r *runFailure) Error() string {
	return strings.Join(append([]string{r.err.Error()}, r.notes...), "\n")
}

func (r *runFailure) Unwrap() error { return r.err }

// overflowHint 是溢出类错误的固定指引，写在 stderr 的最后一行。
const overflowHint = "通常是 initial_cash 或目标仓位的数量级写错；核对后请换一个新的输出目录重试"

// runBacktestWith 执行一次回测。校验与执行的顺序是冻结的：
// 数据集、配置、组合（mode 与 flags、time_mode）、signals 文件、运行、建目录写文件。
// 输入校验失败（退出 2）不留下目录。运行成功后先把全部输出在内存里渲染成字节，
// 再独占创建输出目录并按固定顺序发布，成功版 summary.json 最后写，作为收尾标记。
// 成功时返回 stdout 行。
func runBacktestWith(in backtestInput) (string, error) {
	ds, err := dataset.Load(in.datasetDir)
	if err != nil {
		return "", &flagged{"--dataset", in.datasetDir, err}
	}
	cfgRaw, err := dataset.ReadFile(in.configPath)
	if err != nil {
		return "", &flagged{"--config", in.configPath, err}
	}
	cfg, err := engine.ParseConfig(cfgRaw)
	if err != nil {
		return "", &flagged{"--config", in.configPath, err}
	}
	// mode 与 --signals 的组合属用法错误。
	if cfg.Mode == engine.ModeStrategy && in.signalsPath != "" {
		return "", domain.NewFault(domain.FaultUsage, "mode_signals_mismatch", "",
			"mode=strategy 时不得提供 --signals")
	}
	if cfg.Mode == engine.ModeSignals && in.signalsPath == "" {
		return "", domain.NewFault(domain.FaultUsage, "mode_signals_mismatch", "",
			"mode=signals 时须提供 --signals")
	}
	var rows []domain.Signal
	signalsSHA := "" // 没有外部信号文件时为空串
	if in.signalsPath != "" {
		// 外部信号只能配历史可用的数据集；这项组合检查先于读取信号文件。
		if ds.Meta.TimeMode != dataset.TimeModeHistorical {
			return "", &flagged{"--signals", in.signalsPath, domain.NewFault(domain.FaultInput, "time_mode", "",
				"数据集 time_mode 须为 %s，得到 %s", dataset.TimeModeHistorical, ds.Meta.TimeMode)}
		}
		sigRaw, err := dataset.ReadFile(in.signalsPath)
		if err != nil {
			return "", &flagged{"--signals", in.signalsPath, err}
		}
		set, err := dataset.LoadSignals(sigRaw, ds.Meta)
		if err != nil {
			return "", &flagged{"--signals", in.signalsPath, err}
		}
		rows, signalsSHA = set.Rows, set.Fingerprint
	}
	// 运行：区间由数据集元数据显式传入。
	win := engine.Window{
		FromMS: ds.Meta.FromMS,
		ToMS:   ds.Meta.ToMS,
		Sparse: ds.Meta.GapPolicy == dataset.GapPolicySparse,
	}
	res, failedAt, err := runEngine(cfg, cfg.Strategy, win, ds.Bars, rows)
	if err != nil {
		return "", in.failedRun(err, failedAt, ds, cfgRaw, rows, signalsSHA, win)
	}
	// 全部计算成功后、建目录之前，把七个文件都在内存里渲染好：渲染错误不会留下半成品目录。
	files, last, err := (report.Input{
		Command: "backtest", RunMode: report.RunModeReplay,
		Meta: ds.Meta, Bars: ds.Bars, Gaps: dataset.Gaps(ds.Meta.FromMS, ds.Meta.ToMS, ds.Bars),
		Config: cfg, Result: res,
		SignalsSHA: signalsSHA, ConfigSHA: dataset.SHA256Hex(cfgRaw),
		AppVersion: appVersion, StopReason: report.StopCompleted,
	}).Files()
	if err != nil {
		return "", &plain{err}
	}
	if err := outdir.CreateDir(in.fs, in.out); err != nil {
		return "", &plain{err}
	}
	if err := outdir.Publish(in.fs, in.out, files, last); err != nil {
		// 写入失败由命令清理目录，并说明清理的结果。
		return "", &plain{fmt.Errorf("%w\n%s", err, outdir.CleanupOnFailure(in.fs, in.out))}
	}
	s := res.Summary
	return fmt.Sprintf("ok out=%s mode=%s bars=%d signals=%d fills=%d final_equity=%s",
		in.out, cfg.Mode, s.BarsProcessed, s.SignalsCount, s.FillsCount, s.FinalEquity), nil
}

// runEngine 跑完一次回测。出错时一并返回出错 K 线的下标：在 OnBar 里出错时是那根的下标，
// 其余阶段（构造、收尾、取结果）出错时为 -1。
func runEngine(cfg *engine.Config, strat strategy.Strategy, win engine.Window, bars []domain.Candle, rows []domain.Signal) (engine.Result, int, error) {
	return runEngineWithStop(cfg, strat, win, bars, rows, engine.StopCompleted)
}

func runEngineWithStop(cfg *engine.Config, strat strategy.Strategy, win engine.Window, bars []domain.Candle, rows []domain.Signal, stop engine.StopKind) (engine.Result, int, error) {
	eng, err := engine.New(cfg, strat, win, rows)
	if err != nil {
		return engine.Result{}, -1, err
	}
	for i, c := range bars {
		if err := eng.OnBar(c); err != nil {
			return engine.Result{}, i, err
		}
	}
	if err := eng.Finish(stop); err != nil {
		return engine.Result{}, -1, err
	}
	res, err := eng.Result()
	return res, -1, err
}

// failedRun 处理运行期出错。只有 OnBar 返回的内部错误才写失败目录（共识第 8 条）：
// 用同一份配置字节重新解析得到新的策略实例，对出错之前的 K 线重放并按中断收尾，
// 取其账本 L，写 run.json、L 的四个 CSV、failure.json 与失败版 summary.json，不写 report.html。
// 其余出错（构造、收尾、取结果，或引擎在运行中发现的数据契约错误）维持只有 stderr。
// 任何一步走不通都退回只有 stderr：第一行始终是运行错误，退出码仍为 4。
func (in backtestInput) failedRun(err error, failedAt int, ds *dataset.Dataset, cfgRaw []byte, rows []domain.Signal, signalsSHA string, win engine.Window) error {
	var f *domain.Fault
	if failedAt < 0 || !errors.As(err, &f) || f.Kind != domain.FaultInternal {
		return err
	}
	// 重新解析同一份配置字节：得到全新的策略实例，同时用于失败运行的配置快照。
	cfg, cerr := engine.ParseConfig(cfgRaw)
	if cerr != nil {
		return err
	}
	ledger, ok := replayPrefix(cfg, win, ds.Bars[:failedAt], rows)
	if !ok {
		return err
	}
	failure := &runFailure{err: err}
	// 溢出类错误在最后一行附固定指引。
	finish := func(line string) error {
		failure.notes = append(failure.notes, line)
		if f.Reason == domain.ReasonFixedPointOverflow {
			failure.notes = append(failure.notes, overflowHint)
		}
		return failure
	}
	files, last, rerr := (report.Input{
		Command: "backtest", RunMode: report.RunModeReplay,
		Meta: ds.Meta, Bars: ds.Bars[:failedAt], Config: cfg, Result: ledger,
		SignalsSHA: signalsSHA, ConfigSHA: dataset.SHA256Hex(cfgRaw),
		AppVersion: appVersion, StopReason: report.StopInternalError, Failure: f, CaptureStatus: in.captureStatus, CaptureStop: in.captureStop,
	}).Files()
	if rerr != nil {
		// 重放后的账本渲染不出失败输出：退回只有 stderr。
		return err
	}
	if mkdirErr := outdir.CreateDir(in.fs, in.out); mkdirErr != nil {
		// 目录已被占用、父目录不存在或建目录失败：不写任何文件，预存目录不动。
		return finish("失败详情未写出：" + strings.ReplaceAll(mkdirErr.Error(), "\n", "；"))
	}
	if perr := outdir.Publish(in.fs, in.out, files, last); perr != nil {
		// 失败输出自身写失败：清理目录，清理失败时如实说明。
		return finish("失败详情未写出：" + strings.ReplaceAll(perr.Error(), "\n", "；") + "；" + outdir.CleanupOnFailure(in.fs, in.out))
	}
	where := fmt.Sprintf("失败详情已写入 %s：", in.out)
	if failedAt == 0 {
		where += "出错前没有完整处理的 K 线，账本只有表头，未生成 report.html"
	} else {
		where += fmt.Sprintf("账本只到出错之前最后一根完整的 K 线（第 %d 根，%s），未生成 report.html",
			failedAt, time.UnixMilli(ds.Bars[failedAt-1].OpenTimeMS).UTC().Format("2006-01-02T15:04:05Z"))
	}
	return finish(where)
}

// replayPrefix 重放出错之前的 K 线并按中断收尾，得到失败运行的账本。
// cfg 须是重新解析配置字节得到的实例：出错引擎里的策略实例状态不可信，不能用。
// 区间沿用数据集的 from_ms、to_ms 与 sparse 标记，只是少喂 K 线。
func replayPrefix(cfg *engine.Config, win engine.Window, bars []domain.Candle, rows []domain.Signal) (engine.Result, bool) {
	eng, err := engine.New(cfg, cfg.Strategy, win, rows)
	if err != nil {
		return engine.Result{}, false
	}
	for _, c := range bars {
		if err := eng.OnBar(c); err != nil {
			return engine.Result{}, false
		}
	}
	if err := eng.Finish(engine.StopInterrupted); err != nil {
		return engine.Result{}, false
	}
	res, err := eng.Result()
	return res, err == nil
}

// backtestFailure 按错误类别把失败写到 stderr。stdout 在失败时保持为空。
func backtestFailure(w io.Writer, err error) {
	if domain.IsUsage(err) {
		fmt.Fprintf(w, "quay backtest: %s\n运行 'quay backtest --help' 查看用法。\n", err)
		return
	}
	var fl *flagged
	if errors.As(err, &fl) {
		var f *domain.Fault
		if errors.As(err, &f) && f.Location != "" {
			if f.Reason == "bad_signals" {
				// 信号文件的出错位置是物理行号，紧贴路径书写，与 bars.csv:4: 的写法一致。
				fmt.Fprintf(w, "quay backtest: %s %s:%s: %s\n", fl.flag, fl.path, f.Location, fl.err)
			} else {
				// 配置的出错位置是 JSON 点路径。
				fmt.Fprintf(w, "quay backtest: %s %s: %s: %s\n", fl.flag, fl.path, f.Location, fl.err)
			}
			return
		}
		fmt.Fprintf(w, "quay backtest: %s %s: %s\n", fl.flag, fl.path, fl.err)
		return
	}
	var p *plain
	if errors.As(err, &p) {
		fmt.Fprintf(w, "quay backtest: %s\n", p.err)
		return
	}
	var f *domain.Fault
	if errors.As(err, &f) && f.Kind == domain.FaultInput {
		// 引擎在运行中发现的数据契约错误；经数据集校验后不可达，保留为防御分支。
		loc := ""
		if f.Location != "" {
			loc = f.Location + ": "
		}
		fmt.Fprintf(w, "quay backtest: 数据错误: %s%s\n", loc, f.Message)
		return
	}
	fmt.Fprintf(w, "quay backtest: 内部错误: %s\n", err)
}
