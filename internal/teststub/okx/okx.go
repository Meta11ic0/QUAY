// Package okx 提供测试用的 OKX 历史K线协议桩，只被各包的测试文件导入。
//
// 桩是忠实的交易所：持有升序的全量数据，按 after 出页（严格更早、新的在前、至多一页），
// 与请求序号无关；并自己核对每个请求，不符合契约的记进 Bad 并回 400，让错误的请求无法蒙混通过。
// 传输层的故障按全局请求序号写脚本：状态码、头、正文字节、挂起、中断。
package okx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"example.com/quay/internal/clock"
)

// Bar 是桩里的一根 K 线。
type Bar struct {
	MS            int64
	O, H, L, C, V string
	Confirm       string
}

// Lit 是这根 K 线在响应里的字面量。volCcy、volCcyQuote 取 9 位小数，只要求是字符串。
func (b Bar) Lit() string {
	return fmt.Sprintf(`["%d","%s","%s","%s","%s","%s","1.000000001","2.000000002","%s"]`,
		b.MS, b.O, b.H, b.L, b.C, b.V, b.Confirm)
}

// Series 生成 n 根升序的 K 线：每一列的值都随下标不同，任何两列对调都会报出来。
func Series(start int64, n int) []Bar {
	bars := make([]Bar, n)
	for i := range bars {
		bars[i] = Bar{MS: start + int64(i)*60000,
			O: fmt.Sprintf("%d.%02d", 100+i, i), H: fmt.Sprintf("%d.%02d", 101+i, i+1),
			L: fmt.Sprintf("%d.%02d", 99+i, i+2), C: fmt.Sprintf("%d.%02d", 100+i, i+3),
			V: fmt.Sprintf("%d.%08d", i+1, i), Confirm: "1"}
	}
	return bars
}

// PageOf 拼出一页正常的响应正文，行序与参数一致（调用方自己负责新的在前）。
func PageOf(bars ...Bar) string {
	lits := make([]string, len(bars))
	for i, b := range bars {
		lits[i] = b.Lit()
	}
	return `{"code":"0","msg":"","data":[` + strings.Join(lits, ",") + `]}`
}

// Script 是按全局请求序号写好的固定应答，只用于传输层的故障。零值的 Status 当作 200。
type Script struct {
	Status int
	Header map[string]string
	Body   []byte
	// Behavior 是 ""、hang（挂到客户端放弃）、hangBody（写了前缀后挂起）、abort（不回任何字节就中断）、
	// shortBody（写了前缀后中断；Declared 大于 0 时同时声明一个更长的 Content-Length）。
	Behavior string
	Partial  []byte
	Declared int
	// NoDate 去掉服务器自动加的 Date 头，用来造「日期形态而没有 Date 头」的情形。
	NoDate bool
	// BreakCerts 大于 0：应答这一次之后，接下来的 n 条新连接换成一张客户端不受信任的自签证书，
	// 客户端得到真实的证书校验错误；小于 0：一直如此。它对之后的新连接才生效，所以依赖「每次尝试一条新连接」（用 Conns 核对）。
	BreakCerts int
	// RefuseTLS 同理，只是改为拒绝握手。客户端得到的是「remote error: tls: internal error」，
	// 属于普通网络错误，不是证书错误；用来造「还没有成功握手过」的前一次失败。
	RefuseTLS int
}

// ReqLog 是桩记下的一个请求：查询里的 after 与 limit、要在意的请求头、假时钟读数、协议版本。
type ReqLog struct {
	After, Limit, Encoding, Cookie, Auth string
	Connection                           string
	At                                   time.Time
	Proto                                string
}

// Server 是一个桩。字段只在测试的准备阶段写；处理请求时由互斥锁保护。
type Server struct {
	Clock  *clock.Fake
	Bars   []Bar
	Script map[int]Script
	// Perm 是页内行的排列（下标），nil 为原序。
	Perm []int
	// Advance 是处理一次请求把假时钟拨快多少（模拟处理耗时）。
	Advance time.Duration

	mu    sync.Mutex
	reqs  []ReqLog
	bad   []string
	hits  int
	other int
	conns int
	// breakConns、refuseConns 是还要换证书、还要拒绝握手的新连接条数；负数表示不限。
	breakConns  int
	refuseConns int
	// badCert 是不受信任的自签证书，在 New 里生成。
	badCert tls.Certificate
}

// New 建一个桩，持有 bars，时间读数取自 clk。用 StartTLS 启动 httptest 的服务之前，
// 先把 TLS 交给 TLSConfig、把连接计数交给 ConnState（见两者的说明）。
func New(bars []Bar, clk *clock.Fake) *Server {
	s := &Server{Clock: clk, Bars: bars, Script: map[int]Script{}}
	s.badCert = selfSigned()
	return s
}

// TLSConfig 给 httptest 的服务用：客户端受信任的是 httptest 自己的证书（由 StartTLS 补上）；
// 桩的开关打开后，新连接换成本桩的自签证书，或者直接拒绝握手。条数按收到的 ClientHello 计。
func (s *Server) TLSConfig() *tls.Config {
	return &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		// 两个都设了的时候，拒绝握手优先，换证书的条数留给之后的新连接。
		if s.takeConn(&s.refuseConns) {
			return nil, errors.New("stub refuses the handshake")
		}
		if s.takeConn(&s.breakConns) {
			return &tls.Config{Certificates: []tls.Certificate{s.badCert}}, nil
		}
		return nil, nil
	}}
}

// takeConn 报告这条新连接要不要动 TLS；要动的话把剩余条数减一（负数表示不限）。调用方持有 s.mu。
func (s *Server) takeConn(remaining *int) bool {
	if *remaining == 0 {
		return false
	}
	if *remaining > 0 {
		*remaining--
	}
	return true
}

// BreakNext 让接下来的 n 条新连接换证书（n 小于 0 表示一直如此），RefuseNext 同理，只是改为拒绝握手。
// 两者与 Script 里的同名字段效果相同，区别是它们在测试的准备阶段就能设，不必等某一次请求被应答。
func (s *Server) BreakNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.breakConns = n
}

func (s *Server) RefuseNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseConns = n
}

// ConnState 数新建的连接。连接不复用时它等于请求数。
func (s *Server) ConnState(_ net.Conn, state http.ConnState) {
	if state == http.StateNew {
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
	}
}

// Conns 是新建的连接数。
func (s *Server) Conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

// selfSigned 生成一张只给本机地址用的自签证书，任何客户端都不信任它。
func selfSigned() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stub-untrusted"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// page 按 after 出页：严格更早、新的在前、至多 limit 行，再按 Perm 重排。
func (s *Server) page(after int64, limit int) []Bar {
	var out []Bar
	for i := len(s.Bars) - 1; i >= 0 && len(out) < limit; i-- {
		if s.Bars[i].MS < after {
			out = append(out, s.Bars[i])
		}
	}
	if s.Perm != nil {
		orig := append([]Bar(nil), out...)
		for i, p := range s.Perm {
			if i < len(out) {
				out[i] = orig[p]
			}
		}
	}
	return out
}

// ServeHTTP 处理一个请求：先核对并记录，再按脚本或模型应答。打到 /canary 的请求只计数。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/canary" {
		s.mu.Lock()
		s.other++
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	s.hits++
	n := s.hits
	at := s.Clock.Now()
	s.Clock.Advance(s.Advance)
	log := ReqLog{At: at, Proto: r.Proto}
	if r.Method != http.MethodGet || r.URL.Path != "/api/v5/market/history-candles" {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的方法或路径不对: %s %s", n, r.Method, r.URL.Path))
	}
	q := r.URL.Query()
	if len(q) != 4 || q.Get("instId") != "BTC-USDT" || q.Get("bar") != "1m" || !allDigits(q.Get("limit")) || !allDigits(q.Get("after")) {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的查询不对: %s", n, r.URL.RawQuery))
	}
	log.After, log.Limit = q.Get("after"), q.Get("limit")
	log.Encoding, log.Cookie, log.Auth = r.Header.Get("Accept-Encoding"), r.Header.Get("Cookie"), r.Header.Get("Authorization")
	log.Connection = r.Header.Get("Connection")
	if log.Encoding != "identity" || log.Cookie != "" || log.Auth != "" {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的头不对: Accept-Encoding=%q Cookie=%q Authorization=%q", n, log.Encoding, log.Cookie, log.Auth))
	}
	// 连接不复用：HTTP/1.1 上 Go 自动带 Connection: close，HTTP/2 没有这个头。
	if (r.ProtoMajor == 1 && log.Connection != "close") || (r.ProtoMajor == 2 && log.Connection != "") {
		s.bad = append(s.bad, fmt.Sprintf("第 %d 个请求的 Connection 头不对（%s 上得到 %q）", n, r.Proto, log.Connection))
	}
	s.reqs = append(s.reqs, log)
	sc, scripted := s.Script[n]
	if sc.BreakCerts != 0 {
		s.breakConns = sc.BreakCerts
	}
	if sc.RefuseTLS != 0 {
		s.refuseConns = sc.RefuseTLS
	}
	s.mu.Unlock()

	if scripted {
		for k, v := range sc.Header {
			w.Header().Set(k, v)
		}
		if sc.NoDate {
			w.Header()["Date"] = nil
		}
		status := sc.Status
		if status == 0 {
			status = http.StatusOK
		}
		switch sc.Behavior {
		case "hang":
			// 客户端放弃之后直接中止连接：正常返回会让标准库给分块响应收尾，客户端偶尔在本地关连接之前读到
			// 「干净的结尾」（标准库超时后先发 TLS 关闭通知再关连接），一次超时看起来就像正文已收齐。
			select {
			case <-r.Context().Done():
				panic(http.ErrAbortHandler)
			case <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死
			}
			return
		case "abort":
			panic(http.ErrAbortHandler)
		case "hangBody", "shortBody":
			w.Header().Set("Content-Type", "application/json")
			if sc.Behavior == "shortBody" && sc.Declared > 0 {
				w.Header().Set("Content-Length", strconv.Itoa(sc.Declared))
			}
			w.WriteHeader(status)
			w.Write(sc.Partial)
			w.(http.Flusher).Flush()
			if sc.Behavior == "shortBody" {
				panic(http.ErrAbortHandler)
			}
			select {
			case <-r.Context().Done():
				panic(http.ErrAbortHandler)
			case <-time.After(3 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(sc.Body)
		return
	}
	after, _ := strconv.ParseInt(log.After, 10, 64)
	limit, _ := strconv.Atoi(log.Limit)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, PageOf(s.page(after, limit)...))
}

// Afters 是各次请求的 after，按请求顺序。
func (s *Server) Afters() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = r.After
	}
	return out
}

// Starts 是各次请求到达时假时钟的读数。
func (s *Server) Starts() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Time, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = r.At
	}
	return out
}

// Hits 是打到历史 K 线路径的请求次数。
func (s *Server) Hits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits
}

// Bad 是桩记下的、不符合契约的请求。
func (s *Server) Bad() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bad...)
}

// Other 是打到别的路径的次数（重定向的金丝雀）。
func (s *Server) Other() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.other
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
