package okx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	"example.com/quay/internal/domain"
)

const (
	defaultURL = "https://openapi.okx.com/api/v5/market/history-candles"
	ts0        = int64(1735689600000)
)

func fixed(t *testing.T, s string) domain.Fixed {
	t.Helper()
	v, err := domain.ParseFixed(s)
	if err != nil {
		t.Fatalf("准备数据有误，%s 不是合法的定点数: %v", s, err)
	}
	return v
}

// rowLit 生成一行的 JSON 字面量，九个字段都是字符串；传空串的字段沿用默认值。
func rowLit(cols ...string) string {
	def := []string{"1735689600000", "100.00000000", "101.00000000", "99.00000000", "100.50000000", "10.12345678",
		"83668.097843043", "83668.097843043", "1"}
	for i, c := range cols {
		if c == "<empty>" {
			def[i] = ""
		} else if c != "" {
			def[i] = c
		}
	}
	parts := make([]string, len(def))
	for i, c := range def {
		parts[i] = fmt.Sprintf("%q", c)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func pageBody(rows ...string) []byte {
	return []byte(`{"code":"0","msg":"","data":[` + strings.Join(rows, ",") + `]}`)
}

// 基址省略时是默认端点；带或不带尾斜杠拼出的地址相同，没有双斜杠；查询参数恰为四个，顺序固定。
func TestRequestURL(t *testing.T) {
	want := defaultURL + "?instId=BTC-USDT&bar=1m&limit=300&after=1735689900000"
	for _, raw := range []string{"https://openapi.okx.com", "https://openapi.okx.com/", "HTTPS://openapi.okx.com"} {
		u, fault := ParseBaseURL(raw)
		if fault != nil {
			t.Fatalf("%s 应合法: %v", raw, fault)
		}
		if got := RequestURL(u, 1735689900000, 300); got != want {
			t.Errorf("地址不符:\n got %s\nwant %s", got, want)
		}
	}
	u, _ := ParseBaseURL("https://okx.example.test:8443/")
	if got, want := RequestURL(u, 5, 100), "https://okx.example.test:8443"+"/api/v5/market/history-candles?instId=BTC-USDT&bar=1m&limit=100&after=5"; got != want {
		t.Errorf("带端口的地址不符:\n got %s\nwant %s", got, want)
	}
	if DefaultBaseURL != "https://openapi.okx.com" || Instrument != "BTC-USDT" || Market != "SPOT" || BaseUnit != "BTC" || QuoteUnit != "USDT" {
		t.Errorf("来源标识不符")
	}
}

// --base-url 的用法矩阵：okx 只收 HTTPS；不得带用户信息、路径、查询、片段；主机不可空；
// 端口不写或是 1 至 65535 的十进制数（不带前导零）。拒绝时的消息给出修正后的值，不回显用户信息。
// 这些形态 url.Parse 大多会放过，所以要自己判。
// correctedRe 抓住用法消息里给出的修正值。
var correctedRe = regexp.MustCompile(`请改为 (https://[^；"]+)`)

// rejectURL 是回显的最后一道门：主机段里有空格、@、路径或别的字符时，不管调用方怎么传，都不回显。
// 这个用例测的是函数自身的出口自检：现在的调用方都先校验过主机，经公开入口只能测到空主机那一种退化情形，
// 所以这里直接调用。它只用于守住这道门，不用于任何等价登记（U16 是否被杀死以公开入口的两行为准）。
func TestRejectURLKeepsHostGate(t *testing.T) {
	for _, echo := range []string{"https://u:s3cret@host", "https://ho st", "https://host/x", "https://host?x=1", "https://", "https://host\x1b[2J", "host", ""} {
		fault := rejectURL(echo, 42, "端口须在 1 至 65535 之间")
		want := "--base-url 无效（值为 42 个字符，不回显）：端口须在 1 至 65535 之间"
		if fault == nil || fault.Message != want {
			t.Errorf("回显 %q 不该出现: 得到 %v", echo, fault)
		}
	}
	// 主机段只由字母、数字、点、连字符、下划线、冒号与方括号组成时照常回显。
	fault := rejectURL("https://127.0.0.1:8443", 21, "端口须在 1 至 65535 之间")
	if fault == nil || fault.Message != `--base-url "https://127.0.0.1:8443" 无效：端口须在 1 至 65535 之间` {
		t.Errorf("合法的主机段应回显: %v", fault)
	}
}

func TestNumericPortWithAtSignInPath(t *testing.T) {
	_, fault := ParseBaseURL("https://localhost:443/v1/k@example")
	if fault == nil || !strings.Contains(fault.Message, "不得带路径") ||
		!strings.Contains(fault.Message, "请改为 https://localhost:443") {
		t.Fatalf("数字端口之后是路径，应保留合法端口: %v", fault)
	}
}

func TestParseBaseURLRejects(t *testing.T) {
	cases := []struct{ raw, wantMsg string }{
		{"openapi.okx.com", `须以 https:// 开头`},
		{"http://openapi.okx.com", `--source okx 要求 https，请改为 https://openapi.okx.com`},
		{"HTTP://openapi.okx.com", `--source okx 要求 https`},
		{"ftp://openapi.okx.com", `须以 https:// 开头`},
		// 路径、查询、片段里可能是凭据（下面的 SECRETTOKEN）：拒绝时只给修正值，不回显原值。
		{"https://openapi.okx.com/SECRETPATH", `不得带路径；路径由 quay 追加，请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com//", `不得带路径`},
		// 路径在查询之前，先报路径；两者都不回显。
		{"https://openapi.okx.com/x?SECRETTOKEN=1", `不得带路径；路径由 quay 追加，请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com/?SECRETTOKEN=1", `不得带查询；请改为 https://openapi.okx.com`},
		// @ 出现在查询、片段、路径里不是用户信息：不得把 @ 之后的内容当成修正值回显。
		{"https://openapi.okx.com/?mail=u@s3cret", `不得带查询；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com/#x@s3cret", `不得带片段；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com/v1/k@s3cret", `不得带路径；路径由 quay 追加，请改为 https://openapi.okx.com`},
		// 百分号编码的用户信息、控制字符、格式字符、超长主机：不回显，stderr 里没有原始字符。
		{"https://user%3As3cret%40openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https:openapi.okx.com:0443", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com\x1b[2J", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://ho\u202Est:443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://" + strings.Repeat("a", 70000), `主机名过长（至多 253 个字符）`},
		{"https://openapi.okx.com:70000", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com:443:443", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		{"https://[::1]:70000", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://[::1]`},
		{"https://u:s3cret@[::1]:8443", `不得带用户名或密码，请改为 https://[::1]:8443`},
		{"http://openapi.okx.com:0443", `--source okx 要求 https，请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com?", `不得带查询`},
		{"https://openapi.okx.com#SECRETFRAG", `不得带片段；请改为 https://openapi.okx.com`},
		{"https://user:s3cret@openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://", `缺少主机名`},
		{"https://:443", `缺少主机名`},
		// 空主机而端口不合法：回显只剩协议，没有可回显的主机。
		{"https://:0", `--base-url 无效（值为 10 个字符，不回显）：端口须在 1 至 65535 之间`},
		{"https://:", `--base-url 无效（值为 9 个字符，不回显）：端口须在 1 至 65535 之间`},
		{"https:openapi.okx.com", `https://主机 的形式（漏了 //），请改为 https://openapi.okx.com`},
		{"https:openapi.okx.com:8787", `须写成 https://主机 的形式（漏了 //），请改为 https://openapi.okx.com:8787`},
		{"https://openapi.okx.com:0", `端口须在 1 至 65535 之间`},
		{"https://openapi.okx.com:65536", `端口须在 1 至 65535 之间`},
		{"https://openapi.okx.com:70000", `端口须在 1 至 65535 之间`},
		{"https://openapi.okx.com:0443", `端口须在 1 至 65535 之间`},
		{"https://openapi.okx.com:", `端口须在 1 至 65535 之间`},
		{"https://openapi.okx.com:abc", `无效：端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com:99999999999999999999", `无效：端口须在 1 至 65535 之间`},
		{"https://[::1]:abc", `无效`},
		{"https://host:port:extra", `无效`},
		// 协议的位置上不是合法的协议（用户信息、口令、格式字符）：不回显。
		{"user:s3cret@https://openapi.okx.com", `须以 https:// 开头`},
		{"my-s3cret-token@HTTPS://openapi.okx.com", `须以 https:// 开头`},
		{"user:pass://openapi.okx.com", `须以 https:// 开头`},
		{"https\u202e://openapi.okx.com", `须以 https:// 开头`},
		// 用户信息里有未编码的斜杠，或漏写了 @：@ 或冒号之前的部分不得回显。
		{"https://user:pa//ss@openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		// 只拒、不给主机段：主机取回环地址，才看得出修正值是默认端点而不是 @ 之后的主机。
		{"https://user:pa//ss@127.0.0.1", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://user:s3cret//openapi.okx.com", `端口须在 1 至 65535 之间`},
		{"https://user%40corp.com:s3cret@openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		// 主机段带着不合法的端口、路径里有 @：不是用户信息（名字是域名、端口不是口令的样子就不算），
		// 按端口问题报，只回显主机，@ 之后的文本不进修正值。
		{"https://openapi.okx.com:abc/v1/k@s3cret", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		{"https://openapi.okx.com:0443/v1/k@s3cret", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://openapi.okx.com`},
		// 非 https 的协议与没写协议的写法：端口不合法时只回显主机。
		{"http://user:s3cret//openapi.okx.com", `--source okx 要求 https，请改为 https://user`},
		{"http://openapi.okx.com:s3cret", `--source okx 要求 https，请改为 https://openapi.okx.com`},
		{"openapi.okx.com:s3cret", `须以 https:// 开头，请改为 https://openapi.okx.com`},
		// 漏了 // 的写法带用户信息：修正值取 @ 之后的主机段（含端口），逐字钉住。
		{"https:user:s3cret@openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https:user:s3cret@127.0.0.1:8787", `不得带用户名或密码，请改为 https://127.0.0.1:8787`},
		// 协议写了两次：不回显，修正值取第二个协议之后的主机段。
		{"https://https://openapi.okx.com", `协议只能写一次，请改为 https://openapi.okx.com`},
		{"http://https://user:s3cret@openapi.okx.com", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		// 方括号不成对、含 ] 不含 [：不是合法主机名，不回显（空回显的修正由这几条钉住）。
		{"https://]", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://a]b", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://host]:443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://[::1", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://[abc:443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https:[abc:443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"[abc:443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"[user:s3cret", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		// 取不到主机时修正值给默认端点，逐字钉住（不是「https://」）。
		{"https://user:s3cret@", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://user:s3cret@:443", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		// 带非法 UTF-8 字节的值：不 panic，按用法错误拒。协议段里有两个以上的非法字节时，小写副本比原串长出的部分
		// 超过其后的「://」，拿它的下标切原串会越界（cutURL 的回归用例）。
		{"https\xff://", `须以 https:// 开头`},
		{"https\xff\xff://", `须以 https:// 开头`},
		// 反斜杠处截断主机段：其后的 @ 不当成用户信息的分隔，@ 之后的文本不进修正值。
		{"https://host\\@evil.example", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		// 主机名不含点、端口是越界的数字、路径里有 @：端口是纯数字就不像口令，按端口问题报。
		{"https://host:70000/v1/k@s3cret", `端口须在 1 至 65535 之间（不带前导零），或不写；请改为 https://host`},
		// 带加号的端口：修正值去掉端口、保留主机（主机取回环地址，才看得出不是默认端点）。
		{"https://u:s3cret@127.0.0.1:+443", `不得带用户名或密码，请改为 https://127.0.0.1`},
		// 修正值的出口自检不通过（方括号不成对）时给默认端点。
		{"https://u:s3cret@a[b:443", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://\xc3%40", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https\xc3://openapi.okx.com", `须以 https:// 开头`},
		{"http://openapi.okx.com:+443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://u:s3cret@openapi.okx.com:+443", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		// 主机名 254 个字符：超过 ParseBaseURL 自己的 253 上限，修正值给默认端点。
		{"https://u:s3cret@" + strings.Repeat("a", 254), `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://" + strings.Repeat("a", 254) + ":abc", `请改为 https://openapi.okx.com`},
		// 端口带加号、修正值自检。
		{"https://openapi.okx.com:+443", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://u:s3cret@openapi.okx.com:+443", `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{"https://a[b:abc", `主机名里只允许字母、数字、点、连字符、下划线与 IP 地址`},
		{"https://u:s3cret@" + strings.Repeat("a", 400), `不得带用户名或密码，请改为 https://openapi.okx.com`},
		{" https://openapi.okx.com", `无效`},
	}
	for _, c := range cases {
		t.Run(c.raw, func(t *testing.T) {
			u, fault := ParseBaseURL(c.raw)
			if u != nil || fault == nil {
				t.Fatalf("%q 应被拒", c.raw)
			}
			if fault.Kind != domain.FaultUsage || fault.Reason != ReasonBaseURL || domain.ExitCodeOf(fault) != 2 || !domain.IsUsage(fault) {
				t.Errorf("应是用法错误（退 2）: %+v", fault)
			}
			if !strings.Contains(fault.Message, c.wantMsg) {
				t.Errorf("消息应含 %q: %q", c.wantMsg, fault.Message)
			}
			// 任何用法消息：单行，没有控制字符与格式字符，不超过 1024 字节。
			for _, r := range fault.Message {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					t.Errorf("消息里不应有控制字符或格式字符: %q", fault.Message)
					break
				}
			}
			if len(fault.Message) > domain.MaxMessageBytes {
				t.Errorf("消息不应超过 %d 字节: %d", domain.MaxMessageBytes, len(fault.Message))
			}
			// 凡给出「请改为 X」，X 必须是一个合法的基址（能被本函数接受）。
			for _, m := range correctedRe.FindAllStringSubmatch(fault.Message, -1) {
				if u, f := ParseBaseURL(m[1]); u == nil || f != nil || u.String() != m[1] {
					t.Errorf("修正值 %q 应被 ParseBaseURL 接受且规范化后不变: %v", m[1], f)
				}
			}
			if strings.Contains(fault.Message, "s3cret") || strings.Contains(fault.Message, "user:") || strings.Contains(fault.Message, "SECRET") {
				t.Errorf("消息不得回显用户信息: %q", fault.Message)
			}
		})
	}
	for _, raw := range []string{"https://openapi.okx.com:443", "https://openapi.okx.com:65535", "https://openapi.okx.com:1", "https://[::1]:8443", "https://xn--fsq.com"} {
		if u, fault := ParseBaseURL(raw); fault != nil || u == nil || u.Path != "" {
			t.Errorf("%s 应合法: %v", raw, fault)
		}
	}
}

// 生产默认值是字面值：设计书的四个常数与四节的等待参数。
func TestDefaultLimits(t *testing.T) {
	l := DefaultLimits()
	want := Limits{RequestTimeout: 10 * time.Second, MaxBodyBytes: 8 << 20, MaxTotalBytes: 100 << 20, MaxAttempts: 200,
		MaxRange: 31 * 24 * time.Hour, MinInterval: 250 * time.Millisecond, MaxRetries: 3,
		Backoff: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, MaxRetryAfter: 60 * time.Second, PageLimit: 300}
	if l.RequestTimeout != want.RequestTimeout || l.MaxBodyBytes != want.MaxBodyBytes || l.MaxTotalBytes != want.MaxTotalBytes ||
		l.MaxAttempts != want.MaxAttempts || l.MaxRange != want.MaxRange || l.MinInterval != want.MinInterval || l.MaxRetries != want.MaxRetries ||
		fmt.Sprint(l.Backoff) != fmt.Sprint(want.Backoff) || l.MaxRetryAfter != want.MaxRetryAfter || l.PageLimit != want.PageLimit {
		t.Errorf("默认限制值不符:\n got %+v\nwant %+v", l, want)
	}
	day := int64(24 * time.Hour / time.Millisecond)
	if !l.WindowOK(ts0, ts0+31*day) || l.WindowOK(ts0, ts0+31*day+60000) {
		t.Errorf("31 天应恰等允许、多一分钟拒绝")
	}
}

// 页解析：合法的一行按响应顺序返回，三列时间之外的字段原样成值；未确认的行照常返回并标 Confirmed 为假。
func TestParsePageOK(t *testing.T) {
	body := pageBody(
		rowLit("1735689660000", "60147.3", "60175.4", "60147.3", "60173.1", "1.39081813", "83668.097843043", "83668.097843043", "1"),
		rowLit("1735689600000", "100", "101", "100", "101", "0", "1.123456789", "2.123456789", "0"),
	)
	page, draft := parsePage(body, 3, 300)
	if draft != nil || page == nil || len(page.Rows) != 2 {
		t.Fatalf("应解析出两行: %+v %v", page, draft)
	}
	r0, r1 := page.Rows[0], page.Rows[1]
	if r0.OpenMS != 1735689660000 || r0.Open != fixed(t, "60147.3") || r0.High != fixed(t, "60175.4") || r0.Low != fixed(t, "60147.3") ||
		r0.Close != fixed(t, "60173.1") || r0.Volume != fixed(t, "1.39081813") || !r0.Confirmed || r0.Attempt != 3 {
		t.Errorf("第 1 行不符: %+v", r0)
	}
	if r1.OpenMS != ts0 || r1.Confirmed || r1.Volume != 0 || page.MinTS != ts0 {
		t.Errorf("第 2 行不符或最小时间戳不符: %+v %d", r1, page.MinTS)
	}
	// 空页与恰 300 行都通过解析；是否过早由下载循环判。
	if page, draft := parsePage([]byte(`{"code":"0","data":[]}`), 1, 300); draft != nil || page == nil || len(page.Rows) != 0 || page.MinTS != 0 {
		t.Errorf("空页应解析成零行: %+v %v", page, draft)
	}
	rows := make([]string, 300)
	for i := range rows {
		rows[i] = rowLit(fmt.Sprint(ts0 + int64(i)*60000))
	}
	if page, draft := parsePage(pageBody(rows...), 1, 300); draft != nil || len(page.Rows) != 300 || page.MinTS != ts0 {
		t.Errorf("恰 300 行应通过: %v", draft)
	}
}

// 信封层的每一种残缺都归上游（退出 3），并给出具体原因；值的中途结束是 JSON 层截断。
func TestParsePageEnvelope(t *testing.T) {
	cases := []struct {
		desc   string
		body   string
		reason string
		code   int
		detail string
	}{
		{"空正文", ``, domain.ReasonUpstreamBadResponse, 3, "正文不是合法的响应信封（正文为空或只有空白，不是 JSON）"},
		{"纯空白", " \n\t", domain.ReasonUpstreamBadResponse, 3, "正文为空或只有空白"},
		{"HTML", `<html>`, domain.ReasonUpstreamBadResponse, 3, "正文不是合法的响应信封（不是 JSON）"},
		{"带 BOM", "\ufeff{\"code\":\"0\",\"data\":[]}", domain.ReasonUpstreamBadResponse, 3, "（带 BOM）"},
		{"值的中途结束", `{"code":"0","data":[["1"`, domain.ReasonUpstreamBodyTruncated, 3, "正文已收齐（24 字节），但 JSON 在值的中途结束"},
		{"只有半边的括号", `{"code":"0","data":[`, domain.ReasonUpstreamBodyTruncated, 3, "值的中途结束"},
		{"尾随内容", `{"code":"0","data":[]} x`, domain.ReasonUpstreamBadResponse, 3, "（JSON 之后还有内容）"},
		{"顶层是数组", `[{"code":"0"}]`, domain.ReasonUpstreamBadResponse, 3, "（顶层不是对象）"},
		{"顶层是数字", `1`, domain.ReasonUpstreamBadResponse, 3, "（顶层不是对象）"},
		{"null", `{"code":"0","data":null}`, domain.ReasonUpstreamBadResponse, 3, "（出现 null）"},
		{"行里的 null", `{"code":"0","data":[["1",null]]}`, domain.ReasonUpstreamBadResponse, 3, "（出现 null）"},
		{"重复的键 code", `{"code":"0","code":"50011","data":[]}`, domain.ReasonUpstreamBadResponse, 3, `（重复的键 "code"）`},
		{"重复的外来键名被净化截断", `{"code":"0","` + strings.Repeat("k", 40) + `":1,"` + strings.Repeat("k", 40) + `":2,"data":[]}`, domain.ReasonUpstreamBadResponse, 3, "（重复的键 "},
		{"嵌套过深", `{"code":"0","data":` + strings.Repeat("[", 33) + strings.Repeat("]", 33) + `}`, domain.ReasonUpstreamBadResponse, 3, "（嵌套超过 32 层）"},
		{"缺少 code", `{"data":[]}`, domain.ReasonUpstreamBadResponse, 3, "（缺少 code）"},
		{"code 是数字", `{"code":0,"data":[]}`, domain.ReasonUpstreamBadResponse, 3, "（code 不是字符串）"},
		{"缺少 data", `{"code":"0"}`, domain.ReasonUpstreamBadResponse, 3, "（缺少 data）"},
		{"data 是对象", `{"code":"0","data":{"a":1}}`, domain.ReasonUpstreamBadResponse, 3, "（data 不是数组）"},
		{"data 是字符串", `{"code":"0","data":"x"}`, domain.ReasonUpstreamBadResponse, 3, "（data 不是数组）"},
		{"条数超限", `{"code":"0","data":[` + strings.Join(repeatRow(rowLit(), 301), ",") + `]}`, domain.ReasonUpstreamRowsOverLimit, 3, "返回 301 行，超过请求的 limit=300"},
		{"业务错误", `{"code":"51001","msg":"instrument ID does not exist","data":[]}`, domain.ReasonUpstreamBusiness, 3, `code="51001" msg="instrument ID does not exist"`},
		{"业务错误而没有 msg", `{"code":"51001"}`, domain.ReasonUpstreamBusiness, 3, `code="51001"`},
		{"业务错误的 msg 是数字", `{"code":"51001","msg":1}`, domain.ReasonUpstreamBusiness, 3, `code="51001"`},
		{"限流码 50011", `{"code":"50011","msg":"too many requests"}`, domain.ReasonUpstreamRateLimited, 3, "50011"},
		{"50011 而 data 不是数组：code 先于 data", `{"code":"50011","data":{"x":1}}`, domain.ReasonUpstreamRateLimited, 3, "50011"},
		{"业务的 msg 含控制字符与超长文本", `{"code":"51001","msg":"\u001b[2J` + strings.Repeat("x", 1000) + `"}`, domain.ReasonUpstreamBusiness, 3, "code="},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			page, draft := parsePage([]byte(c.body), 7, 300)
			if page != nil || draft == nil || draft.reason != c.reason || !strings.Contains(draft.detail+" "+draft.fragment, c.detail) {
				t.Fatalf("应得 %s、说明或片段含 %q:\n got %+v\nwant reason %s", c.reason, c.detail, draft, c.reason)
			}
			if draft.kind != domain.FaultUpstream && draft.reason != domain.ReasonDataBadRow {
				t.Errorf("信封层与业务错误应归上游: %+v", draft)
			}
			if c.reason == domain.ReasonUpstreamBusiness && (strings.ContainsRune(draft.fragment, '\x1b') || len(draft.fragment) > 400) {
				t.Errorf("业务的 msg 应回净化并截断: %d 字节", len(draft.fragment))
			}
		})
	}
}

func repeatRow(row string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = row
	}
	return out
}

// 行层的每一种不合法都归数据（退出 2、data_bad_row），位置是 request n row k（k 从 1 起），消息点名第几项第几列与原值。
func TestParsePageBadRows(t *testing.T) {
	cases := []struct {
		desc, row string
		detail    string
	}{
		{"行不是数组", `"x"`, "第 1 项不是数组"},
		{"行是对象", `{"ts":"1"}`, "第 1 项不是数组"},
		{"只有 8 个字段", `["1","2","3","4","5","6","7","8"]`, "第 1 项应为 9 个字符串，实际是 8 个元素"},
		{"有 10 个字段", `["1","2","3","4","5","6","7","8","9","10"]`, "实际是 10 个元素"},
		{"元素是数字", `["1",2,"3","4","5","6","7","8","9"]`, "第 1 项的第 2 列不是字符串"},
		{"元素是布尔", `["1","2","3","4","5","6","7","8",true]`, "第 9 列不是字符串"},
		{"ts 带正号", rowLit("+1735689600000"), "第 1 项的 ts"},
		{"ts 带前导零", rowLit("01735689600000"), "第 1 项的 ts"},
		{"ts 是科学计数", rowLit("1.7356896e12"), "第 1 项的 ts"},
		{"ts 有空白", rowLit(" 1735689600000"), "第 1 项的 ts"},
		{"ts 溢出", rowLit("99999999999999999999"), "第 1 项的 ts"},
		{"ts 未对齐分钟", rowLit("17356896000300"), "第 1 项的 ts"},
		{"ts 为空", rowLit("<empty>"), "第 1 项的 ts"},
		{"价格不是数字", rowLit("", "", "", "", "12a.3"), `c 原值 "12a.3"`},
		{"价格 9 位小数", rowLit("", "100.123456789"), `o 原值 "100.123456789"`},
		{"价格科学计数", rowLit("", "", "1e5"), `h 原值 "1e5"`},
		{"价格带正号", rowLit("", "+100"), "第 2 列 o"},
		{"零价", rowLit("", "0", "101", "100", "100"), "第 1 项不合法"},
		{"负价", rowLit("", "-100", "101", "100", "100"), "第 1 项不合法"},
		{"最高价低于收盘", rowLit("", "100", "100.5", "99", "101"), "第 1 项不合法"},
		{"最高价低于开盘", rowLit("", "101", "100.5", "99", "100"), "第 1 项不合法"},
		{"最低价高于开盘", rowLit("", "100", "101", "100.5", "99"), "第 1 项不合法"},
		{"最低价高于收盘", rowLit("", "100", "101", "99.5", "99"), "第 1 项不合法"},
		{"成交量为负", rowLit("", "", "", "", "", "-1"), "第 1 项不合法"},
		{"成交量 9 位小数", rowLit("", "", "", "", "", "0.123456789"), `vol 原值 "0.123456789"`},
		{"confirm 是 2", rowLit("", "", "", "", "", "", "", "", "2"), `confirm 原值 "2"`},
		{"confirm 是 true", rowLit("", "", "", "", "", "", "", "", "true"), `confirm 原值 "true"`},
		{"confirm 是 01", rowLit("", "", "", "", "", "", "", "", "01"), `confirm 原值 "01"`},
		{"confirm 为空", rowLit("", "", "", "", "", "", "", "", "<empty>"), `confirm 原值 ""`},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			good := rowLit(fmt.Sprint(ts0 + 60000))
			page, draft := parsePage(pageBody(c.row, good), 4, 300)
			if page != nil || draft == nil {
				t.Fatalf("应报行错误: %+v %v", page, draft)
			}
			f := draft.fault()
			if draft.kind != domain.FaultInput || f.Reason != domain.ReasonDataBadRow || domain.ExitCodeOf(f) != 2 || draft.category != catBadRow {
				t.Errorf("行错误应归数据（退 2、data_bad_row）: %+v", f)
			}
			if draft.location != "request 4 row 1" {
				t.Errorf("位置应为 request 4 row 1: %q", draft.location)
			}
			if !strings.Contains(draft.detail+" "+draft.fragment, c.detail) {
				t.Errorf("说明或片段应含 %q: 说明 %q 片段 %q", c.detail, draft.detail, draft.fragment)
			}
		})
	}
	// volCcy、volCcyQuote 只要求是字符串：9 位小数照常通过。
	if page, draft := parsePage(pageBody(rowLit("", "", "", "", "", "", "1.123456789", "2.987654321", "1")), 1, 300); draft != nil || len(page.Rows) != 1 {
		t.Errorf("未用字段是字符串即可: %v", draft)
	}
}

// ---- 判定 ----

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func withHeader(status int) *attempt {
	return &attempt{seq: 6, page: 3, cursor: ts0, gotHeaders: true, status: status, header: http.Header{},
		limit: 8 << 20}
}

func (a *attempt) ok(n int) *attempt {
	rows := make([]string, n)
	for i := range rows {
		rows[i] = rowLit(fmt.Sprint(ts0 + int64(i)*60000))
	}
	a.body = pageBody(rows...)
	return a
}

// 没有拿到响应头：超时（重试）、其余网络错误（重试）。证书校验失败见 TestJudgeCertErrorByVerified。
func TestJudgeNoHeaders(t *testing.T) {
	lim := DefaultLimits()
	plain := &attempt{seq: 1}
	plain.transportErr = &urlErr{context.DeadlineExceeded}
	d := judge(plain, lim)
	if !d.retry || d.draft.reason != domain.ReasonUpstreamTimeout || d.draft.location != "request 1" {
		t.Errorf("上下文截止应判超时并重试: %+v", d)
	}
	plain.transportErr = &netOpErr{timeoutErr{}}
	if d := judge(plain, lim); !d.retry || d.draft.reason != domain.ReasonUpstreamTimeout {
		t.Errorf("网络超时应判超时并重试: %+v", d)
	}
	plain.transportErr = errors.New("EOF")
	if d := judge(plain, lim); !d.retry || d.draft.reason != domain.ReasonUpstreamNetwork {
		t.Errorf("握手阶段对端关闭得 EOF，按网络错误重试: %+v", d)
	}
	plain.transportErr = errors.New("http: server gave HTTP response to HTTPS client")
	if d := judge(plain, lim); !d.retry || d.draft.reason != domain.ReasonUpstreamNetwork {
		t.Errorf("对明文端口说 TLS 不是证书错误，按网络错误重试: %+v", d)
	}
	// 读正文途中超时（标准库的包装）：同样算超时。
	bodyTimeout := withHeader(200)
	bodyTimeout.readTimeout = true
	if d := judge(bodyTimeout, lim); !d.retry || d.draft.reason != domain.ReasonUpstreamTimeout {
		t.Errorf("读正文超时应判超时并重试: %+v", d)
	}
}

// 证书校验失败要不要重试，只看这次尝试之前本次运行里该主机有没有成功握手过（verified）：
// 没有过就不重试，有过就按普通网络错误重试，说明里带着这一句；耗尽后同为 upstream_network。
// 其余两类不看它。三种错误的类别、原因码与位置各自不变。
func TestJudgeCertErrorByVerified(t *testing.T) {
	lim := DefaultLimits()
	certErr := &tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}
	cases := []struct {
		name     string
		err      error
		verified bool
		retry    bool
		reason   string
		category string
		detail   string // 说明的开头
	}{
		{"证书校验失败、还没握手成功过", certErr, false, false, domain.ReasonUpstreamNetwork, catNetwork, "的 TLS 证书校验失败"},
		{"证书校验失败、此前握手成功过", certErr, true, true, domain.ReasonUpstreamNetwork, catNetwork, "的 TLS 证书校验失败（本次运行里此前已成功握手过）"},
		{"其余网络错误、还没握手成功过", errors.New("EOF"), false, true, domain.ReasonUpstreamNetwork, catNetwork, "在拿到响应头之前失败"},
		{"其余网络错误、此前握手成功过", errors.New("EOF"), true, true, domain.ReasonUpstreamNetwork, catNetwork, "在拿到响应头之前失败"},
		{"超时、还没握手成功过", &netOpErr{timeoutErr{}}, false, true, domain.ReasonUpstreamTimeout, catTimeout, "在 10 秒内未收到完整响应"},
		{"超时、此前握手成功过", &netOpErr{timeoutErr{}}, true, true, domain.ReasonUpstreamTimeout, catTimeout, "在 10 秒内未收到完整响应"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &attempt{seq: 2, page: 1, cursor: ts0, transportErr: c.err, verified: c.verified}
			d := judge(a, lim)
			if d.accept || d.retry != c.retry || d.draft == nil {
				t.Fatalf("判定不符: %+v", d)
			}
			if dr := d.draft; dr.kind != domain.FaultUpstream || dr.reason != c.reason || dr.category != c.category || dr.location != "request 2" {
				t.Fatalf("草稿不符: %+v", dr)
			}
			if d := d.draft; !strings.HasPrefix(d.detail, c.detail) || strings.Contains(d.detail, "握手") != strings.Contains(c.detail, "握手") {
				t.Errorf("说明应以此开头、且只在证书错误重试时提到握手: %q", d.detail)
			}
		})
	}
}

type urlErr struct{ err error }

func (u *urlErr) Error() string { return `Get "https://x": ` + u.err.Error() }
func (u *urlErr) Unwrap() error { return u.err }

type netOpErr struct{ err error }

func (n *netOpErr) Error() string { return n.err.Error() }
func (n *netOpErr) Unwrap() error { return n.err }
func (n *netOpErr) Timeout() bool { return true }

// 双故障子表（v4.2 的 14 格）与状态矩阵：判定按冻结的顺序取第一个不通过的。
func TestJudgeStatusMatrix(t *testing.T) {
	lim := DefaultLimits()
	const mib = 1 << 20
	cases := []struct {
		desc   string
		a      *attempt
		retry  bool
		reason string
		wait   time.Duration
		detail string
	}{
		{"200 正常", withHeader(200).ok(3), false, "", 0, ""},
		{"500 加传输层截断", truncated(500), true, domain.ReasonUpstreamHTTP, 0, ""},
		{"500 加读正文超时", timedOut(500), true, domain.ReasonUpstreamTimeout, 0, ""},
		{"500 加 JSON 层截断", withHeader(500).raw(`{"code":"0"`), true, domain.ReasonUpstreamHTTP, 0, ""},
		{"404 加传输层截断", truncated(404), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"404 加读正文超时", timedOut(404), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"429 加超大正文", oversize(429, lim), true, domain.ReasonUpstreamRateLimited, 0, ""},
		{"200、gzip、超大正文", oversize(200, lim, "Content-Encoding:gzip"), false, domain.ReasonUpstreamBadResponse, 0, "gzip"},
		{"200、超大正文", oversize(200, lim), false, domain.ReasonUpstreamBodyTooLarge, 0, "超过单响应上限"},
		{"200、gzip、正文耗尽累计上限", budget(200, "Content-Encoding:gzip"), false, domain.ReasonUpstreamBudgetExceeded, 0, ""},
		{"503 的正文耗尽累计上限", budget(503), false, domain.ReasonUpstreamBudgetExceeded, 0, ""},
		{"503 加 code=50011", withHeader(503).raw(`{"code":"50011"}`), true, domain.ReasonUpstreamHTTP, 0, ""},
		{"429", withHeader(429).raw(`{}`), true, domain.ReasonUpstreamRateLimited, 0, "HTTP 429"},
		{"503", withHeader(503).raw(`{}`), true, domain.ReasonUpstreamHTTP, 0, "返回 HTTP 503"},
		{"502", withHeader(502).raw(`{}`), true, domain.ReasonUpstreamHTTP, 0, "返回 HTTP 502"},
		{"429 加 Retry-After 120 秒", withHeader(429).ra("120"), false, domain.ReasonUpstreamRateLimited, 0, ""},
		{"503 加 Retry-After 120 秒", withHeader(503).ra("120"), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"429 加 Retry-After 7 秒", withHeader(429).ra("7"), true, domain.ReasonUpstreamRateLimited, 7 * time.Second, ""},
		{"503 加 Retry-After 7 秒", withHeader(503).ra("7"), true, domain.ReasonUpstreamHTTP, 7 * time.Second, ""},
		{"业务码 50011 加 Retry-After 7 秒", withHeader(200).ra("7").raw(`{"code":"50011"}`), true, domain.ReasonUpstreamRateLimited, 7 * time.Second, ""},
		{"业务码 50011 加 Retry-After 61 秒", withHeader(200).ra("61").raw(`{"code":"50011"}`), false, domain.ReasonUpstreamRateLimited, 0, "Retry-After 要求等待 61 秒，超过 60 秒上限"},
		{"400", withHeader(400).raw(`{}`), false, domain.ReasonUpstreamHTTP, 0, "返回 HTTP 400"},
		{"403", withHeader(403).raw(`{}`), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"404", withHeader(404).raw(`{}`), false, domain.ReasonUpstreamHTTP, 0, "返回 HTTP 404"},
		{"301", redirect(301), false, domain.ReasonUpstreamHTTP, 0, "返回重定向，quay 不跟随重定向 Location: https://elsewhere.test/x"},
		// Location 里的用户信息不回显。
		{"302 的 Location 带用户信息", func() *attempt {
			a := withHeader(302)
			a.header.Set("Location", "https://u:s3cret@elsewhere.test/x")
			a.raw(`{}`)
			return a
		}(), false, domain.ReasonUpstreamHTTP, 0, "Location: https://elsewhere.test/x"},
		{"302", redirect(302), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"307", redirect(307), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"308", redirect(308), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"204", withHeader(204).raw(``), false, domain.ReasonUpstreamHTTP, 0, ""},
		{"200 空正文", withHeader(200).raw(``), false, domain.ReasonUpstreamBadResponse, 0, "正文为空"},
		{"200 Content-Encoding gzip", withHeader(200).ce("gzip").ok(1), false, domain.ReasonUpstreamBadResponse, 0, "gzip"},
		{"200 Content-Encoding Identity", withHeader(200).ce("Identity").ok(1), false, "", 0, ""},
		{"200 Content-Encoding identity, gzip", withHeader(200).ce("identity, gzip").ok(1), false, domain.ReasonUpstreamBadResponse, 0, ""},
		{"200 Content-Encoding 分两行", withHeader(200).ce("identity", "gzip").ok(1), false, domain.ReasonUpstreamBadResponse, 0, ""},
		{"200 Content-Encoding GZIP", withHeader(200).ce(" GZIP ").ok(1), false, domain.ReasonUpstreamBadResponse, 0, ""},
		{"200 条数超限", withHeader(200).raw(string(pageBody(repeatRow(rowLit(), 301)...))), false, domain.ReasonUpstreamRowsOverLimit, 0, ""},
		{"301 行且首行是坏行", withHeader(200).raw(string(pageBody(append([]string{`"bad"`}, repeatRow(rowLit(), 300)...)...))), false, domain.ReasonUpstreamRowsOverLimit, 0, ""},
		{"坏行且游标停滞", withHeader(200).raw(string(pageBody(`"bad"`, `"bad2"`))), false, domain.ReasonDataBadRow, 0, "第 1 项不是数组"},
		{"200 的业务错误", withHeader(200).raw(`{"code":"51001"}`), false, domain.ReasonUpstreamBusiness, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			d := judge(c.a, lim)
			if d.retry != c.retry || (d.accept != (c.reason == "")) {
				t.Fatalf("结局不符: %+v", d)
			}
			if c.reason == "" {
				if d.page == nil || len(d.page.Rows) == 0 {
					t.Errorf("应接受并给出页: %+v", d)
				}
				return
			}
			if d.draft.reason != c.reason || d.retryAfter.Wait != c.wait {
				t.Errorf("原因码应为 %s、等待 %v: %+v %+v", c.reason, c.wait, d.draft, d.retryAfter)
			}
			if c.detail != "" && !strings.Contains(d.draft.detail+" "+d.draft.fragment, c.detail) {
				t.Errorf("说明或片段应含 %q: 说明 %q 片段 %q", c.detail, d.draft.detail, d.draft.fragment)
			}
			wantLoc := "request 6"
			if c.reason == domain.ReasonDataBadRow {
				wantLoc = "request 6 row 1"
			}
			if d.draft.location != wantLoc {
				t.Errorf("位置应为 %s: %q", wantLoc, d.draft.location)
			}
		})
	}
}

func truncated(status int) *attempt {
	a := withHeader(status)
	a.readErr = errors.New("unexpected EOF")
	return a
}

func timedOut(status int) *attempt {
	a := withHeader(status)
	a.readTimeout = true
	return a
}

func oversize(status int, lim Limits, header ...string) *attempt {
	a := withHeader(status)
	if len(header) > 0 {
		a.ce(strings.TrimPrefix(header[0], "Content-Encoding:"))
	}
	a.limit = lim.MaxBodyBytes
	a.body = make([]byte, lim.MaxBodyBytes+1)
	return a
}

func budget(status int, header ...string) *attempt {
	a := withHeader(status)
	if len(header) > 0 {
		a.ce(strings.TrimPrefix(header[0], "Content-Encoding:"))
	}
	a.limit = 4 * 1024
	a.body = make([]byte, 4*1024+1)
	return a
}

func redirect(code int) *attempt {
	a := withHeader(code)
	a.header.Set("Location", "https://elsewhere.test/x")
	a.raw(`{}`)
	return a
}

func (a *attempt) raw(body string) *attempt {
	a.body = []byte(body)
	if len(a.body) > int(a.limit) {
		a.body = a.body[:a.limit]
	}
	return a
}

func (a *attempt) ra(v string) *attempt {
	a.header.Set("Retry-After", v)
	a.header.Set("Date", "Wed, 25 Nov 2026 22:00:00 GMT")
	return a
}

func (a *attempt) ce(v ...string) *attempt {
	for _, x := range v {
		a.header.Add("Content-Encoding", x)
	}
	return a
}
