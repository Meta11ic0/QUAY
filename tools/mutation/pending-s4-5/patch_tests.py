#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""S4-5 测试补丁（探针版）：对一份源码副本施加四处补测，每处原串必须恰好出现一次。

用法：python3 -I patch_tests.py <源码目录>
只改测试文件：internal/wire/wire_test.go、internal/source/okx/history_test.go、
internal/source/okx/client_test.go。产品源码不动。
"""
import sys
from pathlib import Path

EDITS = [
    # ---- T18：RFC850 的 GMT 缩写按本机时区取偏移，偏移非零时不采纳 ----
    (
        "internal/wire/wire_test.go",
        '\t"context"\n\t"crypto/x509"\n',
        '\t"context"\n\t"crypto/x509"\n\t"encoding/binary"\n',
    ),
    (
        "internal/wire/wire_test.go",
        '\t"net/http/httptest"\n\t"os"\n\t"reflect"\n',
        '\t"net/http/httptest"\n\t"os"\n\t"os/exec"\n\t"path/filepath"\n\t"reflect"\n',
    ),
    (
        "internal/wire/wire_test.go",
        """	got = ParseRetryAfter(header, date, true, 30*time.Second)
	if got.Kind != RetryAfterTooLong || got.Asked != 31*time.Second {
		t.Fatalf("向上取整后应超过 30 秒上限: %+v", got)
	}
}
""",
        """	got = ParseRetryAfter(header, date, true, 30*time.Second)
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
		t.Fatalf("子进程（TZ 指向偏移非零的 GMT）失败: %v\\n%s", err, out)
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
	return append(b, "GMT\\x00"...)
}
""",
    ),
    # ---- T28：HTTP 200 上的业务码 50011 带过长的 Retry-After 也不重试 ----
    (
        "internal/source/okx/history_test.go",
        """		{"业务码 50011 加 Retry-After 7 秒", withHeader(200).ra("7").raw(`{"code":"50011"}`), true, domain.ReasonUpstreamRateLimited, 7 * time.Second, ""},
""",
        """		{"业务码 50011 加 Retry-After 7 秒", withHeader(200).ra("7").raw(`{"code":"50011"}`), true, domain.ReasonUpstreamRateLimited, 7 * time.Second, ""},
		{"业务码 50011 加 Retry-After 61 秒", withHeader(200).ra("61").raw(`{"code":"50011"}`), false, domain.ReasonUpstreamRateLimited, 0, "Retry-After 要求等待 61 秒，超过 60 秒上限"},
""",
    ),
    (
        "internal/source/okx/client_test.go",
        """	if !strings.Contains(f.Message, "Retry-After 的日期缺少可比的 Date 头，已按退避等待") {
		t.Errorf("消息应注明缺少 Date 头: %s", f.Message)
	}
}
""",
        """	if !strings.Contains(f.Message, "Retry-After 的日期缺少可比的 Date 头，已按退避等待") {
		t.Errorf("消息应注明缺少 Date 头: %s", f.Message)
	}
}

// HTTP 200 上的业务码 50011 带过长的 Retry-After：与 429 上的同样情形一致，立即失败，恰一次请求、不睡。
func TestDownloadBusinessRateLimitWithTooLongRetryAfter(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		r := newRig(t, h2, series(m(0), 3), smallLimits())
		r.ex.Script[1] = script{Header: map[string]string{"Retry-After": "61"}, Body: []byte(`{"code":"50011","msg":"Too Many Requests"}`)}
		res, fault := r.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonUpstreamRateLimited, 3)
		if r.ex.Hits() != 1 || len(r.clock.Slept()) != 0 || !strings.Contains(f.Message, "Retry-After 要求等待 61 秒，超过 60 秒上限；不重试；") {
			t.Errorf("业务码 50011 的 61 秒应立即失败且不睡: 命中 %d、睡眠 %v、消息 %s", r.ex.Hits(), r.clock.Slept(), f.Message)
		}
	})
}
""",
    ),
    # ---- U16：rejectURL 自身的主机字符集门。现在的调用方都先过了门，公开入口只能测到空主机的退化情形；
    # 这道门的本职（主机段里有空格、@、路径时不回显）只有直接调用才测得到 ----
    (
        "internal/source/okx/history_test.go",
        """func TestNumericPortWithAtSignInPath(t *testing.T) {
""",
        """// rejectURL 是回显的最后一道门：主机段里有空格、@、路径或别的字符时，不管调用方怎么传，都不回显。
// 现在的调用方都先校验过主机，经公开入口只能测到空主机那一种退化情形，所以这里直接调用。
func TestRejectURLKeepsHostGate(t *testing.T) {
	for _, echo := range []string{"https://u:s3cret@host", "https://ho st", "https://host/x", "https://host?x=1", "https://", "https://host\\x1b[2J", "host", ""} {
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
""",
    ),
    # ---- U16：空主机而端口不合法时，回显退化成没有主机的地址，不回显 ----
    (
        "internal/source/okx/history_test.go",
        """		{"https://:443", `缺少主机名`},
""",
        """		{"https://:443", `缺少主机名`},
		// 空主机而端口不合法：回显只剩协议，没有可回显的主机。
		{"https://:0", `--base-url 无效（值为 10 个字符，不回显）：端口须在 1 至 65535 之间`},
		{"https://:", `--base-url 无效（值为 9 个字符，不回显）：端口须在 1 至 65535 之间`},
""",
    ),
]


def main() -> int:
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    src = Path(sys.argv[1])
    files: dict[str, str] = {}
    bad = 0
    for rel, old, new in EDITS:
        text = files.get(rel) or (src / rel).read_text(encoding="utf-8")
        n = text.count(old)
        if n != 1:
            print(f"{rel}: 原串出现 {n} 次（应恰好 1 次）: {old[:70]!r}", file=sys.stderr)
            bad += 1
            continue
        files[rel] = text.replace(old, new, 1)
    if bad:
        return 1
    for rel, text in files.items():
        (src / rel).write_text(text, encoding="utf-8")
    print(f"[测试补丁] 已写入 {len(files)} 个文件、{len(EDITS)} 处")
    return 0


if __name__ == "__main__":
    sys.exit(main())
