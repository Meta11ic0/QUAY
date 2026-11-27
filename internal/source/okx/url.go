package okx

import (
	"fmt"
	"net"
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
// okx 只收 HTTPS（设计书：VoyageFeed 本地端可用 HTTP，留给 S5）。拒绝时的消息给出修正后的值。
//
// 回显与修正值的口径（经四席两轮评审）：
//   - 回显只留协议、主机与端口，而且都是校验过的部分：协议是合法形态的 scheme，主机段只由字母、数字、点、连字符、
//     下划线、冒号与方括号组成（plainHostText）且不超过 300 字节；端口不合法时只回显主机。别的一律不回显，只说值有多长。
//   - 修正值只由主机与合法的端口组成，出口自检，不成立就给默认端点。
//   - 用户信息、路径、查询、片段都可能是凭据，一律不回显、不进修正值。用户信息的检查排在最前。
//   - 回显、修正值与整条消息都过片段级净化，所以 stderr 上不会出现原始的控制字符，用法错误恒为两行。
//
// 判定不靠标准库的解析结果做安全决定（它会把多出的冒号、空端口、端口 0、越界与带前导零的端口放过去），这里自己切分：
// 主机里多出的冒号（https://host:443:443）、空端口、端口 0、越界的端口、带前导零或带加号的端口、opaque 形式
// （https:openapi.okx.com）、空主机（https://:443）、超过 253 个字符的主机名都拒。
func ParseBaseURL(raw string) (*url.URL, *domain.Fault) {
	if hostpart, has := userinfoPart(raw); has {
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：不得带用户名或密码，请改为 %s",
			len([]rune(raw)), correctedHostport(hostpart))
	}
	scheme, authority, rest, ok := cutURL(raw)
	if !ok {
		return nil, rejectNoScheme(raw)
	}
	n := len([]rune(raw))
	// 协议写了两次（https://https://主机）：不回显，修正值取第二个协议之后的主机段。
	if after := authority + rest; strings.ContainsRune(after, ':') {
		if scheme2, second, _, ok2 := cutURL(after); ok2 && (scheme2 == scheme || scheme2 == "http" || scheme2 == "https") {
			return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：协议只能写一次，请改为 %s",
				n, correctedHostport(second))
		}
	}
	echoHost := scheme + "://" + authority
	switch {
	case authority == "":
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：缺少主机名", n)
	case len(authority) > 300:
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名过长（至多 253 个字符）", n)
	case !plainHostText(authority):
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名里只允许字母、数字、点、连字符、下划线与 IP 地址", n)
	}
	name, port, hasPort, portOK := splitHostPort(authority)
	// 方括号不成对时 splitHostPort 取不到主机名，这时拿整个主机段去判。
	bracketHost := authority
	if portOK {
		bracketHost = name
	}
	if !bracketsOK(bracketHost) {
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名里只允许字母、数字、点、连字符、下划线与 IP 地址", n)
	}
	echoName := scheme + "://" + name
	// 端口不合法时只回显主机：端口位置上的文本可能是漏写了 @ 的口令。
	echoOther := echoName
	if portOK && hasPort && port != "" && plainPort(port) {
		echoOther = echoHost
	}
	portMsg := "端口须在 1 至 65535 之间（不带前导零），或不写；请改为 %s"
	// 协议的问题最基本，先报；修正值由 correctedHostport 去掉不合法的端口。
	if scheme == "http" {
		return nil, rejectURL(echoOther, n, "--source okx 要求 https，请改为 %s", correctedHostport(name+":"+port))
	}
	if scheme != "https" {
		return nil, rejectURL(echoOther, n, "须以 https:// 开头（如 %s）", DefaultBaseURL)
	}
	if !portOK {
		// 主机里多出的冒号、方括号写错的 IPv6 地址。端口位置上可能是漏写了 @ 的口令，所以只回显主机。
		return nil, rejectURL(echoName, n, portMsg, correctedHostport(name))
	}
	if hasPort && (port == "" || !plainPort(port)) {
		// 空端口、端口 0、越界的端口、带前导零或加号的端口：修正值与回显都去掉端口。
		return nil, rejectURL(echoName, n, portMsg, correctedHostport(name))
	}
	switch name {
	case "":
		return nil, rejectURL(echoHost, n, "缺少主机名")
	}
	if len(name) > 253 {
		return nil, rejectURL(echoName, n, "主机名过长（至多 253 个字符）")
	}
	corrected := correctedHostport(name + ":" + port)
	// 查询与片段里常带令牌，路径可能是凭据：都不回显，只给修正值（路径由 quay 追加）。
	switch kind := urlRestKind(rest); kind {
	case "查询":
		return nil, baseURLFault("--base-url 无效：只能有协议与主机（可带端口），不得带查询；请改为 %s", corrected)
	case "片段":
		return nil, baseURLFault("--base-url 无效：只能有协议与主机（可带端口），不得带片段；请改为 %s", corrected)
	case "路径":
		return nil, baseURLFault("--base-url 无效：只能有协议与主机（可带端口），不得带路径；路径由 quay 追加，请改为 %s", corrected)
	}
	u, err := url.Parse("https://" + name + portSep[hasPort] + port)
	if err != nil {
		// 走到这里说明上面的切分放过了标准库不认的写法：按不合法的地址拒，不回显。
		return nil, baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：不是合法的地址，须写成 https://主机 的形式（如 %s）",
			n, DefaultBaseURL)
	}
	return u, nil
}

// portSep 在有端口时给冒号。
var portSep = map[bool]string{true: ":", false: ""}

// cutURL 把地址切成协议、主机段与其后的部分：协议是第一个「://」之前且须是合法形态的 scheme（否则 ok 为假，
// 按「没有协议」处理），主机段到第一个斜杠、问号或井号为止。
func cutURL(raw string) (scheme, authority, rest string, ok bool) {
	// 在原串里找「://」，不拿 ToLower 副本里的下标去切原串：ToLower 会把非法的 UTF-8 字节换成三字节的 U+FFFD，
	// 下标会越界（带非法字节的 --base-url 曾让进程 panic），也会把某些字母折成更短的字节序列。
	i := strings.Index(raw, "://")
	if i < 0 || !plainScheme(raw[:i]) {
		return "", "", "", false
	}
	scheme, authority = strings.ToLower(raw[:i]), raw[i+3:]
	if j := strings.IndexAny(authority, "/?#"); j >= 0 {
		authority, rest = authority[:j], authority[j:]
	}
	return scheme, authority, rest, true
}

// plainScheme 报告协议段是不是合法形态的协议：一个字母开头，其后只有字母、数字、加号、点与连字符。
// 带着用户信息、控制字符或空格的写法（user:s3cret@https://host）不是协议。
func plainScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return true
}

// userinfoPart 报告写法里有没有用户信息；有则给出其后的主机段，用来给修正值。两种写法：
//   - 主机段里有 @ 或它的百分号编码 %40（有字面的 @ 时以它为准）：@ 之后是主机段；
//   - 用户信息里有未编码的斜杠（https://user:pa//ss@host）：主机段里没有 @，但问号或井号之前有 @，
//     而主机段像「用户名:口令」（带着不是合法端口的端口）。这种写法与「主机:端口 加带 @ 的路径」
//     （https://host:abc/v1/k@token）分不清，所以只拒、不给主机段：@ 之后的文本可能是路径，不回显也不进修正值。
//
// 查询、片段、路径里的 @ 不是用户信息（https://host/?mail=u@s3cret 的主机段是 host）。
func userinfoPart(raw string) (host string, has bool) {
	if h, ok := userinfoHost(authoritySegment(raw)); ok {
		return h, true
	}
	if slashyUserinfo(raw) {
		return "", true
	}
	return "", false
}

// slashyUserinfo 报告是不是「用户信息里有未编码的斜杠」的写法：主机段里没有 @、问号或井号之前有 @ 且有斜杠，
// 而主机段像「用户名:口令」——端口不是纯数字，名字不含点（不是一个域名或 IP 字面量）。这时 @ 之前的那段是用户信息，
// 不能当成主机回显或写进修正值。「端口不合法、路径里又有 @」（https://127.0.0.1:70000/v1/k@s3cret）不是这种写法。
func slashyUserinfo(raw string) bool {
	seg := authoritySegment(raw)
	if strings.Contains(seg, "@") {
		return false
	}
	before := raw
	if i := strings.IndexAny(before, "?#"); i >= 0 {
		before = before[:i]
	}
	if !strings.Contains(before, "@") || !strings.Contains(before, "/") {
		return false
	}
	name, port, hasPort, ok := splitHostPort(seg)
	if ok && (!hasPort || isDigits(port)) {
		return false
	}
	return !strings.Contains(name, ".")
}

// userinfoHost 报告主机段里有没有用户信息：字面的 @ 优先，其次是它的百分号编码 %40；有则给出其后的主机段（已解码）。
func userinfoHost(seg string) (host string, has bool) {
	if i := strings.Index(seg, "@"); i >= 0 {
		return seg[i+1:], true
	}
	if j := strings.Index(seg, "%40"); j >= 0 {
		if decoded, err := url.PathUnescape(seg[j+len("%40"):]); err == nil {
			return decoded, true
		}
		return "", true
	}
	return "", false
}

// authoritySegment 给出主机段：有「://」时是它之后、没有时是从头算起，都到第一个斜杠、反斜杠、问号或井号为止。
func authoritySegment(raw string) string {
	s := raw
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if j := strings.IndexAny(s, "/?#\\"); j >= 0 {
		s = s[:j]
	}
	return s
}

// rejectNoScheme 处理没有协议的写法：漏了双斜杠的 https:host、只写了主机名、把用户信息写在了协议的位置，或者别的写法。
func rejectNoScheme(raw string) *domain.Fault {
	head := authoritySegment(raw)
	n := len([]rune(raw))
	if lower := strings.ToLower(head); strings.HasPrefix(lower, "https:") {
		// https:openapi.okx.com 这种写法：冒号后面如果像个主机，就直接给出补上 // 的写法。
		hostport := head[len("https:"):]
		if len(hostport) > 300 {
			return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名过长（至多 253 个字符）", n)
		}
		if !plainHostText(hostport) {
			return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：须写成 https://主机 的形式（漏了 //），请改为 %s",
				n, DefaultBaseURL)
		}
		name, port, _, portOK := splitHostPort(hostport)
		bracketHost := hostport
		if portOK {
			bracketHost = name
		}
		if !bracketsOK(bracketHost) {
			return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名里只允许字母、数字、点、连字符、下划线与 IP 地址", n)
		}
		if !portOK || (port != "" && !plainPort(port)) {
			return baseURLFault("--base-url %q 无效：端口须在 1 至 65535 之间（不带前导零），或不写；请改为 %s",
				domain.CleanText("https://"+name, domain.MaxFragmentBytes), correctedHostport(name))
		}
		return baseURLFault("--base-url %q 无效：须写成 https://主机 的形式（漏了 //），请改为 %s",
			domain.CleanText("https://"+hostport, domain.MaxFragmentBytes), correctedHostport(hostport))
	}
	if len(head) > 300 {
		return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名过长（至多 253 个字符）", n)
	}
	if head != "" && plainHostText(head) {
		// 只写了主机名：这一段就是主机，可以回显；端口不合法时只回显主机（端口位置上的文本可能是口令）。
		echo := head
		name, port, hasPort, ok := splitHostPort(head)
		bracketHost := head
		if ok {
			bracketHost = name
		}
		if !bracketsOK(bracketHost) {
			return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：主机名里只允许字母、数字、点、连字符、下划线与 IP 地址", n)
		}
		if !ok || (hasPort && port != "" && !plainPort(port)) {
			echo = name
		}
		// 方括号写错（缺右方括号）时取不到主机名：不给空回显，按「不回显」的写法报。
		if echo != "" {
			return baseURLFault("--base-url %q 无效：须以 https:// 开头，请改为 %s",
				domain.CleanText(echo, domain.MaxFragmentBytes), correctedHostport(head))
		}
	}
	return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：须以 https:// 开头（如 %s）", n, DefaultBaseURL)
}

// urlRestKind 给出主机段之后的部分是什么：空或单个斜杠返回空串，否则是「路径」「查询」或「片段」。
func urlRestKind(rest string) string {
	if rest == "" || rest == "/" {
		return ""
	}
	r := strings.TrimPrefix(rest, "/")
	switch {
	case strings.HasPrefix(r, "?"):
		return "查询"
	case strings.HasPrefix(r, "#"):
		return "片段"
	}
	return "路径"
}

// splitHostPort 把主机段拆成主机与端口。portOK 为假表示写法本身不对：主机里多出的冒号，或方括号写错的 IPv6 地址。
func splitHostPort(hostport string) (name, port string, hasPort, portOK bool) {
	if strings.HasPrefix(hostport, "[") {
		i := strings.IndexByte(hostport, ']')
		if i < 0 {
			return "", "", false, false
		}
		name, rest := hostport[:i+1], hostport[i+1:]
		if rest == "" {
			return name, "", false, true
		}
		p, ok := strings.CutPrefix(rest, ":")
		if !ok || strings.ContainsAny(p, "[]") {
			return name, "", false, false
		}
		return name, p, true, true
	}
	n, p, hasPort := strings.Cut(hostport, ":")
	if hasPort && (strings.Contains(p, ":") || strings.Contains(p, "]")) {
		return n, "", false, false
	}
	return n, p, hasPort, true
}

// plainHostText 报告主机段是否只由字母、数字、点、连字符、下划线、冒号与方括号组成（且非空）。
func plainHostText(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_' || c == ':' || c == '[' || c == ']':
		default:
			return false
		}
	}
	return true
}

// bracketsOK 报告主机名里的方括号是否成对地包住整个地址（方括号里只有十六进制数字、冒号与点），或者根本没有方括号。
// 含 ] 不含 [、方括号不成对、方括号里是别的东西，都不是合法的主机名。
func bracketsOK(name string) bool {
	if !strings.ContainsAny(name, "[]") {
		return true
	}
	if len(name) < 4 || name[0] != '[' || name[len(name)-1] != ']' {
		return false
	}
	for i := 1; i < len(name)-1; i++ {
		c := name[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F', c == ':' || c == '.':
		default:
			return false
		}
	}
	return true
}

// plainPort 报告端口文本是否是 1 至 65535 之间、不带前导零、不带符号的十进制数（strconv.Atoi 认 +443，所以先看是不是纯数字）。
func plainPort(p string) bool {
	if !isDigits(p) || (len(p) > 1 && p[0] == '0') {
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

// rejectURL 生成用法错误：echo 非空时写「--base-url "<echo>" 无效：…」，否则写「--base-url 无效（值为 n 个字符，不回显）：…」。
// echo 由调用方用校验过的协议与主机拼成。body 是「出了什么错、请改成什么」。
func rejectURL(echo string, n int, format string, a ...any) *domain.Fault {
	if _, host, ok := strings.Cut(echo, "://"); ok && plainHostText(host) {
		return baseURLFault("--base-url %q 无效：%s", domain.CleanText(echo, domain.MaxFragmentBytes), fmt.Sprintf(format, a...))
	}
	return baseURLFault("--base-url 无效（值为 %d 个字符，不回显）：%s", n, fmt.Sprintf(format, a...))
}

// correctedHostport 是修正后的值：主机与（合法的）端口，不带用户信息、路径、查询与片段。端口不合法就不带端口。
// 出口自检：修正值必须是一个只有协议、主机与端口的合法地址，主机段不超过 300 字节；否则给默认端点。
func correctedHostport(hostport string) string {
	name, port, hasPort, ok := splitHostPort(hostport)
	if !ok {
		// 多出的冒号或写错的方括号：取第一段当主机。
		name, port, hasPort = hostport, "", false
		if i := strings.IndexByte(hostport, ':'); i >= 0 {
			name = hostport[:i]
		}
	}
	host := name
	if strings.HasPrefix(host, "[") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	// 主机名超过 253 个字符时 ParseBaseURL 自己也不接受，所以不取它（出口自检的 300 字节拦不住这一段）。
	corr := DefaultBaseURL
	if host != "" && len(host) <= 253 && plainHostText(host) {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		corr = "https://" + host
		if hasPort && port != "" && plainPort(port) {
			corr += ":" + port
		}
	}
	u, err := url.Parse(corr)
	if err != nil || len(corr) > len("https://")+300+6 || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		(strings.Contains(u.Host, "[") && net.ParseIP(u.Hostname()) == nil) ||
		(u.Port() != "" && (!isDigits(u.Port()) || !plainPort(u.Port()))) || len(u.Host) > 300 {
		return DefaultBaseURL
	}
	return corr
}

func baseURLFault(format string, a ...any) *domain.Fault {
	// 出口兜底：用法消息是单行的，外来文本里的控制字符与格式字符都换成 U+FFFD，整条不超过 1024 字节。
	return domain.NewFault(domain.FaultUsage, ReasonBaseURL, "", "%s",
		domain.CleanText(fmt.Sprintf(format, a...), domain.MaxMessageBytes))
}
