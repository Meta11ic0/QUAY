package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// 真实 Load 的输出直接喂给引擎：数据集、信号加载器与引擎经导出接口衔接的端到端冒烟。
// 逐格金额的期望在 CLI 层，这里只核对摘要值。
func runLoaded(t *testing.T, settingsPath, signalsPath string) engine.Result {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "golden-data")
	if err := dataset.CreateSample(dir); err != nil {
		t.Fatal(err)
	}
	ds, err := dataset.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgRaw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := engine.ParseConfig(cfgRaw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []domain.Signal
	if signalsPath != "" {
		raw, err := os.ReadFile(signalsPath)
		if err != nil {
			t.Fatal(err)
		}
		set, err := dataset.LoadSignals(raw, ds.Meta)
		if err != nil {
			t.Fatal(err)
		}
		rows = set.Rows
	}
	e, err := engine.New(cfg, cfg.Strategy, engine.Window{
		FromMS: ds.Meta.FromMS, ToMS: ds.Meta.ToMS,
		Sparse: ds.Meta.GapPolicy == dataset.GapPolicySparse,
	}, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ds.Bars {
		if err := e.OnBar(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Finish(engine.StopCompleted); err != nil {
		t.Fatal(err)
	}
	res, err := e.Result()
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLoadedDatasetExternalSignals(t *testing.T) {
	res := runLoaded(t, "../../testdata/golden/signals-settings.json", "../../testdata/golden/signals.csv")
	s := res.Summary
	if s.BarsProcessed != 5 || s.SignalsCount != 2 || s.FillsCount != 2 {
		t.Fatalf("计数不符: %+v", s)
	}
	for _, c := range []struct{ got, want string }{
		{s.TotalFees.String(), "2.29900000"},
		{s.FinalEquity.String(), "1005.40100000"},
		{s.ReturnRatio.String(), "0.00540100"},
		{s.MaxDrawdownRatio.String(), "0.00236954"},
	} {
		if c.got != c.want {
			t.Errorf("摘要值 got %s want %s", c.got, c.want)
		}
	}
}

func TestLoadedDatasetSMA(t *testing.T) {
	res := runLoaded(t, "../../testdata/golden/sma-settings.json", "")
	s := res.Summary
	if s.BarsProcessed != 5 || s.SignalsCount != 1 || s.FillsCount != 1 {
		t.Fatalf("计数不符: %+v", s)
	}
	if s.FinalEquity.String() != "999.99819940" || s.TotalFees.String() != "0.00120060" {
		t.Errorf("摘要值不符: %+v", s)
	}
}
