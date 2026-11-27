package wire

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"time"
)

// MaxHeaderBytes 是整个响应头块的上限。标准库的默认值是 10 MiB，远大于单个正文的上限。
const MaxHeaderBytes = 64 << 10

// NewClient 是全模块唯一的 HTTP 客户端构造点，测试与生产共用，只注入根证书池与每次请求的超时：
//   - 克隆标准库的默认传输，保留它对代理环境变量的默认行为（不写代理配置，也不带凭据）；
//   - 关闭连接复用：复用的连接在对端还没回任何字节就断开时，标准库会自己悄悄重发一次请求，
//     这次重发不经过调用方的节流、计数与存证。每个请求都用新连接，重发就只有调用方自己的那一种；
//   - 不做透明解压，证据里保存的就是线上的字节；
//   - 响应头块超过 MaxHeaderBytes 即拒收；
//   - 不跟随重定向，3xx 原样交给调用方；
//   - 不设 Cookie；证书一律按系统或注入的根证书校验。
//
// roots 为 nil 时用系统的根证书。timeout 是每次请求的总预算，覆盖 DNS、连接、握手、响应头与正文。
// 调用方若给请求挂了更早或相同到期的 context（source/okx 的每次尝试都会这样做），标准库就不再加自己的截止时间，
// 这时超时的错误值是 context deadline exceeded；timeout 只在调用方没挂、或挂得更晚时才生效。
func NewClient(roots *x509.CertPool, timeout time.Duration) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	t.DisableKeepAlives = true
	t.MaxResponseHeaderBytes = MaxHeaderBytes
	if roots != nil {
		t.TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	return &http.Client{
		Transport: t,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
