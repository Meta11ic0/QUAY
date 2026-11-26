package domain

import (
	"reflect"
	"strings"
	"testing"
)

// failure.json 只接受 *domain.Fault，并校验原因码在封闭清单内：不在清单内时报错，不替换成别的码。
func TestFailureJSON(t *testing.T) {
	if _, err := FailureJSON(nil, "backtest", "fixture", 4); err == nil {
		t.Fatalf("nil 错误应报错")
	}
	for _, bad := range []string{"", "arithmetic", "bar_overlap", "out_exists", "engine_failed"} {
		f := NewFault(FaultInternal, bad, "", "x")
		if _, err := FailureJSON(f, "backtest", "fixture", 4); err == nil {
			t.Errorf("清单外的原因码 %q 应报错", bad)
		}
	}
	// 类型层面的封闭：普通 error 不能直接传入（编译期由签名保证），这里钉住签名。
	f := NewFault(FaultInternal, ReasonFixedPointOverflow, "1735689720000",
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
	f = NewFault(FaultInternal, ReasonEngineInvariant, "", "引擎不变量被破坏")
	raw, err = FailureJSON(f, "backtest", "", 4)
	if err != nil || !strings.Contains(string(raw), `"reason": "engine_invariant"`) || !strings.Contains(string(raw), `"source": ""`) {
		t.Errorf("engine_invariant 应可写: %v\n%s", err, raw)
	}
	var faultType = reflect.TypeOf(&Fault{})
	sig := reflect.ValueOf(FailureJSON).Type()
	if sig.In(0) != faultType {
		t.Errorf("FailureJSON 的第一个参数应是 *domain.Fault，得到 %v", sig.In(0))
	}
}

// EncodeJSON 的排版：两空格缩进、LF、末尾换行；不能编码的值如实报错。
func TestEncodeJSONShape(t *testing.T) {
	raw, err := EncodeJSON(struct {
		A int    `json:"a"`
		B string `json:"b"`
	}{A: 1, B: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\n  \"a\": 1,\n  \"b\": \"x\"\n}\n"; string(raw) != want {
		t.Errorf("排版不符:\n got %q\nwant %q", raw, want)
	}
	if _, err := EncodeJSON(make(chan int)); err == nil {
		t.Errorf("不能编码的值应报错")
	}
}
