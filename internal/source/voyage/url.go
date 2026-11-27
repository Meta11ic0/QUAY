// Package voyage 将 VoyageFeed 的模拟行情转换为历史数据集行。
package voyage

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultBaseURL = "http://127.0.0.1:8787"
	BaseUnit       = "SHARE"
	QuoteUnit      = "SIM"
)

var marketIDPattern = regexp.MustCompile(`^[a-z0-9-]{1,48}$`)
var hostLabelPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// ValidateIDs 校验用于市场路径与标的查询参数的标识。
func ValidateIDs(market, instrument string) error {
	if !marketIDPattern.MatchString(market) {
		return fmt.Errorf("VoyageFeed 的 --market 须为 1–48 个 ASCII 小写字母、数字或连字符")
	}
	if strings.TrimSpace(instrument) == "" || !utf8.ValidString(instrument) || strings.ContainsFunc(instrument, unicode.IsControl) {
		return fmt.Errorf("VoyageFeed 的 --instrument 须为包含标的代码的 UTF-8 文本，且不得含控制字符")
	}
	return nil
}

// ParseBaseURL 只接受 HTTP(S) 协议、主机和可选端口。错误不回显输入，以免暴露用户信息。
func ParseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Opaque != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Host == "" {
		return nil, fmt.Errorf("VoyageFeed 的 --base-url 须为 HTTP(S) 基址，只含主机和可选端口，如 %s", DefaultBaseURL)
	}
	host := u.Hostname()
	bracketed := strings.HasPrefix(u.Host, "[")
	if !validHost(host) || strings.HasSuffix(u.Host, ":") ||
		bracketed != strings.Contains(host, ":") {
		return nil, fmt.Errorf("VoyageFeed 的 --base-url 须有合法的主机和可选端口")
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return nil, fmt.Errorf("VoyageFeed 的 --base-url 端口须为 1–65535")
		}
	}
	u.Path = ""
	return u, nil
}

func validHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}
