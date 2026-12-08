package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/report"
	"example.com/quay/internal/source/okx"
)

type paperInput struct {
	out, configPath string
	fs              outdir.FS
	stream          okx.LiveInput
	open            func(string) (dataset.CaptureFile, error)
	// stderr 可选：录制期间的进度行写到这里，nil 表示不输出。
	stderr io.Writer
}

// paperLeft 是会话结束后输出目录里实际留下的东西，收尾提示按它分支。
type paperLeft struct {
	owned    bool   // 输出目录由本次运行创建
	rows     int    // 已写入并同步的 K 线行数，也就是回放能取到的根数
	status   string // 清单的录制状态；没有清单时为空
	blocked  bool   // 留下了不能按前缀恢复的标记
	engine   bool   // 引擎处理 K 线时出过错
	attempts int    // 发起过的连接数
}

func readStrategy(path string) (*engine.Config, []byte, error) {
	raw, err := dataset.ReadCaptureJSON(path)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := parseStrategy(raw)
	return cfg, raw, err
}

func parseStrategy(raw []byte) (*engine.Config, error) {
	cfg, err := engine.ParseConfig(raw)
	if err != nil {
		return nil, err
	}
	if cfg.Mode != engine.ModeStrategy {
		return nil, domain.NewFault(domain.FaultUsage, "mode_signals_mismatch", "", "实时录制及回放只接受 mode=strategy")
	}
	return cfg, nil
}

func (in paperInput) run(ctx context.Context) (string, paperLeft, error) {
	left := paperLeft{}
	cfg, _, err := readStrategy(in.configPath)
	if err != nil {
		return "", left, &flagged{"--config", in.configPath, err}
	}
	canonical, err := report.ConfigJSON(cfg)
	if err != nil {
		return "", left, err
	}
	if err := outdir.CreateDir(in.fs, in.out); err != nil {
		return "", left, err
	}
	left.owned = true
	meta := dataset.CaptureMetadata()
	configSHA := dataset.SHA256Hex(canonical)
	start, err := report.RunJSON(report.RunDoc{
		SchemaVersion: report.SchemaVersion, AppVersion: appVersion, RunMode: report.RunModeLive,
		Source: meta.Source, Market: meta.Market, Instrument: meta.Instrument, BaseUnit: meta.BaseUnit, QuoteUnit: meta.QuoteUnit,
		Config: canonical, ConfigSHA256: configSHA, Dataset: report.DatasetDocOf(meta),
	})
	if err != nil {
		return "", left, err
	}
	var writer *dataset.CaptureWriter
	err = outdir.Publish(in.fs, in.out, nil, outdir.File{Name: "run.json", Data: start})
	if err == nil {
		writer, err = dataset.OpenCapture(in.fs, filepath.Join(in.out, "capture"), in.open)
	}

	var eng *engine.Engine
	var processed []domain.Candle
	var stats okx.LiveStats
	var engineFailed bool
	if err == nil {
		in.stream.Subscribed = func() { in.say(paperSubscribed) }
		stats, err = okx.StreamLive(ctx, in.stream, func(frame okx.LiveFrame, bar domain.Candle, first bool) error {
			if err := writer.Append(frame.ReceivedAtMS, frame.Body, bar, first); err != nil {
				return err
			}
			in.say(paperProgress(writer.Rows(), in.stream.MaxBars, bar))
			if eng == nil {
				eng, err = engine.NewLive(cfg, bar.OpenTimeMS)
				if err != nil {
					return err
				}
			}
			if err := eng.OnBar(bar); err != nil {
				engineFailed = true
				return err
			}
			processed = append(processed, bar)
			return nil
		})
	}

	stop, status, kind := paperStop(err)
	left.attempts, left.engine = stats.Attempts, engineFailed
	if writer != nil {
		cap, writeErr := writer.Finish(status, stop, stats.Duplicates, stats.Unconfirmed)
		if writeErr != nil {
			err = errors.Join(writeErr, err)
			stop, _, kind = paperStop(err)
			meta.DuplicatesIgnored, meta.UnconfirmedSkipped = int64(stats.Duplicates), int64(stats.Unconfirmed)
			if len(processed) != 0 {
				meta.FromMS = processed[0].OpenTimeMS
				meta.ToMS = processed[len(processed)-1].CloseTimeMS
				meta.RowCount = int64(len(processed))
			}
		} else if cap != nil {
			meta = cap.Meta
		}
		left.rows = writer.Rows()
		if cap != nil {
			left.status = cap.Status
		}
		left.blocked = in.recoveryBlocked()
	}

	res, ledgerErr := finishPaperLedger(eng, cfg, canonical, processed, kind, engineFailed)
	if ledgerErr != nil {
		left.engine = true
		return "", left, errors.Join(err, ledgerErr)
	}
	output := report.Input{
		Command: "paper", RunMode: report.RunModeLive, Meta: meta, Bars: processed,
		Config: cfg, ConfigSHA: configSHA, Result: res, AppVersion: appVersion, StopReason: stop,
		Stream: &report.StreamDoc{BeforeAck: stats.BeforeAck, OtherStream: stats.OtherStream, Pongs: stats.Pongs},
	}
	if capErr := paperReport(in, output, err); capErr != nil {
		return "", left, capErr
	}
	return fmt.Sprintf("ok out=%s mode=paper bars=%d signals=%d fills=%d final_equity=%s stop=%s duplicates_ignored=%d unconfirmed_skipped=%d",
		in.out, res.Summary.BarsProcessed, res.Summary.SignalsCount, res.Summary.FillsCount, res.Summary.FinalEquity, stop,
		meta.DuplicatesIgnored, meta.UnconfirmedSkipped), left, nil
}

// say 写一行进度到 stderr；没有输出流或写失败都不影响会话。
func (in paperInput) say(line string) {
	if in.stderr != nil {
		fmt.Fprintln(in.stderr, "quay paper: "+line)
	}
}

const paperSubscribed = "已订阅 candle1m BTC-USDT，等待第一根收盘 K 线"

// paperProgress 是每接受一根 K 线后的一行进度：第几根、开盘时刻、收盘后多久收到。
// 接收时刻取本机墙钟，它早于收盘时刻只可能是本机时钟落后。
func paperProgress(n, max int, bar domain.Candle) string {
	count := fmt.Sprintf("第 %d 根", n)
	if max > 0 {
		count = fmt.Sprintf("第 %d/%d 根", n, max)
	}
	opened := "已录制" + count + " K 线（开盘 " + utcSecond(bar.OpenTimeMS) + "），"
	if delay := bar.ReceivedAtMS - bar.CloseTimeMS; delay < 0 {
		return fmt.Sprintf("%s收盘前 %d 毫秒收到（本机时钟可能比 OKX 慢）", opened, -delay)
	} else {
		return fmt.Sprintf("%s收盘后 %d 毫秒收到", opened, delay)
	}
}

// recoveryBlocked 报告录制目录里是否留下了不能按前缀恢复的标记。
func (in paperInput) recoveryBlocked() bool {
	for _, name := range []string{"recovery-blocked", "bars.unverified.csv"} {
		if _, err := in.fs.Stat(filepath.Join(in.out, "capture", name)); err == nil {
			return true
		}
	}
	return false
}

func finishPaperLedger(eng *engine.Engine, cfg *engine.Config, canonical []byte, processed []domain.Candle, kind engine.StopKind, failed bool) (engine.Result, error) {
	if failed {
		fresh, err := engine.ParseConfig(canonical)
		if err != nil {
			return engine.Result{}, err
		}
		if len(processed) != 0 {
			win := engine.Window{FromMS: processed[0].OpenTimeMS, ToMS: processed[len(processed)-1].CloseTimeMS}
			ledger, _, err := runEngineWithStop(fresh, fresh.Strategy, win, processed, nil, kind)
			return ledger, err
		}
		cfg, eng = fresh, nil
	}
	if eng == nil {
		var err error
		eng, err = engine.NewLive(cfg, 0)
		if err != nil {
			return engine.Result{}, err
		}
	}
	if err := eng.Finish(kind); err != nil {
		return engine.Result{}, err
	}
	return eng.Result()
}

func paperStop(err error) (string, string, engine.StopKind) {
	stop := report.StopInternalError
	var fault *domain.Fault
	switch {
	case err == nil:
		return report.StopMaxBarsReached, dataset.CaptureCompleted, engine.StopCompleted
	case paperCanceled(err):
		stop = report.StopUserInterrupted
	case errors.As(err, &fault):
		switch fault.Kind {
		case domain.FaultUpstream:
			stop = report.StopUpstreamInterrupted
		case domain.FaultInput:
			stop = report.StopDataError
		case domain.FaultIO:
			stop = report.StopIOError
		}
	}
	return stop, dataset.CaptureInterrupted, engine.StopInterrupted
}

func paperCanceled(err error) bool {
	var fault *domain.Fault
	return !errors.As(err, &fault) && errors.Is(err, context.Canceled)
}

func paperFailure(err error) (*domain.Fault, int) {
	if err == nil {
		return nil, 0
	}
	if paperCanceled(err) {
		return domain.NewFault(domain.FaultIO, domain.ReasonUserInterrupted, "", "用户中断实时会话"), 130
	}
	var fault *domain.Fault
	if errors.As(err, &fault) && domain.IsFailureReason(fault.Reason) {
		return fault, fault.ExitCode()
	}
	return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "%v", err), 4
}

// paperFailureReport 生成失败或中断时写到 stderr 的各行：先是错误本身（合并的错误逐个一行，
// 都带命令前缀），最后说明输出目录里留下了什么、接下来能做什么。输出目录不是本次运行创建的，
// 或者还没走到创建那一步时，只有错误本身。
func paperFailureReport(out string, err error, left paperLeft) []string {
	var lines []string
	noted := false
	for _, e := range paperSplit(err) {
		text := e.Error()
		if paperCanceled(e) {
			text = "用户中断实时会话"
		}
		var fault *domain.Fault
		if !noted && left.attempts > 1 && errors.As(e, &fault) && fault.Kind == domain.FaultUpstream {
			text += fmt.Sprintf("（首根前已尝试 %d 次）", left.attempts)
			noted = true
		}
		lines = append(lines, "quay paper: "+text)
	}
	if left.owned {
		lines = append(lines, paperLeftLine(out, err, left))
	}
	return lines
}

// paperSplit 把 errors.Join 合并的错误逐个摊开，其余错误原样返回。
func paperSplit(err error) []error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var list []error
		for _, e := range joined.Unwrap() {
			list = append(list, paperSplit(e)...)
		}
		return list
	}
	return []error{err}
}

// paperLeftLine 说明输出目录里留下了什么、接下来能做什么。rows 是已同步的 K 线行数，
// 也就是回放能取到的根数，不取引擎处理过的根数。
func paperLeftLine(out string, err error, left paperLeft) string {
	dir := "已保留输出目录 " + out + "（"
	replay := fmt.Sprintf("quay backtest --capture %q --out <新目录>", filepath.Join(out, "capture"))
	switch {
	case left.rows == 0:
		stop, _, _ := paperStop(err)
		return dir + "尚未录到 K 线，没有清单，不能回放）" + paperZeroRootAdvice(stop)
	case left.engine:
		return fmt.Sprintf("%s已录制 %d 根；回放会在同一处以内部错误结束，这是 quay 的缺陷，请连同输出目录一起反馈）", dir, left.rows)
	case left.blocked:
		return fmt.Sprintf("%s已录制 %d 根，但没能恢复到上次同步位置，不能回放）", dir, left.rows)
	case left.status == "":
		return fmt.Sprintf("%s已录制 %d 根，没有清单；回放时只取连续前缀：%s）", dir, left.rows, replay)
	}
	return fmt.Sprintf("%s已录制 %d 根，capture_status=%s；可用 %s 回放）", dir, left.rows, left.status, replay)
}

// paperZeroRootAdvice 是零根时按终止原因给的建议；用户中断不给。
func paperZeroRootAdvice(stop string) string {
	switch stop {
	case report.StopUpstreamInterrupted:
		return "；请检查网络、代理环境变量或 --ws-url，可达后换新目录重试"
	case report.StopDataError:
		return "；上游数据不符合约定，可换新目录重试，反复出现时请连同输出目录一起反馈"
	case report.StopIOError:
		return "；请检查磁盘空间与目录权限，修正后换新目录重试"
	case report.StopInternalError:
		return "；请连同输出目录一起反馈"
	}
	return ""
}

func paperReport(in paperInput, output report.Input, sessionErr error) error {
	output.Failure, output.FailureExitCode = paperFailure(sessionErr)
	files, last, err := output.Files()
	if err == nil {
		err = outdir.Publish(in.fs, in.out, files, last)
	}
	if err != nil {
		fault := domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, in.out, "发布模拟报告失败：%v", err)
		failed, sumErr := report.SummaryFrom(output.Result.Summary, report.StopIOError)
		if sumErr == nil {
			failure, _ := domain.FailureJSON(fault, "paper", output.Meta.Source, 4)
			sum, _ := report.SummaryJSON(failed)
			_ = outdir.Publish(in.fs, in.out, []outdir.File{{Name: "failure.json", Data: failure}}, outdir.File{Name: report.SummaryName, Data: sum})
		}
		return errors.Join(fault, sessionErr)
	}
	return sessionErr
}
