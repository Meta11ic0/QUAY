package report

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// 本文件是报告包测试共用的夹具：内置黄金样本的内存构造，以及「用引擎跑一遍」的辅助函数。

const (
	signalsSettings = `{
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
`
	smaSettings = `{
  "mode": "strategy",
  "strategy": {"id": "sma-target-v1", "params": {"period": 2, "long_target_base": "0.01000000"}},
  "initial_cash": "1000.00000000",
  "max_position_base": "0.01000000",
  "qty_step_base": "0.00000001",
  "price_step_quote": "0.01000000",
  "min_order_base": "0.00000001",
  "fee_bps": 10,
  "slippage_bps": 5,
  "latency_ms": 0
}
`
	// goldenStart 是黄金样本第一根 K 线的开盘时刻：2025-01-01T00:00:00Z。
	goldenStart int64 = 1735689600000
)

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("解析整数 %q: %v", s, err)
	}
	return v
}

// goldenMeta 是内置黄金样本的数据集元数据，各字段与 `quay sample` 写出的 dataset.json 相同。
func goldenMeta() dataset.Metadata {
	return dataset.Metadata{
		SchemaVersion: 1, Source: "fixture", Market: "fixture-spot", Instrument: "BTC-USDT",
		BaseUnit: "BTC", QuoteUnit: "USDT", BarMS: 60000,
		FromMS: goldenStart, ToMS: goldenStart + 5*60000, RowCount: 5,
		TimeMode: "historical-close", GapPolicy: "dense", BarsSHA256: "650cc9f7ee0df235658aa896e91d458dc522d1b5f244b575674dd94ca21f22bd",
	}
}

// goldenRows 读 testdata/golden 下的一个 CSV，返回去掉表头后的各行（按逗号切分）。
func goldenRows(t *testing.T, name string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatalf("读取黄金样本 %s: %v", name, err)
	}
	var rows [][]string
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n")[1:] {
		rows = append(rows, strings.Split(line, ","))
	}
	return rows
}

// goldenBars 是黄金样本的五根 K 线。
func goldenBars(t *testing.T) []domain.Candle {
	t.Helper()
	var bars []domain.Candle
	for _, f := range goldenRows(t, "bars.csv") {
		bars = append(bars, domain.Candle{
			OpenTimeMS: mustInt(t, f[0]), CloseTimeMS: mustInt(t, f[1]), AvailableAtMS: mustInt(t, f[2]),
			Open: fx(f[4]), High: fx(f[5]), Low: fx(f[6]), Close: fx(f[7]), Volume: fx(f[8]),
		})
	}
	return bars
}

// goldenSignals 是黄金样本的两条外部信号，结果尚未判定（由引擎判定）。
func goldenSignals(t *testing.T) []domain.Signal {
	t.Helper()
	var rows []domain.Signal
	for _, f := range goldenRows(t, "signals.csv") {
		rows = append(rows, domain.Signal{
			Source: f[0], ID: f[1], EventTimeMS: mustInt(t, f[4]), AvailableAtMS: mustInt(t, f[5]), Target: fx(f[6]),
		})
	}
	return rows
}

// runInput 用引擎跑一遍，返回成功运行的渲染输入。
func runInput(t *testing.T, settings string, meta dataset.Metadata, bars []domain.Candle, signals []domain.Signal) Input {
	t.Helper()
	cfg, err := engine.ParseConfig([]byte(settings))
	if err != nil {
		t.Fatalf("解析配置: %v", err)
	}
	if len(signals) == 0 && cfg.Mode == engine.ModeSignals {
		t.Fatalf("signals 模式需要信号")
	}
	eng, err := engine.New(cfg, cfg.Strategy, engine.Window{
		FromMS: meta.FromMS, ToMS: meta.ToMS, Sparse: meta.GapPolicy == dataset.GapPolicySparse,
	}, signals)
	if err != nil {
		t.Fatalf("构造引擎: %v", err)
	}
	for _, c := range bars {
		if err := eng.OnBar(c); err != nil {
			t.Fatalf("处理 K 线: %v", err)
		}
	}
	if err := eng.Finish(engine.StopCompleted); err != nil {
		t.Fatalf("收尾: %v", err)
	}
	res, err := eng.Result()
	if err != nil {
		t.Fatalf("取结果: %v", err)
	}
	gaps := dataset.Gaps(meta.FromMS, meta.ToMS, bars)
	return Input{
		Command: "backtest", RunMode: RunModeReplay, Meta: meta, Bars: bars, Gaps: gaps, Config: cfg, Result: res,
		SignalsSHA: "a59f5208", ConfigSHA: "7192bc46", AppVersion: "v0.1.0", StopReason: StopCompleted,
	}
}

// goldenInput 是两条黄金路径之一的渲染输入：外部信号运行或 SMA 策略运行。
func goldenInput(t *testing.T, sma bool) Input {
	t.Helper()
	if sma {
		return runInput(t, smaSettings, goldenMeta(), goldenBars(t), nil)
	}
	return runInput(t, signalsSettings, goldenMeta(), goldenBars(t), goldenSignals(t))
}

// flatBars 生成 n 根连续的平盘 K 线：价格恒为 price，成交量恒为 10，从 from 起每根一分钟。
func flatBars(n int, from int64, price domain.Fixed) []domain.Candle {
	bars := make([]domain.Candle, n)
	for i := range bars {
		open := from + int64(i)*60000
		bars[i] = domain.Candle{
			OpenTimeMS: open, CloseTimeMS: open + 60000, AvailableAtMS: open + 60000,
			Open: price, High: price, Low: price, Close: price, Volume: fx("10"),
		}
	}
	return bars
}

// sawBars 生成 n 根连续的锯齿 K 线：收盘价在 price 与 price+swing 之间来回，开高低收随之取值。
func sawBars(n int, from int64, price, swing domain.Fixed) []domain.Candle {
	bars := make([]domain.Candle, n)
	for i := range bars {
		open := from + int64(i)*60000
		c := price
		if i%2 == 1 {
			c = price + swing
		}
		hi, lo := c, c
		if i%2 == 1 {
			lo = price
		} else {
			hi = price + swing
		}
		bars[i] = domain.Candle{
			OpenTimeMS: open, CloseTimeMS: open + 60000, AvailableAtMS: open + 60000,
			Open: price, High: hi, Low: lo, Close: c, Volume: fx("10"),
		}
	}
	return bars
}

// metaFor 按窗口生成一份稠密数据集的元数据。
func metaFor(from, to int64) dataset.Metadata {
	m := goldenMeta()
	m.FromMS, m.ToMS = from, to
	m.RowCount = (to - from) / 60000
	m.MissingCount = 0
	return m
}
