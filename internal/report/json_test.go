package report

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// .config 本身是一份合法的 settings.json：ParseConfig 能原样解析，且各字段相等。
func TestConfigJSONRoundTrip(t *testing.T) {
	for _, settings := range []string{signalsSettings, smaSettings} {
		cfg, err := engine.ParseConfig([]byte(settings))
		if err != nil {
			t.Fatalf("解析配置: %v", err)
		}
		raw, err := ConfigJSON(cfg)
		if err != nil {
			t.Fatalf("生成配置快照: %v", err)
		}
		again, err := engine.ParseConfig(raw)
		if err != nil {
			t.Fatalf("快照应能被 ParseConfig 原样解析: %v\n%s", err, raw)
		}
		if again.Mode != cfg.Mode || again.StrategyID != cfg.StrategyID ||
			again.InitialCash != cfg.InitialCash || again.MaxPosition != cfg.MaxPosition ||
			again.QtyStep != cfg.QtyStep || again.PriceStep != cfg.PriceStep || again.MinOrder != cfg.MinOrder ||
			again.FeeBPS != cfg.FeeBPS || again.SlippageBPS != cfg.SlippageBPS || again.LatencyMS != cfg.LatencyMS {
			t.Errorf("往返后配置不相等:\n got %+v\nwant %+v", again, cfg)
		}
		// 再生成一次，字节相同：快照是规范化且稳定的。
		raw2, _ := ConfigJSON(again)
		if !bytes.Equal(raw, raw2) {
			t.Errorf("配置快照应稳定:\n%s\n%s", raw, raw2)
		}
	}
}

// 配置快照的键名与键序同 settings.json，金额为 8 位小数字符串，整数为 JSON 整数；signals 模式省略 strategy 键。
func TestConfigJSONShape(t *testing.T) {
	cfg, _ := engine.ParseConfig([]byte(smaSettings))
	raw, err := ConfigJSON(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// 单独取出时是紧凑 JSON；嵌进 run.json 后随整份文件缩进（见 TestRunJSONGolden）。
	want := `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":2,"long_target_base":"0.01000000"}},` +
		`"initial_cash":"1000.00000000","max_position_base":"0.01000000","qty_step_base":"0.00000001",` +
		`"price_step_quote":"0.01000000","min_order_base":"0.00000001","fee_bps":10,"slippage_bps":5,"latency_ms":0}`
	if string(raw) != want {
		t.Fatalf("策略模式的配置快照不符:\n got %s\nwant %s", raw, want)
	}
	cfg, _ = engine.ParseConfig([]byte(signalsSettings))
	raw, _ = ConfigJSON(cfg)
	if strings.Contains(string(raw), "strategy") {
		t.Errorf("signals 模式不应出现 strategy 键: %s", raw)
	}
	if !strings.Contains(string(raw), `"fee_bps":100`) || !strings.Contains(string(raw), `"latency_ms":0`) {
		t.Errorf("整数应为 JSON 整数: %s", raw)
	}
}

// stop_reason 到 status 是全函数：七个取值各有归属，未知值报错而不猜。
func TestStatusForStop(t *testing.T) {
	want := map[string]string{
		StopCompleted:           StatusCompleted,
		StopMaxBarsReached:      StatusCompleted,
		StopUserInterrupted:     StatusInterrupted,
		StopUpstreamInterrupted: StatusInterrupted,
		StopDataError:           StatusFailed,
		StopIOError:             StatusFailed,
		StopInternalError:       StatusFailed,
	}
	if len(want) != len(stopStatus) {
		t.Fatalf("stop_reason 清单变了：用例 %d 项，实现 %d 项", len(want), len(stopStatus))
	}
	for stop, status := range want {
		got, err := StatusForStop(stop)
		if err != nil || got != status {
			t.Errorf("%s 应为 %s: %q %v", stop, status, got, err)
		}
	}
	for _, bad := range []string{"", "internal", "completed ", "OVERFLOW"} {
		if _, err := StatusForStop(bad); err == nil {
			t.Errorf("未知的 stop_reason %q 应报错", bad)
		}
	}
	// S3 可达的两行：退出 0 加 completed，退出 4 加 internal_error。
	if s, _ := StatusForStop(StopCompleted); s != StatusCompleted {
		t.Errorf("completed 应为正常结束")
	}
	if s, _ := StatusForStop(StopInternalError); s != StatusFailed {
		t.Errorf("internal_error 应为失败")
	}
}

// summary.json 的字段与类型按第 6 节：金额、持仓与比例是 8 位小数的字符串，计数与末根时刻是整数，
// 数值直接取账本的摘要值。整文件的手写黄金期望只放在命令层（cmd/quay/backtest_s3_test.go），这里不放第二份。
func TestSummaryJSONFields(t *testing.T) {
	money := regexp.MustCompile(`^-?[0-9]+\.[0-9]{8}$`)
	count := regexp.MustCompile(`^-?[0-9]+$`)
	for _, sma := range []bool{false, true} {
		in := goldenInput(t, sma)
		doc, err := SummaryFrom(in.Result.Summary, StopCompleted)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := SummaryJSON(doc)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if want := "schema_version,status,bars_processed,signals_count,fills_count,initial_cash,final_cash,final_position," +
			"final_equity,total_fees,return_ratio,max_drawdown_ratio,last_bar_open_time_ms,stop_reason"; strings.Join(topKeys(string(raw)), ",") != want {
			t.Errorf("summary.json 的键集或键序不符: %v", topKeys(string(raw)))
		}
		for _, k := range []string{"initial_cash", "final_cash", "final_position", "final_equity", "total_fees", "return_ratio", "max_drawdown_ratio"} {
			var v string
			if err := json.Unmarshal(fields[k], &v); err != nil || !money.MatchString(v) {
				t.Errorf("%s 应为 8 位小数字符串: %s", k, fields[k])
			}
		}
		for _, k := range []string{"schema_version", "bars_processed", "signals_count", "fills_count", "last_bar_open_time_ms"} {
			var v string
			if json.Unmarshal(fields[k], &v) == nil || !count.MatchString(strings.Trim(string(fields[k]), " ")) {
				t.Errorf("%s 应为整数: %s", k, fields[k])
			}
		}
		s := in.Result.Summary
		want := map[string]string{
			"final_equity": s.FinalEquity.String(), "total_fees": s.TotalFees.String(),
			"return_ratio": s.ReturnRatio.String(), "max_drawdown_ratio": s.MaxDrawdownRatio.String(),
		}
		if sma {
			if want["return_ratio"] != "-0.00000180" || want["final_equity"] != "999.99819940" {
				t.Fatalf("准备数据有误：SMA 运行应为负收益率")
			}
		}
		for k, w := range want {
			var v string
			if err := json.Unmarshal(fields[k], &v); err != nil || v != w {
				t.Errorf("%s 应等于账本的摘要值 %q: %s", k, w, fields[k])
			}
		}
		var stop string
		if json.Unmarshal(fields["stop_reason"], &stop); err != nil || stop != StopCompleted {
			t.Errorf("stop_reason 不符: %s", fields["stop_reason"])
		}
	}
}

// failure.json 只接受 *domain.Fault，并校验原因码在封闭清单内：不在清单内时报错，不替换成别的码。
func TestFailureJSON(t *testing.T) {
	if _, err := FailureJSON(nil, "backtest", "fixture", 4); err == nil {
		t.Fatalf("nil 错误应报错")
	}
	for _, bad := range []string{"", "arithmetic", "bar_overlap", "out_exists", "engine_failed"} {
		f := domain.NewFault(domain.FaultInternal, bad, "", "x")
		if _, err := FailureJSON(f, "backtest", "fixture", 4); err == nil {
			t.Errorf("清单外的原因码 %q 应报错", bad)
		}
	}
	// 类型层面的封闭：普通 error 不能直接传入（编译期由签名保证），这里钉住签名。
	f := domain.NewFault(domain.FaultInternal, domain.ReasonFixedPointOverflow, "1735689720000",
		"名义成交额 93156057571.68000000 超出 8 位定点范围（约 922 亿）（第 3 根，开盘 2025-01-01T00:02:00Z）")
	raw, err := FailureJSON(f, "backtest", "fixture", 4)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "schema_version": 1,
  "command": "backtest",
  "source": "fixture",
  "exit_code": 4,
  "location": "1735689720000",
  "reason": "fixed_point_overflow",
  "message": "名义成交额 93156057571.68000000 超出 8 位定点范围（约 922 亿）（第 3 根，开盘 2025-01-01T00:02:00Z）"
}
`
	if string(raw) != want {
		t.Fatalf("failure.json 不符:\n got %s\nwant %s", raw, want)
	}
	// engine_invariant 同样在清单内；stderr 与文件出自同一个错误值。
	f = domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "引擎不变量被破坏")
	raw, err = FailureJSON(f, "backtest", "", 4)
	if err != nil || !strings.Contains(string(raw), `"reason": "engine_invariant"`) || !strings.Contains(string(raw), `"source": ""`) {
		t.Errorf("engine_invariant 应可写: %v\n%s", err, raw)
	}
	var faultType = reflect.TypeOf(&domain.Fault{})
	sig := reflect.ValueOf(FailureJSON).Type()
	if sig.In(0) != faultType {
		t.Errorf("FailureJSON 的第一个参数应是 *domain.Fault，得到 %v", sig.In(0))
	}
}

// 三个 JSON 文件统一用两空格缩进、LF、末尾换行，不含 CR。
func TestEncodeJSONShape(t *testing.T) {
	in := goldenInput(t, false)
	files, last, err := in.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range append(files, last) {
		if strings.HasSuffix(f.Name, ".json") {
			if !bytes.HasSuffix(f.Data, []byte("}\n")) || bytes.Contains(f.Data, []byte("\r")) ||
				!bytes.Contains(f.Data, []byte("\n  \"")) || !bytes.HasPrefix(f.Data, []byte("{\n")) {
				t.Errorf("%s 的排版不符: %q", f.Name, f.Data[:40])
			}
		}
	}
}

// run.json 的结构：键序固定、两空格缩进、末尾换行；config 子对象随整份文件缩进，是一份合法的 settings.json；
// dataset 子对象的八个键逐键等于元数据；指纹等于传入的值。整文件的手写黄金期望只放在命令层
// （cmd/quay/backtest_s3_test.go），这里不放第二份。
func TestRunJSONStructure(t *testing.T) {
	in := goldenInput(t, false)
	files, _, err := in.Files()
	if err != nil {
		t.Fatal(err)
	}
	got := string(files[0].Data)
	if files[0].Name != "run.json" {
		t.Fatalf("第一个文件应是 run.json: %s", files[0].Name)
	}
	if want := "schema_version,app_version,run_mode,source,market,instrument,base_unit,quote_unit,bars_sha256," +
		"signals_sha256,config_sha256,dataset,config"; strings.Join(topKeys(got), ",") != want {
		t.Errorf("run.json 的键序不符: %v", topKeys(got))
	}
	if !strings.HasPrefix(got, "{\n  \"schema_version\": 1,\n  \"app_version\": \"v0.1.0\",\n") || !strings.HasSuffix(got, "  }\n}\n") {
		t.Errorf("run.json 应两空格缩进并以换行结束:\n%s", got)
	}
	var top struct {
		RunMode       string `json:"run_mode"`
		BarsSHA256    string `json:"bars_sha256"`
		SignalsSHA256 string `json:"signals_sha256"`
		ConfigSHA256  string `json:"config_sha256"`
		Dataset       struct {
			FromMS             int64  `json:"from_ms"`
			ToMS               int64  `json:"to_ms"`
			RowCount           int64  `json:"row_count"`
			MissingCount       int64  `json:"missing_count"`
			DuplicatesIgnored  int64  `json:"duplicates_ignored"`
			UnconfirmedSkipped int64  `json:"unconfirmed_skipped"`
			GapPolicy          string `json:"gap_policy"`
			TimeMode           string `json:"time_mode"`
		} `json:"dataset"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(files[0].Data, &top); err != nil {
		t.Fatal(err)
	}
	m := in.Meta
	if top.RunMode != RunModeReplay || top.BarsSHA256 != m.BarsSHA256 || top.SignalsSHA256 != in.SignalsSHA || top.ConfigSHA256 != in.ConfigSHA {
		t.Errorf("模式与三个指纹应等于传入的值: %+v", top)
	}
	if d := top.Dataset; d.FromMS != m.FromMS || d.ToMS != m.ToMS || d.RowCount != m.RowCount || d.MissingCount != m.MissingCount ||
		d.DuplicatesIgnored != m.DuplicatesIgnored || d.UnconfirmedSkipped != m.UnconfirmedSkipped ||
		d.GapPolicy != m.GapPolicy || d.TimeMode != m.TimeMode {
		t.Errorf("dataset 子对象应逐键等于元数据: %+v", d)
	}
	// .config 是一份合法的 settings.json，缩进随整份文件。
	if !strings.Contains(got, "\n  \"config\": {\n    \"mode\": \"signals\",") {
		t.Errorf("config 子对象应随整份文件缩进:\n%s", got)
	}
	cfg, err := engine.ParseConfig(top.Config)
	if err != nil || cfg.FeeBPS != 100 || cfg.InitialCash != fx("1000") {
		t.Errorf("run.json 的 config 应能被 ParseConfig 原样解析: %v", err)
	}

	// SMA 路径：有 strategy 子对象，没有信号文件时 signals_sha256 为空串。
	in = goldenInput(t, true)
	in.SignalsSHA = ""
	files, _, err = in.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"signals_sha256": ""`, `"strategy": {`, `"id": "sma-target-v1"`, `"period": 2`,
		`"fee_bps": 10`} {
		if !strings.Contains(string(files[0].Data), w) {
			t.Errorf("SMA 路径的 run.json 应含 %s: %s", w, files[0].Data)
		}
	}
}

// Files 的发布顺序恰为固定的七个名字：成功有 report.html、没有 failure.json，失败相反。
func TestFilesNames(t *testing.T) {
	in := goldenInput(t, false)
	files, last, err := in.Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != strings.Join(SuccessFiles[:6], ",") || last.Name != SummaryName {
		t.Fatalf("成功运行的文件序列不符: %v + %s", names, last.Name)
	}
	// 失败运行：出错前已判定的信号行照常写出，未判定的不写，signals_count 等于写出的行数。
	in.Failure = domain.NewFault(domain.FaultInternal, domain.ReasonFixedPointOverflow, "1735689720000", "溢出")
	in.StopReason = StopInternalError
	in.Result.Signals = append(in.Result.Signals, domain.Signal{Source: "fixture", ID: "later"})
	in.Result.Signals[1].Result = ""
	files, last, err = in.Files()
	if err != nil {
		t.Fatal(err)
	}
	names = names[:0]
	for _, f := range files {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != strings.Join(FailureFiles[:6], ",") {
		t.Fatalf("失败运行的文件序列不符: %v", names)
	}
	if !strings.Contains(string(files[1].Data), "buy-1,") || strings.Contains(string(files[1].Data), "sell-1,") ||
		strings.Contains(string(files[1].Data), "later") {
		t.Errorf("失败运行只写出已判定的信号行: %s", files[1].Data)
	}
	if !strings.Contains(string(last.Data), `"signals_count": 1`) || !strings.Contains(string(last.Data), `"status": "failed"`) ||
		!strings.Contains(string(last.Data), `"stop_reason": "internal_error"`) {
		t.Errorf("失败版摘要不符: %s", last.Data)
	}
	if !strings.Contains(string(files[5].Data), `"reason": "fixed_point_overflow"`) {
		t.Errorf("失败运行应写 failure.json: %s", files[5].Data)
	}
	for _, f := range files {
		if f.Name == "report.html" {
			t.Errorf("失败运行不写 report.html")
		}
	}
}

// topKeys 按缩进两格的键列出 run.json 的顶层键序。
func topKeys(text string) []string {
	var keys []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, `  "`) {
			keys = append(keys, strings.SplitN(strings.TrimPrefix(line, `  "`), `"`, 2)[0])
		}
	}
	return keys
}
