package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/report"
)

func capturedConfig(captureDir string) (*engine.Config, []byte, error) {
	path := filepath.Join(captureDir, "..", "run.json")
	raw, err := dataset.ReadCaptureJSON(path)
	if err != nil {
		return nil, nil, err
	}
	bad := func(message string) error {
		return domain.NewFault(domain.FaultInput, "capture_config", "run.json", "run.json: %s", message)
	}
	if err := domain.WalkStrict(raw, nil); err != nil {
		return nil, nil, bad(err.Error())
	}
	var run report.RunDoc
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, nil, bad(err.Error())
	}
	id := dataset.CaptureMetadata()
	if run.RunMode != report.RunModeLive || run.SchemaVersion != report.SchemaVersion ||
		run.Source != id.Source || run.Market != id.Market || run.Instrument != id.Instrument ||
		run.BaseUnit != id.BaseUnit || run.QuoteUnit != id.QuoteUnit {
		return nil, nil, bad("录制来源或版本无效")
	}
	cfg, err := parseStrategy(run.Config)
	if err != nil {
		return nil, nil, bad(err.Error())
	}
	canonical, err := report.ConfigJSON(cfg)
	if err != nil {
		return nil, nil, bad(err.Error())
	}
	if run.ConfigSHA256 != dataset.SHA256Hex(canonical) {
		return nil, nil, bad("config_sha256 与有效配置快照不符")
	}
	return cfg, canonical, nil
}

func replayCapture(dir, configPath, out string, fs outdir.FS) (string, error) {
	cap, err := dataset.LoadCapture(dir)
	if err != nil {
		return "", &flagged{"--capture", dir, err}
	}
	var cfg *engine.Config
	var raw []byte
	// 不给 --config 才取原录制的配置；显式给出属于另一次实验，身份仍由录制目录把关——有清单时是 dataset.json 的身份，无清单的前缀恢复才是 start.json。
	if configPath == "" {
		cfg, raw, err = capturedConfig(dir)
		if err != nil {
			return "", &flagged{"--capture", dir, err}
		}
	}
	if configPath != "" {
		cfg, raw, err = readStrategy(configPath)
		if err != nil {
			return "", &flagged{"--config", configPath, err}
		}
	}
	kind := engine.StopInterrupted
	if cap.Status == dataset.CaptureCompleted {
		kind = engine.StopCompleted
	}
	win := engine.Window{FromMS: cap.Meta.FromMS, ToMS: cap.Meta.ToMS}
	res, failedAt, err := runEngineWithStop(cfg, cfg.Strategy, win, cap.Bars, nil, kind)
	if err != nil {
		in := backtestInput{out: out, fs: fs, captureStatus: cap.Status, captureStop: cap.StopReason}
		return "", in.failedRun(err, failedAt, &cap.Dataset, raw, nil, "", win)
	}
	files, last, err := (report.Input{
		Command: "backtest", RunMode: report.RunModeReplay,
		Meta: cap.Meta, Bars: cap.Bars, Config: cfg, Result: res, ConfigSHA: dataset.SHA256Hex(raw),
		AppVersion: appVersion, StopReason: report.StopCompleted, CaptureStatus: cap.Status, CaptureStop: cap.StopReason,
	}).Files()
	if err != nil {
		return "", &plain{err}
	}
	if err := outdir.CreateDir(fs, out); err != nil {
		return "", &plain{err}
	}
	if err := outdir.Publish(fs, out, files, last); err != nil {
		return "", &plain{fmt.Errorf("%w\n%s", err, outdir.CleanupOnFailure(fs, out))}
	}
	s := res.Summary
	line := fmt.Sprintf("ok out=%s mode=%s bars=%d signals=%d fills=%d final_equity=%s capture_status=%s",
		out, cfg.Mode, s.BarsProcessed, s.SignalsCount, s.FillsCount, s.FinalEquity, cap.Status)
	if cap.StopReason != "" {
		// 这里的终止原因说的是原录制，不是本次回放命令（它自己是 completed）。
		line += " capture_stop=" + cap.StopReason
	}
	return line, nil
}
