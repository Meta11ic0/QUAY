package okx

import (
	"net/url"
	"strconv"
	"strings"

	"example.com/quay/internal/domain"
)

// 来源标识与固定端点。
const (
	// DefaultBaseURL 是省略 --base-url 时的端点。
	DefaultBaseURL = "https://openapi.okx.com"
	// historyPath 是历史 K 线的路径，由适配器追加在基址之后。
	historyPath = "/api/v5/market/history-candles"

	// Market、Instrument、BaseUnit、QuoteUnit 是 fetch 固定拉取的标的，写进 dataset.json。
	Market      = "SPOT"
	Instrument  = "BTC-USDT"
	BaseUnit    = "BTC"
	QuoteUnit   = "USDT"
	barInterval = "1m"

	// ReasonBaseURL 是 --base-url 不合法时的内部原因码，只出现在 stderr 上。
	ReasonBaseURL = "base_url"
)

// ParseBaseURL 校验 --base-url 并返回规范化后的地址：路径置空，查询与片段必须本来就没有。
// okx 只收 HTTPS（设计书：VoyageFeed 本地端可用 HTTP，留给 S5）。拒绝时的消息给出修正后的值；
// 值里带用户信息时不回显原值，免得密码进 stderr。
//
// url.Parse 会放过几样东西，这里自己判：用户信息、末尾单独的问号、空端口、端口 0、越界的端口、带前导零的端口、
// opaque 形式（https:openapi.okx.com）与空主机（https://:443）。
func ParseBaseURL(raw string) (*url.URL, *domain.Fault) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, baseURLFault("--base-url %q 无效：须以 https:// 开头（如 %s）", shownURL(raw), DefaultBaseURL)
	}
	if u.Scheme != "https" {
		if u.Scheme == "http" {
			return nil, baseURLFault("--base-url %q 无效：--source okx 要求 https，请改为 %s", shownURL(raw), "https://"+u.Host)
		}
		return nil, baseURLFault("--base-url %q 无效：须以 https:// 开头（如 %s）", shownURL(raw), DefaultBaseURL)
	}
	if strings.Contains(raw, "@") {
		return nil, baseURLFault("--base-url 无效：不得带用户名或密码，请改为 %s", corrected(u))
	}
	if strings.Contains(raw, "?") {
		return nil, baseURLFault("--base-url %q 无效：只能有协议与主机（可带端口），不得带查询；请改为 %s", shownURL(raw), corrected(u))
	}
	if strings.Contains(raw, "#") {
		return nil, baseURLFault("--base-url %q 无效：只能有协议与主机（可带端口），不得带片段；请改为 %s", shownURL(raw), corrected(u))
	}
	if u.Opaque != "" {
		// https:openapi.okx.com 这种写法：冒号后面如果像个主机，就直接给出补上 // 的写法。
		fix := DefaultBaseURL
		if host := u.Opaque; host != "" && !strings.ContainsAny(host, "/@?#") {
			fix = "https://" + host
		}
		return nil, baseURLFault("--base-url %q 无效：须写成 https://主机 的形式，请改为 %s", shownURL(raw), fix)
	}
	if u.Hostname() == "" {
		return nil, baseURLFault("--base-url %q 无效：缺少主机名", shownURL(raw))
	}
	if u.Path != "" && u.Path != "/" {
		return nil, baseURLFault("--base-url %q 无效：只能有协议与主机（可带端口），不得带路径；路径由 quay 追加，请改为 %s", shownURL(raw), corrected(u))
	}
	// 空端口（https://host:）：url.Parse 能通过，Port() 返回空串，所以直接看主机末尾的冒号。
	if strings.HasSuffix(u.Host, ":") {
		return nil, baseURLFault("--base-url %q 无效：端口须在 1 至 65535 之间（不带前导零），或不写；请改为 %s", shownURL(raw), corrected(u))
	}
	if p := u.Port(); p != "" && !plainPort(p) {
		return nil, baseURLFault("--base-url %q 无效：端口须在 1 至 65535 之间（不带前导零），或不写；请改为 %s", shownURL(raw), corrected(u))
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	return u, nil
}

// plainPort 报告端口文本是否是 1 至 65535 之间、不带前导零的十进制数。
func plainPort(p string) bool {
	if len(p) > 1 && p[0] == '0' {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// RequestURL 拼出一次请求的完整地址：基址去掉尾斜杠，加上路径与四个查询参数。
// 参数顺序固定，after 是游标的十进制文本（首个请求是 to_ms）。
func RequestURL(base *url.URL, cursor int64, pageLimit int) string {
	return strings.TrimSuffix(base.String(), "/") + historyPath + "?" +
		"instId=" + Instrument + "&bar=" + barInterval + "&limit=" + strconv.Itoa(pageLimit) + "&after=" + strconv.FormatInt(cursor, 10)
}

// shownURL 是给用户回显的写法：不带用户信息。
func shownURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User == nil {
		return domain.CleanText(u.String(), domain.MaxFragmentBytes)
	}
	// 解析不出或带用户信息：不回显，只说它有多长。
	return "（" + strconv.Itoa(len([]rune(raw))) + " 个字符的地址）"
}

// corrected 是修正后的值：协议、主机与（合法的）端口，不带用户信息、路径、查询与片段。
func corrected(u *url.URL) string {
	if p := u.Port(); p != "" && plainPort(p) {
		return "https://" + u.Hostname() + ":" + p
	}
	return "https://" + u.Hostname()
}

func baseURLFault(format string, a ...any) *domain.Fault {
	return domain.NewFault(domain.FaultUsage, ReasonBaseURL, "", format, a...)
}
