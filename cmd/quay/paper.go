package main

import (
	"context"
	"errors"
	"fmt"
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

func (in paperInput) run(ctx context.Context) (string, error) {
	cfg, _, err := readStrategy(in.configPath)
	if err != nil {
		return "", &flagged{"--config", in.configPath, err}
	}
	canonical, err := report.ConfigJSON(cfg)
	if err != nil {
		return "", err
	}
	if err := outdir.CreateDir(in.fs, in.out); err != nil {
		return "", err
	}
	meta := dataset.CaptureMetadata()
	configSHA := dataset.SHA256Hex(canonical)
	start, err := report.RunJSON(report.RunDoc{
		SchemaVersion: report.SchemaVersion, AppVersion: appVersion, RunMode: report.RunModeLive,
		Source: meta.Source, Market: meta.Market, Instrument: meta.Instrument, BaseUnit: meta.BaseUnit, QuoteUnit: meta.QuoteUnit,
		Config: canonical, ConfigSHA256: configSHA, Dataset: report.DatasetDocOf(meta),
	})
	if err != nil {
		return "", err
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
		stats, err = okx.StreamLive(ctx, in.stream, func(frame okx.LiveFrame, bar domain.Candle, first bool) error {
			if err := writer.Append(frame.ReceivedAtMS, frame.Body, bar, first); err != nil {
				return err
			}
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
	if writer != nil {
		cap, writeErr := writer.Finish(status, stop, stats.Duplicates, stats.Unconfirmed)
		if writeErr != nil {
			err = errors.Join(writeErr, err)
			stop, _, kind = paperStop(err)
			if len(processed) != 0 {
				meta.FromMS = processed[0].OpenTimeMS
				meta.ToMS = processed[len(processed)-1].CloseTimeMS
				meta.RowCount = int64(len(processed))
			}
		} else if cap != nil {
			meta = cap.Meta
		}
	}

	res, ledgerErr := finishPaperLedger(eng, cfg, canonical, processed, kind, engineFailed)
	if ledgerErr != nil {
		return "", errors.Join(err, ledgerErr)
	}
	output := report.Input{
		Command: "paper", RunMode: report.RunModeLive, Meta: meta, Bars: processed,
		Config: cfg, ConfigSHA: configSHA, Result: res, AppVersion: appVersion, StopReason: stop,
		Stream: &report.StreamDoc{BeforeAck: stats.BeforeAck, OtherStream: stats.OtherStream, Pongs: stats.Pongs},
	}
	if capErr := paperReport(in, output, err); capErr != nil {
		return "", capErr
	}
	return fmt.Sprintf("ok out=%s mode=paper bars=%d signals=%d fills=%d final_equity=%s",
		in.out, res.Summary.BarsProcessed, res.Summary.SignalsCount, res.Summary.FillsCount, res.Summary.FinalEquity), nil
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
