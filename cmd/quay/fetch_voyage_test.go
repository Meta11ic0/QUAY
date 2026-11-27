package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

func TestVoyageFetchValidateAndBacktest(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/markets/one-piece-dev/status":
			fmt.Fprint(w, `{"market_id":"one-piece-dev","state":"paused","event_time":"2025-01-01T00:10:17Z","server_time":"2026-01-01T00:00:00Z"}`)
		case "/v1/markets/one-piece-dev/bars":
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("symbol") != "TEST" || q.Get("interval") != "1m" ||
				q.Get("from") != "2025-01-01T00:00:00Z" || q.Get("to") != "2025-01-01T00:10:00Z" {
				t.Errorf("应按模拟时钟锁定 10 分钟窗口: %s %s", r.Method, r.URL)
			}
			bar := func(i, cents int, complete bool) string {
				return fmt.Sprintf(`{"start_time":"2025-01-01T00:%02d:00Z","end_time":"2025-01-01T00:%02d:00Z","open_cents":"%d","high_cents":"%d","low_cents":"%d","close_cents":"%d","volume":"7","complete":%t}`,
					i, i+1, cents, cents, cents, cents, complete)
			}
			fmt.Fprintf(w, `{"as_of_seq":"42","items":[%s]}`, strings.Join([]string{
				bar(1, 10000, true), bar(2, 11000, true), bar(2, 11000, true), bar(3, 11000, true),
				bar(4, 9012, true), bar(5, 12000, false), bar(6, 14000, true), bar(7, 13000, true),
			}, ","))
		default:
			t.Errorf("未知请求: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer stub.Close()

	root := t.TempDir()
	data := filepath.Join(root, "data")
	var stdout, stderr bytes.Buffer
	code := run(&stdout, &stderr, []string{"fetch", "--source", "voyagefeed", "--base-url", stub.URL,
		"--market", "one-piece-dev", "--instrument", "TEST", "--last", "10m", "--out", data})
	if code != 0 || !strings.Contains(stdout.String(), "bars=6 requests=2 duplicates_ignored=1 unconfirmed_skipped=1 missing=4") {
		t.Fatalf("fetch 退出 %d: %s %s", code, &stdout, &stderr)
	}
	var meta wire.Meta
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(data, "raw", "0002.meta.json"))), &meta); err != nil || meta.AsOfSeq != "42" {
		t.Fatalf("bars 的 as_of_seq 应保存在对应证据中: %+v %v", meta, err)
	}
	ds, err := dataset.Load(data)
	if err != nil || ds.Meta.GapPolicy != dataset.GapPolicySparse || ds.Meta.BaseUnit != "SHARE" || ds.Meta.QuoteUnit != "SIM" ||
		ds.Bars[3].Open.String() != "90.12000000" || ds.Bars[3].Volume.String() != "7.00000000" {
		t.Fatalf("期望稀疏数据、来源单位及精确 OHLCV: %+v %v", ds, err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(&stdout, &stderr, []string{"validate", "--dataset", data}); code != 0 ||
		stdout.String() != "ok rows=6 missing=4 source=voyagefeed-rest\n" {
		t.Fatalf("validate 退出 %d: %s %s", code, &stdout, &stderr)
	}

	out := filepath.Join(root, "run")
	if _, diagnostic, code := runBT(t, "--dataset", data, "--config", "../../testdata/golden/voyage-settings.json", "--out", out); code != 0 {
		t.Fatalf("backtest 退出 %d: %s", code, diagnostic)
	}
	fills := strings.Split(strings.TrimSpace(mustRead(t, filepath.Join(out, "fills.csv"))), "\n")
	if len(fills) != 2 || !strings.Contains(fills[1], ",buy,1.00000000,90.17000000,") {
		t.Fatalf("只有一笔整股成交，应使用等待过后的开盘价: %v", fills)
	}
	orders := mustRead(t, filepath.Join(out, "orders.csv"))
	if strings.Count(orders, "cancelled,gap_cancelled") != 2 {
		t.Errorf("中段和尾段缺口应取消卖出意向: %s", orders)
	}
	summary := mustRead(t, filepath.Join(out, "summary.json"))
	if !strings.Contains(summary, `"final_position": "1.00000000"`) {
		t.Errorf("跨缺口应保留已成交仓位: %s", summary)
	}
	report := mustRead(t, filepath.Join(out, "report.html"))
	for _, value := range []string{"one-piece-dev", "TEST", "股", "模拟币"} {
		if !strings.Contains(report, value) {
			t.Errorf("报告缺少 %q", value)
		}
	}
}

func TestVoyageFetchWindowAfterSimulationTime(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/markets/one-piece-dev/status" {
			t.Errorf("窗口无效时只应发出状态请求，得到 %s", r.URL)
		}
		fmt.Fprint(w, `{"market_id":"one-piece-dev","state":"running","event_time":"2025-01-01T00:10:17Z"}`)
	}))
	defer stub.Close()

	data := filepath.Join(t.TempDir(), "data")
	var stdout, stderr bytes.Buffer
	code := run(&stdout, &stderr, []string{"fetch", "--source", "voyagefeed", "--base-url", stub.URL,
		"--market", "one-piece-dev", "--instrument", "TEST", "--from", "2025-01-01T00:00:00Z",
		"--to", "2025-01-01T00:11:00Z", "--out", data})
	if code != 2 || stdout.Len() != 0 {
		t.Fatalf("模拟窗口越界应退出 2: %d %s %s", code, &stdout, &stderr)
	}
	var failure domain.FailureDoc
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(data, "failure.json"))), &failure); err != nil ||
		failure.Source != dataset.SourceVoyageREST || failure.Reason != domain.ReasonDataWindow ||
		!fexists(filepath.Join(data, "raw", "0001.body")) || fexists(filepath.Join(data, "dataset.json")) {
		t.Fatalf("应保留状态原文和失败详情: %+v %v", failure, err)
	}
}
