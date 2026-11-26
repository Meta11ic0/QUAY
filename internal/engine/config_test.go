package engine

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
)

const signalsSettingsPath = "../../testdata/golden/signals-settings.json"
const smaSettingsPath = "../../testdata/golden/sma-settings.json"

func readGolden(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return raw
}

// obj 把 JSON 文本解成 map，便于逐字段改写。
func obj(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func marshal(t *testing.T, m map[string]any) []byte {
	t.Helper()
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParseConfigGolden(t *testing.T) {
	sc, err := ParseConfig(readGolden(t, signalsSettingsPath))
	if err != nil {
		t.Fatalf("signals-settings.json: %v", err)
	}
	want := Config{
		Mode: ModeSignals, InitialCash: domain.MustFixed("1000.00000000"),
		MaxPosition: domain.MustFixed("1.00000000"), QtyStep: domain.MustFixed("0.00000001"),
		PriceStep: domain.MustFixed("0.01000000"), MinOrder: domain.MustFixed("0.00000001"),
		FeeBPS: 100, SlippageBPS: 100, LatencyMS: 0,
	}
	if *sc != want {
		t.Fatalf("signals 配置不符:\n got %+v\nwant %+v", *sc, want)
	}
	mc, err := ParseConfig(readGolden(t, smaSettingsPath))
	if err != nil {
		t.Fatalf("sma-settings.json: %v", err)
	}
	if mc.Mode != ModeStrategy || mc.StrategyID != "sma-target-v1" || mc.Strategy == nil {
		t.Fatalf("sma 配置不符: %+v", mc)
	}
	if mc.FeeBPS != 10 || mc.SlippageBPS != 5 || mc.MaxPosition.String() != "0.01000000" {
		t.Fatalf("sma 配置字段不符: %+v", mc)
	}
}

func TestParseConfigDecodeErrors(t *testing.T) {
	base := string(readGolden(t, smaSettingsPath))
	cases := []struct {
		desc string
		raw  string
		loc  string
		msg  string
	}{
		// 设计书第 4 节明文的五类。
		{"重复两个 fee_bps", `{"mode":"signals","initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0,"fee_bps":2}`,
			"fee_bps", "重复的键"},
		{"嵌套参数重名", `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":2,"period":3,"long_target_base":"0.01"}},"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`,
			"strategy.params.period", "重复的键"},
		{"遗漏必填", `{"mode":"signals","initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","slippage_bps":1,"latency_ms":0}`,
			"", "缺少必填字段 fee_bps"},
		{"尾随第二个 JSON 对象", base + ` {"mode":"signals"}`, "", "尾随多余的 JSON 内容"},
		{"未知字段", `{"mode":"signals","extra":1,"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`,
			"extra", "未知字段 extra"},
		// 第二轮并入的陷阱。
		{"键名大小写变体", `{"mode":"signals","Fee_Bps":1,"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","slippage_bps":1,"latency_ms":0}`,
			"Fee_Bps", "未知字段 Fee_Bps"},
		{"尾随垃圾", base + ` garbage`, "", "尾随多余的 JSON 内容"},
		{"顶层 null", `null`, "", "不允许 null"},
		{"字段为 null", `{"mode":"signals","fee_bps":null,"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","slippage_bps":1,"latency_ms":0}`,
			"fee_bps", "不允许 null"},
		{"嵌套 null", `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":null,"long_target_base":"0.01"}},"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`,
			"strategy.params.period", "不允许 null"},
		{"空输入", ``, "", "不是合法的 JSON"},
		{"fee_bps 带指数", `{"mode":"signals","initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1e1,"slippage_bps":1,"latency_ms":0}`,
			"fee_bps", "须为整数"},
		{"非对象", `[1,2]`, "", "配置须为 JSON 对象"},
		{"嵌套层未知字段", `{"mode":"strategy","strategy":{"id":"sma-target-v1","params":{"period":2,"long_target_base":"0.01"},"extra":1},"initial_cash":"1","max_position_base":"1","qty_step_base":"0.00000001","price_step_quote":"0.01","min_order_base":"0.00000001","fee_bps":1,"slippage_bps":1,"latency_ms":0}`,
			"strategy.extra", "未知字段 extra"},
	}
	for _, c := range cases {
		_, err := ParseConfig([]byte(c.raw))
		var f *domain.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: 应报 *domain.Fault，得到 %T %v", c.desc, err, err)
			continue
		}
		if f.Kind != domain.FaultInput || domain.ExitCodeOf(err) != 2 {
			t.Errorf("%s: 应为输入错误退 2，得到 kind=%d", c.desc, f.Kind)
		}
		if f.Location != c.loc {
			t.Errorf("%s: location=%q，want %q（%v）", c.desc, f.Location, c.loc, err)
		}
		if !contains(f.Message, c.msg) {
			t.Errorf("%s: message=%q，应含 %q", c.desc, f.Message, c.msg)
		}
	}
}

func TestParseConfigModeCombinations(t *testing.T) {
	sig := obj(t, string(readGolden(t, signalsSettingsPath)))
	sma := obj(t, string(readGolden(t, smaSettingsPath)))

	// strategy 模式缺 strategy。
	m := obj(t, string(marshal(t, sma)))
	delete(m, "strategy")
	if _, err := ParseConfig(marshal(t, m)); !isInput(err, "缺少必填字段 strategy") {
		t.Errorf("strategy 模式缺 strategy: %v", err)
	}
	// signals 模式出现 strategy。
	m = obj(t, string(marshal(t, sig)))
	m["strategy"] = sma["strategy"]
	if _, err := ParseConfig(marshal(t, m)); !isInput(err, "不得出现 strategy") {
		t.Errorf("signals 模式出现 strategy: %v", err)
	}
	// 非法 mode。
	m = obj(t, string(marshal(t, sig)))
	m["mode"] = "both"
	if _, err := ParseConfig(marshal(t, m)); !isInput(err, "须为 strategy 或 signals") {
		t.Errorf("非法 mode: %v", err)
	}
	// 缺 mode。
	m = obj(t, string(marshal(t, sig)))
	delete(m, "mode")
	if _, err := ParseConfig(marshal(t, m)); !isInput(err, "缺少必填字段 mode") {
		t.Errorf("缺 mode: %v", err)
	}
	// strategy 对象形状。
	// 嵌套字段的定位写点路径，消息只写末级键名，不重复路径。
	for _, c := range []struct{ desc, strat, loc, msg string }{
		{"缺 id", `{"params":{"period":2,"long_target_base":"0.01"}}`, "strategy.id", "缺少必填字段 id"},
		{"缺 params", `{"id":"sma-target-v1"}`, "strategy.params", "缺少必填字段 params"},
		{"params 非对象", `{"id":"sma-target-v1","params":2}`, "strategy.params", "须为 JSON 对象"},
		{"未知策略 ID", `{"id":"nope","params":{}}`, "strategy.id", "未知策略 \"nope\"，已注册的策略: sma-target-v1"},
		// params 内的未知键与 strategy 下直接出现的未知键定位不同。
		{"params 内未知键", `{"id":"sma-target-v1","params":{"period":2,"extra":1,"long_target_base":"0.01"}}`, "strategy.params.extra", "未知字段 extra"},
		{"params 内 period 越界", `{"id":"sma-target-v1","params":{"period":1,"long_target_base":"0.01"}}`, "strategy.params.period", "须为 2–1000 的整数，得到 1"},
		{"strategy 下未知键", `{"id":"sma-target-v1","extra":1,"params":{"period":2,"long_target_base":"0.01"}}`, "strategy.extra", "未知字段 extra"},
	} {
		m = obj(t, string(marshal(t, sma)))
		var st map[string]any
		if err := json.Unmarshal([]byte(c.strat), &st); err != nil {
			t.Fatal(err)
		}
		m["strategy"] = st
		_, err := ParseConfig(marshal(t, m))
		var f *domain.Fault
		if !errors.As(err, &f) || f.Kind != domain.FaultInput || f.Location != c.loc || !contains(f.Message, c.msg) {
			t.Errorf("%s: 得到 %v（want 定位 %s、消息含 %q）", c.desc, err, c.loc, c.msg)
			continue
		}
		if contains(f.Message, c.loc) {
			t.Errorf("%s: 消息不应重复定位路径: %q", c.desc, f.Message)
		}
	}
}

func TestParseConfigFieldRules(t *testing.T) {
	base := string(readGolden(t, signalsSettingsPath))
	set := func(m map[string]any, k string, v any) map[string]any {
		m[k] = v
		return m
	}
	bad := []struct {
		desc string
		mut  func(m map[string]any)
		loc  string
	}{
		{"initial_cash 为零", func(m map[string]any) { set(m, "initial_cash", "0.00000000") }, "initial_cash"},
		{"initial_cash 为负", func(m map[string]any) { set(m, "initial_cash", "-1") }, "initial_cash"},
		{"initial_cash 非法文本", func(m map[string]any) { set(m, "initial_cash", "1e3") }, "initial_cash"},
		{"initial_cash 为数字而非字符串", func(m map[string]any) { set(m, "initial_cash", 1000) }, "initial_cash"},
		{"qty_step_base 为零", func(m map[string]any) { set(m, "qty_step_base", "0") }, "qty_step_base"},
		{"price_step_quote 为零", func(m map[string]any) { set(m, "price_step_quote", "0") }, "price_step_quote"},
		{"min_order_base 为零", func(m map[string]any) { set(m, "min_order_base", "0") }, "min_order_base"},
		{"max_position 小于 min_order", func(m map[string]any) {
			set(m, "max_position_base", "0.00000001")
			set(m, "min_order_base", "0.00000002")
		}, "max_position_base"},
		{"max_position 不是步进倍数", func(m map[string]any) { set(m, "qty_step_base", "0.01"); set(m, "max_position_base", "1.015") }, "max_position_base"},
		{"min_order 不是步进倍数", func(m map[string]any) { set(m, "qty_step_base", "0.01"); set(m, "min_order_base", "0.015") }, "min_order_base"},
		{"fee_bps 超上限", func(m map[string]any) { set(m, "fee_bps", 1001) }, "fee_bps"},
		{"fee_bps 为负", func(m map[string]any) { set(m, "fee_bps", -1) }, "fee_bps"},
		{"fee_bps 带小数", func(m map[string]any) { set(m, "fee_bps", 10.5) }, "fee_bps"},
		{"fee_bps 为字符串", func(m map[string]any) { set(m, "fee_bps", "10") }, "fee_bps"},
		{"slippage_bps 超上限", func(m map[string]any) { set(m, "slippage_bps", 1001) }, "slippage_bps"},
		{"latency_ms 超上限", func(m map[string]any) { set(m, "latency_ms", 600001) }, "latency_ms"},
		{"latency_ms 为负", func(m map[string]any) { set(m, "latency_ms", -1) }, "latency_ms"},
	}
	for _, c := range bad {
		m := obj(t, base)
		c.mut(m)
		_, err := ParseConfig(marshal(t, m))
		var f *domain.Fault
		if !errors.As(err, &f) || f.Kind != domain.FaultInput || f.Location != c.loc {
			t.Errorf("%s: 得到 %v", c.desc, err)
			continue
		}
		// 定位已由 Location 承载，消息里不应再重复这个字段名。
		if contains(f.Message, c.loc) {
			t.Errorf("%s: 消息不应重复字段名: %q", c.desc, f.Message)
		}
	}
	// 边界上的合法值：0、1、上限。
	good := []struct {
		desc string
		mut  func(m map[string]any)
	}{
		{"三个基点字段与延迟取 0", func(m map[string]any) { set(m, "fee_bps", 0); set(m, "slippage_bps", 0); set(m, "latency_ms", 0) }},
		{"基点取上限 1000、延迟取上限 600000", func(m map[string]any) {
			set(m, "fee_bps", 1000)
			set(m, "slippage_bps", 1000)
			set(m, "latency_ms", 600000)
		}},
		{"基点取 1", func(m map[string]any) { set(m, "fee_bps", 1); set(m, "slippage_bps", 1) }},
		{"整股步进", func(m map[string]any) {
			set(m, "qty_step_base", "1")
			set(m, "max_position_base", "1")
			set(m, "min_order_base", "1")
		}},
	}
	for _, c := range good {
		m := obj(t, base)
		c.mut(m)
		if _, err := ParseConfig(marshal(t, m)); err != nil {
			t.Errorf("%s: 意外报错 %v", c.desc, err)
		}
	}
	// JSON 文件里的 CRLF 是合法空白。
	crlf := []byte("{\r\n\"mode\": \"signals\",\r\n\"initial_cash\": \"1\",\r\n\"max_position_base\": \"1\",\r\n\"qty_step_base\": \"0.00000001\",\r\n\"price_step_quote\": \"0.01\",\r\n\"min_order_base\": \"0.00000001\",\r\n\"fee_bps\": 1,\r\n\"slippage_bps\": 1,\r\n\"latency_ms\": 0\r\n}\r\n")
	if _, err := ParseConfig(crlf); err != nil {
		t.Errorf("CRLF 的配置应合法: %v", err)
	}
}

func isInput(err error, sub string) bool {
	var f *domain.Fault
	return errors.As(err, &f) && f.Kind == domain.FaultInput && contains(err.Error(), sub)
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// long_target_base 不得小于 min_order_base：由策略自己判断，配置层只负责传入已校验的值。
func TestParseConfigMinOrderConstraint(t *testing.T) {
	base := string(readGolden(t, smaSettingsPath))
	const minField = `"min_order_base": "0.00000001"`
	if !contains(base, minField) {
		t.Fatal("黄金 SMA 配置里找不到 min_order_base")
	}
	fault := func(err error) *domain.Fault {
		t.Helper()
		var f *domain.Fault
		if !errors.As(err, &f) {
			t.Fatalf("应报 *domain.Fault，得到 %T %v", err, err)
		}
		return f
	}
	const maxField = `"max_position_base": "0.01000000"`
	if !contains(base, maxField) {
		t.Fatal("黄金 SMA 配置里找不到 max_position_base")
	}
	// 调大最小下单量并把上限一并抬到不小于它（否则先撞上配置层的「上限不小于最小下单量」）：
	// 报错落在策略参数上，消息含两个值。
	raised := strings.Replace(strings.Replace(base, minField, `"min_order_base": "0.02000000"`, 1),
		maxField, `"max_position_base": "0.05000000"`, 1)
	_, err := ParseConfig([]byte(raised))
	f := fault(err)
	if f.Kind != domain.FaultInput || f.Location != "strategy.params.long_target_base" ||
		!contains(f.Message, "不得小于 min_order_base (0.02000000)") || !contains(f.Message, "得到 0.01000000") {
		t.Fatalf("目标小于最小下单量应报输入错误: %v", err)
	}
	// 等于最小下单量放行；调小后同一组参数通过，确认检查用的是这个字段。
	for _, min := range []string{`"0.01000000"`, `"0.00000002"`} {
		cfg, err := ParseConfig([]byte(strings.Replace(base, minField, `"min_order_base": `+min, 1)))
		if err != nil || cfg.Strategy == nil {
			t.Errorf("min_order_base 为 %s 时应通过: %v", min, err)
		}
	}
	// min_order_base 大于 max_position_base 时，先报配置层已有的那条。
	both := strings.Replace(strings.Replace(base, minField, `"min_order_base": "0.02000000"`, 1),
		`"max_position_base": "0.01000000"`, `"max_position_base": "0.01500000"`, 1)
	_, err = ParseConfig([]byte(both))
	f = fault(err)
	if f.Location != "max_position_base" || !contains(f.Message, "须不小于 min_order_base") {
		t.Fatalf("min_order_base 大于 max_position_base 时应先报配置层的规则: %v", err)
	}
	// signals 模式没有策略参数，不受影响。
	sig := string(readGolden(t, signalsSettingsPath))
	if cfg, err := ParseConfig([]byte(strings.Replace(sig, minField, `"min_order_base": "0.50000000"`, 1))); err != nil || cfg.Mode != ModeSignals {
		t.Fatalf("signals 模式不应受该约束影响: %v", err)
	}
}
