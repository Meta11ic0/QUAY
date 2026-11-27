package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"example.com/quay/internal/domain"

	"example.com/quay/internal/clock"
	stub "example.com/quay/internal/teststub/okx"
	"example.com/quay/internal/wire"
)

// fetchCLI 经真正的参数解析跑一次 fetch，区间与来源是固定的；extra 接在后面。
// 基址一律先指向 TLS 桩 f：校验一旦被打破，请求也只会打到桩（由调用方断言桩 0 次命中），出不了外网。
// 同一个参数给两次时以最后一个为准，extra 里再写 --base-url 可以覆盖。
func fetchCLI(t *testing.T, f *fenv, extra ...string) (stdout, stderr string, code int) {
	t.Helper()
	var ob, eb bytes.Buffer
	code = runFetch(&ob, &eb, append([]string{"--source", "okx", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z",
		"--base-url", f.srv.URL}, extra...))
	return ob.String(), eb.String(), code
}

// ---- K06：目录类错误（建目录之前；退出 4，两行，不写任何文件）----
//
// 文案沿用 backtest 的写法（RECORD「S4-1 之前的基线」的目录情境表）。原目录、文件、符号链接都不变。
func TestFetchDirectoryErrors(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing")
	filled := filepath.Join(root, "filled")
	file := filepath.Join(root, "a-file")
	dangling := filepath.Join(root, "dangling")
	locked := filepath.Join(root, "locked")
	for _, d := range []string{existing, filled, locked} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(filled, "bars.csv"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	lockedChild := filepath.Join(locked, "ds")
	cases := []struct {
		name, dir, want string
		skip            bool
	}{
		{"目录已存在", existing, "quay fetch: 输出目录已存在: " + existing + "\n请换一个新的目录名（如追加 -2）重试\n", false},
		{"目录里装着东西", filled, "quay fetch: 输出目录已存在: " + filled + "\n请换一个新的目录名（如追加 -2）重试\n", false},
		{"父目录不存在", filepath.Join(root, "nope", "ds"), "quay fetch: 父目录不存在: " + filepath.Join(root, "nope") + "\n请先创建父目录，或改用已存在父目录下的新目录名\n", false},
		{"路径被文件占用", file, "quay fetch: 输出路径已被一个文件占用: " + file + "\n请换一个新的目录名（如追加 -2）重试\n", false},
		{"悬空符号链接", dangling, "quay fetch: 输出路径已存在: " + dangling + "\n请换一个新的目录名（如追加 -2）重试\n", false},
		{"父目录不可写", lockedChild, "quay fetch: 创建输出目录 " + lockedChild + " 失败: mkdir " + lockedChild + ": permission denied\n", os.Geteuid() == 0},
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	// 这些用例都应在建目录之前失败，桩一次也不该被命中。
	f := newFenv(t, fbarsFrom(0, 3), flim())
	t.Cleanup(func() {
		if f.ex.Hits() != 0 {
			t.Errorf("目录类错误发生在发请求之前，桩应 0 次命中: %d", f.ex.Hits())
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.skip {
				t.Skip("root 不受权限位约束，构造不出「父目录不可写」")
			}
			stdout, stderr, code := fetchCLI(t, f, "--out", c.dir)
			if code != 4 || stdout != "" || stderr != c.want {
				t.Errorf("code=%d stdout=%q\n got stderr %q\nwant stderr %q", code, stdout, stderr, c.want)
			}
			if strings.Contains(stderr, "--help") {
				t.Errorf("目录类错误不带 help 尾注: %q", stderr)
			}
		})
	}
	// 原样：目录、文件、符号链接的内容与类型都没有变，也没有多出东西。
	if names := fnames(t, root); strings.Join(names, ",") != "a-file,dangling,existing,filled,locked" {
		t.Errorf("根目录下不应多出任何东西: %v", names)
	}
	if got := fmustRead(t, filepath.Join(filled, "bars.csv")); got != "old" {
		t.Errorf("原目录里的文件不应被改动: %q", got)
	}
	if fi, err := os.Lstat(dangling); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("悬空符号链接应原样保留: %v %v", fi, err)
	}
	if names := fnames(t, existing); len(names) != 0 {
		t.Errorf("已存在的空目录应原样保留: %v", names)
	}
	if fexists(lockedChild) || fexists(filepath.Join(root, "nope")) {
		t.Errorf("失败时不应建任何目录")
	}
}

// ---- K07：用法类（建目录之前；退出 2，两行带 help 尾注，不建目录、不发请求）----
//
// 每种用法错误各一例，文案取自实际输出写在 testdata/fetch/usage.txt。E16 的重跑：每一类基址错误都再带 user:s3cret@
// 跑一遍，断言用户信息不出现在任何输出里。主机名一律用回环地址的 1 号端口，不用真实域名；
// 基址先指向 TLS 桩，结束时断言桩 0 次命中。
func TestFetchUsage(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "ds")
	// 主机名一律用回环地址，不用真实域名：测试里不会有请求发到外网（整个包的代理也指向包内的假代理）。
	plainHost := "127.0.0.1"
	host := "https://" + plainHost
	cases := []struct {
		name   string
		base   string // 自己的 --base-url
		args   []string
		noUser bool // 这一类与基址无关，不做带用户信息的重跑
		skip   bool // 不入黄金（输出很长或每次不同）
	}{
		{name: "okx 用了 http", base: "http://" + plainHost},
		{name: "带用户信息", base: "https://user:s3cret@" + plainHost, noUser: true},
		{name: "端口是 0", base: host + ":0"},
		{name: "端口是 65536", base: host + ":65536"},
		{name: "端口是 70000", base: host + ":70000"},
		{name: "端口不是数字", base: host + ":abc"},
		{name: "端口为空", base: host + ":"},
		{name: "端口带前导零", base: host + ":0443"},
		{name: "主机里多一个冒号", base: host + ":443:443"},
		{name: "没有双斜杠", base: "https:" + plainHost},
		{name: "路径是双斜杠", base: host + "//"},
		{name: "带路径", base: host + "/SECRETPATH"},
		{name: "带查询", base: host + "?a=1&s3cret=1"},
		{name: "末尾单独的问号", base: host + "?"},
		{name: "带片段", base: host + "#s3cret"},
		{name: "缺少主机名", base: "https://:443"},
		{name: "协议不是 https", base: "ftp://" + plainHost},
		{name: "没有写协议", base: plainHost},
		{name: "IPv6 的端口不是数字", base: "https://[::1]:abc"},
		{name: "IPv6 的端口越界", base: "https://[::1]:70000"},
		{name: "IPv6 的端口为空", base: "https://[::1]:"},
		// 安全席的探针：@ 出现在查询、片段、路径里不是用户信息，其后的内容不得回显；百分号编码的用户信息不得回显。
		{name: "查询里有 @", base: host + "/?mail=u@s3cret", noUser: true},
		{name: "片段里有 @", base: host + "/#x@s3cret", noUser: true},
		{name: "路径里有 @", base: host + "/v1/k@s3cret", noUser: true},
		{name: "百分号编码的用户信息", base: "https://user%3As3cret%40" + plainHost, noUser: true},
		{name: "漏了双斜杠且带编码的用户信息", base: "https:user%3As3cret%40" + plainHost, noUser: true},
		{name: "值末尾有换行", base: "https://u:s3cret@host\n", noUser: true},
		{name: "主机里有换行", base: "https://host\n:abc", noUser: true},
		{name: "主机里有双向覆盖字符", base: "https://host\u202E/x", noUser: true},
		{name: "超长的主机名", base: "https://" + strings.Repeat("a", 70000), noUser: true},
		// 协议的位置上不是合法的协议（用户信息、口令、格式字符）：不回显。漏写了 @、用户信息里有斜杠：@ 之前的部分不回显。
		{name: "用户信息写在协议的位置", base: "user:s3cret@https://" + plainHost, noUser: true},
		{name: "令牌写在协议的位置", base: "my-s3cret-token@HTTPS://" + plainHost, noUser: true},
		{name: "口令写在协议的位置", base: "user:pass://" + plainHost, noUser: true},
		{name: "协议里有双向覆盖字符", base: "https\u202e://" + plainHost, noUser: true},
		{name: "协议写了两次", base: "https://https://" + plainHost, noUser: true},
		// 方括号不成对、含 ] 不含 [：不回显，也不给空的回显。
		{name: "主机里只有右方括号", base: "https://]", noUser: true},
		{name: "主机里夹着右方括号", base: "https://a]b", noUser: true},
		{name: "右方括号之后还有端口", base: "https://host]:443", noUser: true},
		{name: "漏了双斜杠且方括号不成对", base: "https:[abc:443", noUser: true},
		{name: "没写协议且方括号不成对", base: "[abc:443", noUser: true},
		{name: "用户信息里有斜杠", base: "https://user:pa//ss@" + plainHost, noUser: true},
		{name: "漏写了 @", base: "https://user:s3cret//" + plainHost, noUser: true},
		{name: "http 加带前导零的端口", base: "http://" + plainHost + ":0443"},
		{name: "带用户信息且端口不是数字", base: "https://u:p@" + plainHost + ":abc"},
		{name: "漏了双斜杠且端口不是数字", base: "https:" + plainHost + ":abc"},
		{name: "漏了双斜杠且带用户信息", base: "https:user:s3cret@" + plainHost, noUser: true},
		// 端口不合法而路径里有 @：不是用户信息，按端口问题报，@ 之后的内容不进修正值。
		{name: "端口越界且路径里有 @", base: host + ":70000/v1/k@s3cret", noUser: true},
		{name: "端口不是数字且路径里有 @", base: host + ":abc/x@y", noUser: true},
		// 带非法 UTF-8 字节的值：不 panic，退 2、两行。
		{name: "带非法 UTF-8 字节", base: "https\xff://", noUser: true},
		{name: "主机段带非法 UTF-8 字节", base: "https://\xc3%40", noUser: true},
		{name: "协议段有两个非法 UTF-8 字节", base: "https\xff\xff://", noUser: true},
		{name: "反斜杠之后的 @", base: "https://host\\@evil.example", noUser: true},
		{name: "--from 早于 1970", noUser: true, args: []string{"--from", "0001-01-01T00:00:00Z"}},
		{name: "--from 在 1969 年", noUser: true, args: []string{"--from", "1969-12-31T23:59:00Z"}},
		{name: "范围超过 31 天", noUser: true, args: []string{"--to", "2025-02-01T00:01:00Z"}},
		{name: "--from 不早于 --to", noUser: true, args: []string{"--from", "2025-01-01T00:03:00Z"}},
		{name: "时刻格式不对", noUser: true, args: []string{"--from", "2025-01-01"}},
		{name: "时刻不对齐分钟", noUser: true, args: []string{"--from", "2025-01-01T00:00:30Z"}},
	}
	raws := []struct {
		name string
		args []string
	}{
		{"缺少 --source", []string{"--out", out, "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z"}},
		{"--source 取值不对", []string{"--source", "okex", "--out", out}},
		{"缺少 --out", []string{"--source", "okx", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z"}},
		{"okx 不支持 --last", []string{"--source", "okx", "--out", out, "--last", "30m", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z"}},
		{"okx 不支持 --market", []string{"--source", "okx", "--out", out, "--market", "x", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z"}},
		{"okx 不支持 --instrument", []string{"--source", "okx", "--out", out, "--instrument", "ETH-USDT", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z"}},
		{"缺少 --from", []string{"--source", "okx", "--out", out, "--to", "2025-01-01T00:03:00Z"}},
		{"缺少 --to", []string{"--source", "okx", "--out", out, "--from", "2025-01-01T00:00:00Z"}},
		{"多了位置参数", []string{"--source", "okx", "--out", out, "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T00:03:00Z", "extra"}},
		{"不认识的参数", []string{"--source", "okx", "--out", out, "--no-such-flag"}},
	}
	f := newFenv(t, fbarsFrom(0, 3), flim())
	var records []string
	// run 跑一次并做公共断言；record 为真时把输出记进黄金（端口先换成占位符）。
	// withDefaults 为真时带上固定的来源与区间（经 fetchCLI）；参数层级的用例测的正是缺参数，不能带，只把基址指向桩。
	run := func(t *testing.T, name string, args []string, record, withDefaults bool) {
		t.Helper()
		var stdout, stderr string
		var code int
		if withDefaults {
			stdout, stderr, code = fetchCLI(t, f, args...)
		} else {
			var ob, eb bytes.Buffer
			// 基址放在最前面：位置参数之后的参数不会被解析。
			code = runFetch(&ob, &eb, append([]string{"--base-url", f.srv.URL}, args...))
			stdout, stderr = ob.String(), eb.String()
		}
		lines := flines(stderr)
		if code != 2 || stdout != "" || len(lines) != 2 || !strings.HasPrefix(lines[0], "quay fetch: ") || lines[1] != "运行 'quay fetch --help' 查看用法。" {
			t.Errorf("%s：应退 2、stdout 为空、stderr 两行且第二行是 help 尾注: code=%d stdout=%q stderr=%q", name, code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "s3cret") || strings.Contains(stdout+stderr, "SECRET") {
			t.Errorf("%s：不得回显用户信息或路径、查询、片段: %q", name, stderr)
		}
		if fexists(out) {
			t.Errorf("%s：用法错误发生在建目录之前", name)
		}
		// 用法消息是单行的：除末尾的换行外没有换行、控制字符与格式字符，整条不超过 1024 字节。
		if strings.Count(stderr, "\n") != 2 || strings.Contains(stderr, "\r") || len(stderr) > domain.MaxMessageBytes {
			t.Errorf("%s：用法错误应恒为两行、不超过 1024 字节: %d 字节", name, len(stderr))
		}
		for _, r := range stderr {
			if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				t.Errorf("%s：stderr 里不应有控制字符或格式字符 %U", name, r)
				break
			}
		}
		if record {
			records = append(records, "=== 用法·"+name+"\n"+stderr)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := []string{"--out", out}
			if c.base != "" {
				args = append(args, "--base-url", c.base)
			}
			run(t, c.name, append(args, c.args...), !c.skip, true)
			if c.noUser {
				return
			}
			// 同一类错误带用户信息再跑一遍：协议检查不得把 user:s3cret@ 回显出来。
			withUser := "user:s3cret@" + c.base
			if i := strings.Index(c.base, "://"); i >= 0 {
				withUser = c.base[:i+3] + "user:s3cret@" + c.base[i+3:]
			}
			run(t, c.name+"（带用户信息）", []string{"--out", out, "--base-url", withUser}, false, true)
		})
	}
	for _, c := range raws {
		t.Run(c.name, func(t *testing.T) { run(t, c.name, c.args, true, false) })
	}
	t.Run("--to 晚于当前时刻", func(t *testing.T) {
		// 这里的时钟是真实的：消息里带着当前时刻，只做结构断言，不入黄金。用例与产品代码各读一次时钟，
		// 调用跨过分钟边界时两者会差一分钟，所以前后各取一次，两个分钟都接受。
		before := time.Now().UTC().Truncate(time.Minute)
		stdout, stderr, code := fetchCLI(t, f, "--out", out, "--from", before.Add(-time.Hour).Format(time.RFC3339), "--to", before.Add(time.Hour).Format(time.RFC3339))
		after := time.Now().UTC().Truncate(time.Minute)
		lines := flines(stderr)
		if code != 2 || stdout != "" || len(lines) != 2 || lines[1] != "运行 'quay fetch --help' 查看用法。" || fexists(out) {
			t.Errorf("未来时刻应退 2、两行、不建目录: code=%d stderr=%q", code, stderr)
		}
		// 「当前时刻」带秒，「请改到」的时刻对齐分钟；后者取自用例前后两次读数之一。
		if !strings.Contains(lines[0], "晚于本机当前时刻 ") || !strings.Contains(lines[0], "（UTC）；只能拉取已结束的区间，请把 --to 改到 ") ||
			!(strings.HasSuffix(lines[0], "请把 --to 改到 "+before.Format("2006-01-02T15:04:05Z")+" 或更早") ||
				strings.HasSuffix(lines[0], "请把 --to 改到 "+after.Format("2006-01-02T15:04:05Z")+" 或更早")) {
			t.Errorf("未来时刻的文案不符: %q", lines[0])
		}
	})
	if f.ex.Hits() != 0 {
		t.Errorf("用法错误发生在发请求之前，桩应 0 次命中: %d", f.ex.Hits())
	}
	fCompareGolden(t, "usage.txt", records)
}

// TestFetchUsageAccepted：合法的基址写法通过校验并到达桩；明文地址在发请求之前就被拒。
func TestFetchBaseURLAccepted(t *testing.T) {
	for _, c := range []struct{ name, raw string }{
		{"大写协议", "HTTPS://%s"},
		{"末尾一个斜杠", "https://%s/"},
		{"带端口", "https://%s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFenv(t, fbarsFrom(0, 3), flim())
			host := strings.TrimPrefix(f.srv.URL, "https://")
			r := f.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = strings.ReplaceAll(c.raw, "%s", host) })
			if r.err != nil || f.ex.Hits() != 1 {
				t.Fatalf("合法的基址应通过校验并到达桩: %s", r.stderr)
			}
			if strings.Contains(r.stdout, "//") {
				t.Errorf("拼接结果不应有双斜杠: %q", r.stdout)
			}
		})
	}
	t.Run("明文地址在发请求之前被拒", func(t *testing.T) {
		var hits int
		plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
		t.Cleanup(plain.Close)
		f := newFenv(t, fbarsFrom(0, 3), flim())
		r := f.run(t, 0, 3, func(in *fetchInput) { in.baseRaw = plain.URL })
		if r.code != 2 || hits != 0 || f.ex.Hits() != 0 || fexists(r.in.out) {
			t.Errorf("okx 只收 https，明文地址发不出请求: code=%d 明文桩 %d 次、TLS 桩 %d 次\n%s", r.code, hits, f.ex.Hits(), r.stderr)
		}
	})
}

// ---- K13：真实二进制的冒烟 ----
//
// 用 go build 编出 bin/quay 的等价物，对着 TLS 桩跑：根证书经 SSL_CERT_FILE 注入；HTTPS_PROXY 指向一个金丝雀，
// 回环地址应直连（金丝雀 0 次）；证据里的发出时刻取自真实时钟，相邻请求不小于 250 毫秒；同一目录再跑一次退 4。
func TestFetchBinarySmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("短模式不编译二进制")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("找不到 go 工具")
	}
	bin := filepath.Join(t.TempDir(), "quay")
	if out, err := exec.Command(goTool, "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("编译二进制: %v\n%s", err, out)
	}
	var smokeEnv []string
	run := func(t *testing.T, args ...string) (stdout, stderr string, code int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), smokeEnv...)
		var ob, eb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &ob, &eb
		err := cmd.Run()
		code = 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return ob.String(), eb.String(), code
	}

	// 601 根、每页 300：三次请求（300、300、1）。请求到达的时刻用真实时钟记在桩的外面。
	var mu sync.Mutex
	var starts []time.Time
	ex := stub.New(nil, clock.NewFake(fNow))
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		mu.Lock()
		starts = append(starts, now)
		mu.Unlock()
		ex.ServeHTTP(w, r)
	}))
	srv.Config.ConnState = ex.ConnState
	srv.TLS = ex.TLSConfig()
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	ex.Bars = fbarSeries(0, 601)
	var canaryHits int
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		canaryHits++
		mu.Unlock()
	}))
	t.Cleanup(canary.Close)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	certFile := filepath.Join(t.TempDir(), "stub-cert.pem")
	if err := os.WriteFile(certFile, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	// NO_PROXY 置空：回环地址直连靠的是标准库对回环地址的内置豁免，不靠 NO_PROXY。
	smokeEnv = []string{"SSL_CERT_FILE=" + certFile, "HTTPS_PROXY=" + canary.URL, "NO_PROXY=", "no_proxy="}

	root := t.TempDir()
	out := filepath.Join(root, "ds")
	stdout, stderr, code := run(t, "fetch", "--source", "okx", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T10:01:00Z",
		"--out", out, "--base-url", srv.URL)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "fetched out=" + out + " source=okx-rest market=SPOT instrument=BTC-USDT from=2025-01-01T00:00:00Z to=2025-01-01T10:01:00Z bars=601 requests=3 retries=0 duplicates_ignored=0 unconfirmed_skipped=0\n"; stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	if n := strings.Count(fmustRead(t, filepath.Join(out, "bars.csv")), "\n") - 1; n != 601 {
		t.Errorf("bars.csv 应有 601 行数据: %d", n)
	}
	// 证据里的发出时刻取自真实时钟（注入时钟在二进制里就是真实时钟），相邻请求不小于 250 毫秒。
	var sent []time.Time
	for i := 1; i <= 3; i++ {
		var meta wire.Meta
		if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(out, "raw", fmt.Sprintf("%04d.meta.json", i)))), &meta); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339Nano, meta.SentAt)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, at)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 3 || canaryHits != 0 || ex.Hits() != 3 || ex.Conns() != 3 || len(ex.Bad()) != 0 {
		t.Errorf("应 3 次请求、3 条连接、金丝雀 0 次、没有不合契约的请求: 到达 %d、金丝雀 %d、命中 %d、连接 %d、%v",
			len(starts), canaryHits, ex.Hits(), ex.Conns(), ex.Bad())
	}
	for i := 1; i < len(sent); i++ {
		if gap := sent[i].Sub(sent[i-1]); gap < 250*time.Millisecond {
			t.Errorf("相邻请求的发出时刻应相隔不小于 250 毫秒: %v（%v）", gap, sent)
		}
	}
	// 同一目录再跑一次：建目录之前就失败，两行，退 4。
	stdout, stderr, code = run(t, "fetch", "--source", "okx", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T10:01:00Z",
		"--out", out, "--base-url", srv.URL)
	if code != 4 || stdout != "" || stderr != "quay fetch: 输出目录已存在: "+out+"\n请换一个新的目录名（如追加 -2）重试\n" {
		t.Errorf("重复目录: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	// 二进制的 help 与 testdata/fetch/help.txt 逐字相同。
	stdout, stderr, code = run(t, "fetch", "--help")
	if code != 0 || stderr != "" || stdout != fmustRead(t, filepath.Join(fGoldenDir, "help.txt")) {
		t.Errorf("二进制的 fetch --help 与黄金文件不符: code=%d stderr=%q\n%s", code, stderr, stdout)
	}
}
