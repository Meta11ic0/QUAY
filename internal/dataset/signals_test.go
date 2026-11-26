package dataset

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
)

const sigHeader = "source,id,market,instrument,event_time_ms,available_at_ms,target_base\n"

// sigAt 返回黄金样本第 minute 分钟的毫秒时刻。
func sigAt(minute int) int64 { return 1735689600000 + int64(minute)*60000 }

func sigLine(source, id string, event, avail int64, target string) string {
	return source + "," + id + ",fixture-spot,BTC-USDT," +
		strconv.FormatInt(event, 10) + "," + strconv.FormatInt(avail, 10) + "," + target + "\n"
}

func faultOf(t *testing.T, err error) *domain.Fault {
	t.Helper()
	var f *domain.Fault
	if !errors.As(err, &f) {
		t.Fatalf("应报 *domain.Fault，得到 %T %v", err, err)
	}
	return f
}

func TestLoadSignalsGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "signals.csv"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := LoadSignals(raw, SampleMetadata())
	if err != nil {
		t.Fatalf("黄金信号文件应可加载: %v", err)
	}
	if len(set.Rows) != 2 {
		t.Fatalf("应有 2 条信号: %d", len(set.Rows))
	}
	want := []struct {
		id, target string
		avail      int64
	}{
		{"buy-1", "1.00000000", sigAt(1)},
		{"sell-1", "0.00000000", sigAt(3)},
	}
	for i, w := range want {
		r := set.Rows[i]
		if r.Source != "fixture" || r.ID != w.id || r.Target.String() != w.target ||
			r.AvailableAtMS != w.avail || r.EventTimeMS != w.avail || r.Result != "" || r.Reason != "" {
			t.Errorf("第 %d 条信号不符: %+v", i, r)
		}
	}
	if set.Fingerprint != SHA256Hex(raw) || len(set.Fingerprint) != 64 {
		t.Errorf("指纹不符: %s", set.Fingerprint)
	}
}

func TestLoadSignalsHeaderOnly(t *testing.T) {
	set, err := LoadSignals([]byte(sigHeader), SampleMetadata())
	if err != nil || set == nil || len(set.Rows) != 0 {
		t.Fatalf("仅含表头的文件应合法且为零信号: %v %+v", err, set)
	}
}

func TestLoadSignalsContractErrors(t *testing.T) {
	meta := SampleMetadata()
	good := sigLine("fixture", "a", sigAt(1), sigAt(1), "1")
	cases := []struct {
		desc string
		raw  string
		loc  string // 期望的 Location；文件级问题无行号时为空且用 fileLevel 标记
		msg  string
	}{
		{"零字节文件", "", "", "文件为空"},
		{"含 BOM", "\xef\xbb\xbf" + sigHeader, "", "BOM"},
		{"CRLF 行尾", strings.Replace(sigHeader+good, "\n", "\r\n", -1), "", "CR"},
		{"表头字段名不符", strings.Replace(sigHeader, "target_base", "target", 1) + good, "1", "表头第 7 列"},
		{"表头少一列", "source,id,market,instrument,event_time_ms,available_at_ms\n" + good, "1", "表头须为 7 个字段"},
		{"数据行少一列", sigHeader + "fixture,a,fixture-spot,BTC-USDT,1,1\n", "2", "须为 7 个字段"},
		{"数据行多一列", sigHeader + strings.TrimSuffix(good, "\n") + ",x\n", "2", "须为 7 个字段"},
		{"中间空行", sigHeader + good + "\n" + good, "3", "须为 7 个字段"},
		{"source 含非法字符", sigHeader + sigLine("a b", "x", 1, 1, "1"), "2", "source"},
		{"source 为空", sigHeader + sigLine("", "x", 1, 1, "1"), "2", "source"},
		{"source 超过 64 字符", sigHeader + sigLine(strings.Repeat("a", 65), "x", 1, 1, "1"), "2", "source"},
		{"source 带引号", sigHeader + "\"fixture\",a,fixture-spot,BTC-USDT,1,1,1\n", "2", "source"},
		{"id 含非法字符", sigHeader + sigLine("fixture", "a/b", 1, 1, "1"), "2", "id"},
		{"market 与数据集不符", sigHeader + "fixture,a,SPOT,BTC-USDT,1,1,1\n", "2", "market 须为 \"fixture-spot\""},
		{"instrument 与数据集不符", sigHeader + "fixture,a,fixture-spot,ETH-USDT,1,1,1\n", "2", "instrument 须为 \"BTC-USDT\""},
		{"available 早于 event", sigHeader + sigLine("fixture", "a", 2, 1, "1"), "2", "早于 event_time_ms"},
		{"event 带正号", sigHeader + "fixture,a,fixture-spot,BTC-USDT,+1,1,1\n", "2", "非数字"},
		{"event 带前导零", sigHeader + "fixture,a,fixture-spot,BTC-USDT,01,1,1\n", "2", "前导零"},
		{"target 超过 8 位小数", sigHeader + sigLine("fixture", "a", 1, 1, "1.000000001"), "2", "小数超过"},
		{"target 带正号", sigHeader + sigLine("fixture", "a", 1, 1, "+1"), "2", "非数字"},
		{"target 缺少整数部分", sigHeader + sigLine("fixture", "a", 1, 1, ".5"), "2", "缺少整数部分"},
		{"target 为空", sigHeader + "fixture,a,fixture-spot,BTC-USDT,1,1,\n", "2", "缺少整数部分"},
	}
	for _, c := range cases {
		_, err := LoadSignals([]byte(c.raw), meta)
		if err == nil {
			t.Errorf("%s: 意外通过", c.desc)
			continue
		}
		if domain.ExitCodeOf(err) != 2 {
			t.Errorf("%s: 应为输入错误退 2，得到 %d", c.desc, domain.ExitCodeOf(err))
		}
		if !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: 错误 %q 不含 %q", c.desc, err.Error(), c.msg)
		}
		var f *domain.Fault
		if c.loc != "" {
			if !errors.As(err, &f) || f.Location != c.loc {
				t.Errorf("%s: location 应为 %q，得到 %v", c.desc, c.loc, err)
			}
		}
	}
}

func TestLoadSignalsSortAndDedupe(t *testing.T) {
	meta := SampleMetadata()
	raw := sigHeader +
		sigLine("c", "1", sigAt(3), sigAt(3), "0.5") + // 磁盘第 2 行
		sigLine("a", "1", sigAt(1), sigAt(1), "1") + // 第 3 行
		sigLine("b", "1", sigAt(1), sigAt(1), "1") + // 第 4 行
		sigLine("a", "1", sigAt(1), sigAt(1), "1.0") + // 第 5 行：文本不同、值相同
		sigLine("d", "1", sigAt(2), sigAt(2), "1") // 第 6 行
	set, err := LoadSignals([]byte(raw), meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Rows) != 5 {
		t.Fatalf("每条输入应恰有一行: %d", len(set.Rows))
	}
	want := []struct {
		source, result string
		avail          int64
	}{
		{"a", "", sigAt(1)},
		{"a", domain.ResultDuplicate, sigAt(1)},
		{"b", "", sigAt(1)},
		{"d", "", sigAt(2)},
		{"c", "", sigAt(3)},
	}
	for i, w := range want {
		r := set.Rows[i]
		if r.Source != w.source || r.Result != w.result || r.AvailableAtMS != w.avail {
			t.Errorf("第 %d 行不符: %+v，want %s/%s", i, r, w.source, w.result)
		}
	}
	// 同刻信号按 source 的 ASCII 字节序：大写在小写之前。两者是不同的键，都不算重复。
	set, err = LoadSignals([]byte(sigHeader+sigLine("a", "x", sigAt(1), sigAt(1), "1")+sigLine("A", "x", sigAt(1), sigAt(1), "1")), meta)
	if err != nil {
		t.Fatal(err)
	}
	if set.Rows[0].Source != "A" || set.Rows[1].Source != "a" || set.Rows[0].Result != "" || set.Rows[1].Result != "" {
		t.Fatalf("ASCII 序不符或被误判为重复: %+v", set.Rows)
	}
	// 同键不同值：整次退出 2，并给出两行行号。
	_, err = LoadSignals([]byte(sigHeader+sigLine("a", "1", sigAt(1), sigAt(1), "1")+sigLine("a", "1", sigAt(1), sigAt(1), "2")), meta)
	f := faultOf(t, err)
	if f.Location != "3" || !strings.Contains(f.Message, "第 2 行与第 3 行冲突") {
		t.Fatalf("冲突键应报两行行号: %+v", f)
	}
}

func TestLoadSignalsWindow(t *testing.T) {
	meta := SampleMetadata() // [00:00, 00:05]
	cases := []struct {
		desc   string
		avail  int64
		result string
	}{
		{"恰等于区间起点", sigAt(0), ""},
		{"恰等于区间终点", sigAt(5), ""},
		{"早于区间起点", sigAt(0) - 1, domain.ResultOutsideWindow},
		{"晚于区间终点", sigAt(5) + 60000, domain.ResultOutsideWindow},
	}
	for _, c := range cases {
		set, err := LoadSignals([]byte(sigHeader+sigLine("t", "s", c.avail, c.avail, "1")), meta)
		if err != nil {
			t.Fatalf("%s: %v", c.desc, err)
		}
		if set.Rows[0].Result != c.result {
			t.Errorf("%s: result=%q，want %q", c.desc, set.Rows[0].Result, c.result)
		}
	}
	// 判定优先级：重复且区间外，记 duplicate。
	outside := sigLine("t", "s", sigAt(9), sigAt(9), "1")
	set, err := LoadSignals([]byte(sigHeader+outside+outside), meta)
	if err != nil {
		t.Fatal(err)
	}
	if set.Rows[0].Result != domain.ResultOutsideWindow || set.Rows[1].Result != domain.ResultDuplicate {
		t.Fatalf("优先级不符: %+v", set.Rows)
	}
	// 负目标能够正常读出，由引擎在之后拒绝。
	set, err = LoadSignals([]byte(sigHeader+sigLine("t", "s", sigAt(1), sigAt(1), "-1")), meta)
	if err != nil || set.Rows[0].Target.String() != "-1.00000000" || set.Rows[0].Result != "" {
		t.Fatalf("负目标应可读出: %v %+v", err, set)
	}
}

func TestLoadSignalsRequiresHistoricalMode(t *testing.T) {
	meta := SampleMetadata()
	meta.TimeMode = TimeModeRecorded
	_, err := LoadSignals([]byte(sigHeader), meta)
	f := faultOf(t, err)
	if f.Location != "" || !strings.Contains(f.Message, "数据集 time_mode 须为 historical-close，得到 recorded-receive") {
		t.Fatalf("time_mode 不匹配应报输入错误: %+v", f)
	}
	if domain.ExitCodeOf(err) != 2 {
		t.Fatal("应退出 2")
	}
}

// 排序的第二、第三键：同一可用时刻下 source 与 id 各按 ASCII 字节序。
func TestLoadSignalsSortsByIDWithinSource(t *testing.T) {
	meta := SampleMetadata()
	raw := sigHeader +
		sigLine("b", "x", sigAt(1), sigAt(1), "1") + // 第 2 行
		sigLine("a", "z", sigAt(1), sigAt(1), "1") + // 第 3 行
		sigLine("a", "A", sigAt(1), sigAt(1), "1") // 第 4 行
	set, err := LoadSignals([]byte(raw), meta)
	if err != nil {
		t.Fatal(err)
	}
	var got [][2]string
	for _, r := range set.Rows {
		got = append(got, [2]string{r.Source, r.ID})
	}
	want := [][2]string{{"a", "A"}, {"a", "z"}, {"b", "x"}}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("排序不符: got %v want %v", got, want)
		}
	}
}

// 判定优先级：区间检查先于目标校验，区间外的负目标记 outside_window。
func TestLoadSignalsOutsideBeforeTargetValidation(t *testing.T) {
	set, err := LoadSignals([]byte(sigHeader+sigLine("t", "s", sigAt(9), sigAt(9), "-1")), SampleMetadata())
	if err != nil {
		t.Fatal(err)
	}
	if set.Rows[0].Result != domain.ResultOutsideWindow {
		t.Fatalf("区间外的负目标应记 outside_window: %+v", set.Rows[0])
	}
}
