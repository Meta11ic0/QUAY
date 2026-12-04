package wire

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
)

var (
	baseTime = time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC)
	baseHTTP = "Wed, 25 Nov 2026 22:00:00 GMT"
)

func ra(values []string, hasDate bool, max time.Duration) RetryAfter {
	return ParseRetryAfter(values, baseTime, hasDate, max)
}

// Retry-After 只看第一条头值，不按逗号切分。整数秒与三种 HTTP 日期是合法形态；
// 日期相对同一响应的 Date 头折算，不涉及本机时钟；其余形态忽略。
func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		desc    string
		values  []string
		hasDate bool
		kind    RetryAfterKind
		wait    time.Duration
		asked   time.Duration
	}{
		{"没有这个头", nil, true, RetryAfterNone, 0, 0},
		{"整数秒 5", []string{"5"}, true, RetryAfterSeconds, 5 * time.Second, 0},
		{"整数秒 0", []string{"0"}, true, RetryAfterSeconds, 0, 0},
		{"007 当 7 秒", []string{"007"}, true, RetryAfterSeconds, 7 * time.Second, 0},
		{"首尾的空格与制表符先去掉", []string{"\t 7 \t"}, true, RetryAfterSeconds, 7 * time.Second, 0},
		{"恰 60 秒采用", []string{"60"}, true, RetryAfterSeconds, 60 * time.Second, 0},
		{"61 秒超过上限", []string{"61"}, true, RetryAfterTooLong, 0, 61 * time.Second},
		{"120 秒超过上限", []string{"120"}, true, RetryAfterTooLong, 0, 120 * time.Second},
		{"负数", []string{"-1"}, true, RetryAfterUnrecognized, 0, 0},
		{"带正号", []string{"+5"}, true, RetryAfterUnrecognized, 0, 0},
		{"小数", []string{"5.5"}, true, RetryAfterUnrecognized, 0, 0},
		{"指数", []string{"1e3"}, true, RetryAfterUnrecognized, 0, 0},
		{"字母", []string{"abc"}, true, RetryAfterUnrecognized, 0, 0},
		{"空串", []string{""}, true, RetryAfterUnrecognized, 0, 0},
		{"同一行的逗号值是一个值", []string{"61, 3"}, true, RetryAfterUnrecognized, 0, 0},
		{"中间的空白", []string{"6 1"}, true, RetryAfterUnrecognized, 0, 0},
		{"20 位数字溢出", []string{"99999999999999999999"}, true, RetryAfterTooLong, 0, -1},
		{"恰超出 int64", []string{"9223372036854775808"}, true, RetryAfterTooLong, 0, -1},
		{"能放进 uint64 但超出时长", []string{"18446744073709551"}, true, RetryAfterTooLong, 0, -1},
		{"多个值只取第一个", []string{"7", "120"}, true, RetryAfterSeconds, 7 * time.Second, 0},
		{"日期：RFC1123，差 30 秒", []string{"Wed, 25 Nov 2026 22:00:30 GMT"}, true, RetryAfterDate, 30 * time.Second, 0},
		{"日期：RFC850，差 60 秒", []string{"Wednesday, 25-Nov-26 22:01:00 GMT"}, true, RetryAfterDate, 60 * time.Second, 0},
		{"日期：asctime，差 7 秒", []string{"Wed Nov 25 22:00:07 2026"}, true, RetryAfterDate, 7 * time.Second, 0},
		{"日期：与 Date 相同按 0", []string{baseHTTP}, true, RetryAfterDate, 0, 0},
		{"日期：过去按 0", []string{"Tue, 25 Nov 2026 21:59:00 GMT"}, true, RetryAfterDate, 0, 0},
		{"日期：61 秒超过上限", []string{"Wed, 25 Nov 2026 22:01:01 GMT"}, true, RetryAfterTooLong, 0, 61 * time.Second},
		{"日期：年份 9999 饱和，按超过上限", []string{"Fri, 31 Dec 9999 23:59:59 GMT"}, true, RetryAfterTooLong, 0, -1},
		{"日期：RFC850 的 UTC 缩写也认", []string{"Wednesday, 25-Nov-26 22:00:20 UTC"}, true, RetryAfterDate, 20 * time.Second, 0},
		{"日期：RFC1123 的 UTC 缩写标准库不认", []string{"Wed, 25 Nov 2026 22:00:20 UTC"}, true, RetryAfterUnrecognized, 0, 0},
		{"日期：RFC850 的非 GMT 缩写不认", []string{"Wednesday, 25-Nov-26 22:00:30 PST"}, true, RetryAfterUnrecognized, 0, 0},
		{"日期：RFC1123 的非 GMT 缩写不认", []string{"Wed, 25 Nov 2026 22:00:30 PST"}, true, RetryAfterUnrecognized, 0, 0},
		{"日期：非 GMT 缩写不认", []string{"Wed, 25 Nov 2026 22:00:30 XYZ"}, true, RetryAfterUnrecognized, 0, 0},
		{"日期：数字时区不认", []string{"Wed, 25 Nov 2026 22:00:30 +0000"}, true, RetryAfterUnrecognized, 0, 0},
		{"日期而响应没有 Date 头", []string{"Wed, 25 Nov 2026 22:00:30 GMT"}, false, RetryAfterDateNoHeader, 0, 0},
		{"日期比 Date 晚 10 分钟：超过上限", []string{"Wed, 25 Nov 2026 22:10:00 GMT"}, true, RetryAfterTooLong, 0, 600 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			got := ra(c.values, c.hasDate, 60*time.Second)
			if got.Kind != c.kind || got.Wait != c.wait || got.Asked != c.asked {
				t.Errorf("应得类别 %d、等待 %v、要求 %v；得到类别 %d、等待 %v、要求 %v",
					c.kind, c.wait, c.asked, got.Kind, got.Wait, got.Asked)
			}
		})
	}
	// 上限是参数：同一个值在更大的上限下被采用。
	if got := ra([]string{"90"}, true, 2*time.Minute); got.Kind != RetryAfterSeconds || got.Wait != 90*time.Second {
		t.Errorf("上限为 2 分钟时 90 秒应采用: %+v", got)
	}
	// 回显：净化并截到 64 字节。
	got := ParseRetryAfter([]string{"\x1b[2J" + strings.Repeat("x", 100)}, baseTime, true, time.Minute)
	if got.Kind != RetryAfterUnrecognized || strings.ContainsRune(got.Echo, '\x1b') || len(got.Echo) != domain.MaxRetryAfterEchoBytes {
		t.Errorf("回显应净化并截到 %d 字节: %q", domain.MaxRetryAfterEchoBytes, got.Echo)
	}
}

func TestParseRetryAfterRoundsDateUp(t *testing.T) {
	date := baseTime.Add(750 * time.Millisecond)
	header := []string{baseTime.Add(31 * time.Second).Format(http.TimeFormat)}
	got := ParseRetryAfter(header, date, true, time.Minute)
	if got.Kind != RetryAfterDate || got.Wait != 31*time.Second {
		t.Fatalf("30.25 秒应向上取到 31 秒: %+v", got)
	}
	got = ParseRetryAfter(header, date, true, 30*time.Second)
	if got.Kind != RetryAfterTooLong || got.Asked != 31*time.Second {
		t.Fatalf("向上取整后应超过 30 秒上限: %+v", got)
	}
}

// 偏移检查只在「本机时区里有一个叫 GMT 而偏移非零的缩写」时才可观察：RFC850 的时区记号由标准库按本机时区里
// 同名的缩写取偏移，而 RFC1123 的布局是字面的 GMT，不查本机时区。这样的缩写不能靠机器上的时区数据库来造，
// 所以在子进程里用 TZ 指向自造的时区文件（nonzeroGMTZone）。子进程先证明标准库确实解析出非零偏移，再验证不采纳。
func TestParseRetryAfterNonZeroGMT(t *testing.T) {
	const child = "QUAY_WIRE_TEST_NONZERO_GMT"
	const rfc850 = "Wednesday, 25-Nov-26 22:00:30 GMT"
	if os.Getenv(child) != "" {
		parsed, err := http.ParseTime(rfc850)
		if err != nil {
			t.Fatalf("标准库应能解析 RFC850 日期: %v", err)
		}
		if _, off := parsed.Zone(); off == 0 {
			t.Fatalf("时区夹具未生效：标准库解析出的偏移为 0（TZ=%q）", os.Getenv("TZ"))
		}
		// 先看这一条：它按 +05:30 折算后是 22:00:45Z，与 Date 头差 45 秒，采纳了就会多等 45 秒，最能看出危害。
		if got := ra([]string{"Thursday, 26-Nov-26 03:30:45 GMT"}, true, time.Minute); got.Kind != RetryAfterUnrecognized || got.Wait != 0 {
			t.Fatalf("偏移非零的 GMT 不得采纳（差 45 秒的写法）: %+v", got)
		}
		if got := ra([]string{rfc850}, true, time.Minute); got.Kind != RetryAfterUnrecognized || got.Wait != 0 {
			t.Fatalf("偏移非零的 GMT 不得采纳: %+v", got)
		}
		// UTC 缩写由标准库按字面特判为 UTC（time 包看到值以 UTC 开头就直接认定），不按本机时区取偏移，仍按差值采用。
		if got := ra([]string{"Wednesday, 25-Nov-26 22:00:20 UTC"}, true, time.Minute); got.Kind != RetryAfterDate || got.Wait != 20*time.Second {
			t.Fatalf("UTC 缩写仍应采用: %+v", got)
		}
		return
	}
	tzif := filepath.Join(t.TempDir(), "nonzero-gmt")
	if err := os.WriteFile(tzif, nonzeroGMTZone(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestParseRetryAfterNonZeroGMT$", "-test.timeout=2m")
	cmd.Env = []string{child + "=1", "TZ=" + tzif}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TZ=") && !strings.HasPrefix(kv, child+"=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("子进程（TZ 指向偏移非零的 GMT）失败: %v\n%s", err, out)
	}
}

// nonzeroGMTZone 是最小的 TZif（版本 1）：一个时区类型，缩写 GMT、偏移 +05:30，没有转换时刻。
func nonzeroGMTZone() []byte {
	b := append([]byte(nil), "TZif"...)
	b = append(b, 0) // 版本 1
	b = append(b, make([]byte, 15)...)
	for _, v := range []uint32{0, 0, 0, 0, 1, 4} { // UTC/本地指示、标准/墙钟指示、闰秒、转换时刻、时区类型、缩写字符数
		b = binary.BigEndian.AppendUint32(b, v)
	}
	b = binary.BigEndian.AppendUint32(b, 5*3600+30*60)
	b = append(b, 0, 0) // 不是夏令时；缩写下标
	return append(b, "GMT\x00"...)
}

func TestWaitForRetry(t *testing.T) {
	cases := []struct {
		backoff, retry, throttle, want time.Duration
	}{
		{time.Second, 0, 0, time.Second},
		{time.Second, 5 * time.Second, 0, 5 * time.Second},
		{time.Second, 0, 250 * time.Millisecond, time.Second},
		{100 * time.Millisecond, 0, 250 * time.Millisecond, 250 * time.Millisecond},
		{0, 0, 0, 0},
		{0, -time.Second, -time.Second, 0},
	}
	for _, c := range cases {
		if got := WaitForRetry(c.backoff, c.retry, c.throttle); got != c.want {
			t.Errorf("WaitForRetry(%v, %v, %v) = %v，应为 %v", c.backoff, c.retry, c.throttle, got, c.want)
		}
	}
}

type countingReader struct{ n int }

func (r *countingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'y'
	}
	r.n += len(p)
	return len(p), nil
}

type failReader struct{}

func (failReader) Read(p []byte) (int, error) { return copy(p, "part"), errors.New("boom") }

// 限长读：读到 EOF 或第 limit+1 个字节为止；无穷流只读 limit+1 个字节；读出错时带上已读的字节。
func TestReadBounded(t *testing.T) {
	if b, err := ReadBounded(bytes.NewReader(bytes.Repeat([]byte("x"), 10)), 10); err != nil || len(b) != 10 {
		t.Errorf("恰等于上限应读完: %d %v", len(b), err)
	}
	if b, err := ReadBounded(bytes.NewReader(bytes.Repeat([]byte("x"), 11)), 10); err != nil || len(b) != 11 {
		t.Errorf("多一字节应读到上限加一: %d %v", len(b), err)
	}
	cr := &countingReader{}
	const mib = 1 << 20
	if b, err := ReadBounded(cr, mib); err != nil || len(b) != mib+1 || cr.n > 2*(mib+1) {
		t.Errorf("无穷流只读到上限加一: 读到 %d，向流要了 %d 个字节, %v", len(b), cr.n, err)
	}
	if b, err := ReadBounded(failReader{}, 10); err == nil || string(b) != "part" {
		t.Errorf("读出错应返回错误与已读的字节: %q %v", b, err)
	}
}

func headerKey(i int) string { return fmt.Sprintf("x-k%03d", i) }

// 响应头整理成证据里的样子：键小写排序、同名各值保持顺序、丢弃 set-cookie、净化与截断、条数上限带标记。
func TestNormalizeHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h["Set-Cookie"] = []string{"a=1", "b=2"}
	h.Set("Set-Cookie2", "c=3")
	h["X-Multi"] = []string{"first", "second"}
	h.Set("Date", baseHTTP)
	h.Set("X-Esc", "a\x1b[2Jb")
	h.Set("X-Long", strings.Repeat("v", 513))
	got, truncated := NormalizeHeaders(h)
	want := [][2]string{
		{"content-type", "application/json"},
		{"date", baseHTTP},
		{"x-esc", "a\uFFFD[2Jb"},
		{"x-long", strings.Repeat("v", 509) + "…"},
		{"x-multi", "first"},
		{"x-multi", "second"},
	}
	if truncated || !reflect.DeepEqual(got, want) {
		t.Errorf("整理结果不符 (truncated=%v):\n got %q\nwant %q", truncated, got, want)
	}
	many := http.Header{}
	for i := 0; i < 100; i++ {
		many.Set(headerKey(i), "x")
	}
	if got, truncated := NormalizeHeaders(many); !truncated || len(got) != MaxHeaders {
		t.Errorf("100 个头应只留 %d 条并标记: %d %v", MaxHeaders, len(got), truncated)
	}
	exact := http.Header{}
	for i := 0; i < MaxHeaders; i++ {
		exact.Set(headerKey(i), "x")
	}
	if got, truncated := NormalizeHeaders(exact); truncated || len(got) != MaxHeaders {
		t.Errorf("恰 64 个头不应标记截断: %d %v", len(got), truncated)
	}
	odd := http.Header{}
	odd.Set(strings.Repeat("k", 300), "v")
	if got, _ := NormalizeHeaders(odd); len(got[0][0]) != MaxHeaderNameBytes {
		t.Errorf("超长的键应截到 %d 字节: %d", MaxHeaderNameBytes, len(got[0][0]))
	}
}

// memFS 是记录调用的假文件系统，可在指定路径上失败（错误文本里故意带 ESC，检验净化）。
type memFS struct {
	calls  []string
	data   map[string][]byte
	failAt map[string]bool
}

func (m *memFS) Mkdir(name string) error {
	m.calls = append(m.calls, "mkdir:"+name)
	return nil
}

func (m *memFS) Stat(string) (fs.FileInfo, error) { return nil, os.ErrNotExist }

func (m *memFS) WriteFile(name string, data []byte) error {
	m.calls = append(m.calls, "write:"+name)
	if m.failAt[name] {
		return errors.New("disk\x1b[2J full")
	}
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[name] = append([]byte(nil), data...)
	return nil
}

func (m *memFS) Remove(name string) error {
	m.calls = append(m.calls, "rm:"+name)
	return nil
}

func (m *memFS) RemoveAll(name string) error {
	m.calls = append(m.calls, "remove:"+name)
	return nil
}

func sampleMeta(seq int) Meta {
	return Meta{SchemaVersion: MetaSchemaVersion, Sequence: seq, Page: 1, Attempt: 1, Method: "GET",
		URL: "https://example.test/api?instId=BTC-USDT&bar=1m", SentAt: Stamp(baseTime), ReceivedAt: Stamp(baseTime.Add(time.Millisecond)),
		Proto: "HTTP/2.0", Status: 200, Headers: [][2]string{{"content-type", "application/json"}},
		BodyBytes: 2, BodySHA256: BodySHA([]byte("{}")), BodyComplete: true}
}

// 记录器：先写正文再写 meta；没读到字节不写正文；序号必须连续；写失败是本地读写错误，位置是相对输出目录的路径。
func TestRecorder(t *testing.T) {
	f := &memFS{}
	rec := NewRecorder(f, "/o/ds", clock.NewFake(baseTime))
	if err := rec.Save(sampleMeta(1), []byte("{}")); err != nil {
		t.Fatalf("应成功: %v", err)
	}
	if rec.Next() != 2 {
		t.Errorf("下一个序号应为 2: %d", rec.Next())
	}
	if got, want := strings.Join(f.calls, ","), "write:/o/ds/raw/0001.body,write:/o/ds/raw/0001.meta.json"; got != want {
		t.Errorf("调用序列不符:\n got %s\nwant %s", got, want)
	}
	raw, ok := f.data["/o/ds/raw/0001.meta.json"]
	if !ok {
		t.Fatal("meta 未写出")
	}
	// meta 是严格 JSON，键集与键序固定，整文件是字面期望。
	want := `{
  "schema_version": 1,
  "sequence": 1,
  "page": 1,
  "attempt": 1,
  "method": "GET",
  "url": "https://example.test/api?instId=BTC-USDT&bar=1m",
  "sent_at": "2026-11-25T22:00:00.000Z",
  "received_at": "2026-11-25T22:00:00.001Z",
  "proto": "HTTP/2.0",
  "status": 200,
  "headers": [
    [
      "content-type",
      "application/json"
    ]
  ],
  "headers_truncated": false,
  "body_bytes": 2,
  "body_sha256": "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
  "body_complete": true,
  "error": ""
}
`
	if string(raw) != want {
		t.Errorf("meta 不符:\n got:\n%s\nwant:\n%s", raw, want)
	}
	// 没读到字节：只写 meta。
	f.calls = nil
	if err := rec.Save(sampleMeta(2), nil); err != nil || strings.Join(f.calls, ",") != "write:/o/ds/raw/0002.meta.json" {
		t.Errorf("没有正文时只写 meta: %v %v", err, f.calls)
	}
	var fault *domain.Fault
	// 序号不连续是内部不变量被破坏。
	if err := rec.Save(sampleMeta(5), nil); !errors.As(err, &fault) || fault.Kind != domain.FaultInternal {
		t.Errorf("序号不连续应是内部错误: %v", err)
	}
	// 正文写失败：本地读写错误，位置是相对路径，消息带完整路径与净化后的系统错误。
	f.failAt = map[string]bool{"/o/ds/raw/0003.body": true}
	err := rec.Save(sampleMeta(3), []byte("x"))
	if !errors.As(err, &fault) || fault.Kind != domain.FaultIO || fault.Reason != domain.ReasonOutWrite ||
		fault.Location != "raw/0003.body" || domain.ExitCodeOf(err) != 4 {
		t.Errorf("正文写失败应是 out_write: %+v", fault)
	}
	if err == nil || !strings.HasPrefix(err.Error(), "保存原始证据 /o/ds/raw/0003.body 失败: disk") || strings.ContainsRune(err.Error(), '\x1b') {
		t.Errorf("消息不符: %v", err)
	}
	// meta 写失败：正文已经写出，错误同样如实返回；失败的记录不推进序号。
	f.failAt = map[string]bool{"/o/ds/raw/0003.meta.json": true}
	if err := rec.Save(sampleMeta(3), []byte("x")); !errors.As(err, &fault) || fault.Location != "raw/0003.meta.json" {
		t.Errorf("meta 写失败应点名 meta: %v", err)
	}
	if rec.Next() != 3 {
		t.Errorf("失败的记录不推进序号: %d", rec.Next())
	}
}

func TestStampAndNames(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	if got := Stamp(time.Date(2026, 11, 25, 22, 5, 43, 123_000_000, cst)); got != "2026-11-25T14:05:43.123Z" {
		t.Errorf("时刻应写成 UTC 到毫秒: %s", got)
	}
	if BodyName(7) != "0007.body" || MetaName(1234) != "1234.meta.json" {
		t.Errorf("证据文件名不符: %s %s", BodyName(7), MetaName(1234))
	}
}

// 客户端在一处构造：不做透明解压、响应头上限 64 KiB、不跟随重定向、带每请求超时；注入的根证书池生效。
func TestNewClient(t *testing.T) {
	c := NewClient(nil, 10*time.Second)
	tr, ok := c.Transport.(*http.Transport)
	if !ok || !tr.DisableCompression || !tr.DisableKeepAlives || tr.MaxResponseHeaderBytes != MaxHeaderBytes || c.Timeout != 10*time.Second || c.Jar != nil {
		t.Fatalf("客户端设置不符: %+v", tr)
	}
	var sawEncoding string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		sawEncoding = r.Header.Get("Accept-Encoding")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	if _, err := c.Get(srv.URL + "/plain"); err != nil {
		t.Fatal(err)
	}
	if sawEncoding != "" {
		t.Errorf("客户端自己不应加 Accept-Encoding（由适配器按来源设置）: %q", sawEncoding)
	}
	resp, err := c.Get(srv.URL + "/redir")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/elsewhere" {
		t.Errorf("不应跟随重定向: %d", resp.StatusCode)
	}
	// 超时：服务端挂起超过预算。桩自带兜底，超时失效时用例在 3 秒内失败，不会挂死。
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer slow.Close()
	_, err = NewClient(nil, 100*time.Millisecond).Get(slow.URL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("超时应匹配 context.DeadlineExceeded: %v", err)
	}
	// 注入的根证书池：TLS 桩用它的证书当根，握手通过；换成系统根证书则证书校验失败。
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer tlsSrv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	if _, err := NewClient(pool, 5*time.Second).Get(tlsSrv.URL); err != nil {
		t.Errorf("注入根证书池后应能通过证书校验: %v", err)
	}
	if _, err := NewClient(nil, 5*time.Second).Get(tlsSrv.URL); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("不注入根证书池时系统根证书不认这张证书，应校验失败: %v", err)
	}
}

// 客户端保持标准库的代理行为：测试与生产里「经环境变量指定的代理」这一道保证（cmd/quay 的 TestMain 把它指向假代理）
// 靠的是它；自定义传输若把 Proxy 置空，请求会绕过代理直接出去。
func TestNewClientKeepsProxyFromEnvironment(t *testing.T) {
	tr, ok := NewClient(nil, time.Second).Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("NewClient 的传输应保持标准库的 ProxyFromEnvironment")
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.invalid/", nil)
	if _, err := tr.Proxy(req); err != nil {
		t.Errorf("代理函数应可调用: %v", err)
	}
}
