package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/source/okx"
	stub "example.com/quay/internal/teststub/okx"
	"example.com/quay/internal/wire"
)

// ---- K03：失败矩阵 ----
//
// 每一例两层断言。第一层的期望来自规则，不取自输出（见 fkcheck）：退出码；stdout 为空；stderr 恰三行、没有 help 尾注；
// failure.json 整份与返回的错误值对应，或者按规则不该有；目录名集；桩收到的请求数。另有交叉核对：
// 类别之后紧跟区间（时刻由测试自己格式化）；状态码等于桩脚本里写的；位置与尝试数、行号一致；message 与第 1 行逐字相同；
// 睡眠序列等于假时钟的记录；第 2 行的请求数、字节数、根数等于实际；证据指向与最后一次尝试的 meta 一致、文件存在；
// 每次尝试一条新连接；请求符合契约；写出的先后；G04a（返回值是 *domain.Fault，Kind、原因码、退出码）。
// 第二层是整段字面：三行 stderr 与整份 failure.json 写在 testdata/fetch/failures.txt，定稿取自实际输出（-fetch-update），
// 经产品席逐条过目。

// fk 是矩阵的一例：桩怎么摆、窗口多大、按规则应当得到什么。
type fk struct {
	name   string
	lim    *okx.Limits // nil：flim()
	bars   []stub.Bar  // nil：第 0 分钟起 6 根
	script map[int]stub.Script
	fs     func(s *fspy, out string) // 写失败的注入
	seam   func(in *fetchInput)      // 下载或生成的接缝
	// prep 在桩启动之后、运行之前调用，用来写需要桩地址的脚本。
	prep     func(f *fenv)
	system   bool // 用系统根证书连 TLS 桩（证书校验失败）
	from, to int

	reason      string
	attempts    int // 0 当作 1；noAttempts 为真时才是 0
	noAttempts  bool
	barsN       int
	slept       []time.Duration
	hitsShort   int      // 桩少收到的请求数：在握手阶段就失败的尝试到不了桩
	missingMeta int      // 存证中断后少的 meta 份数（正文可能已经写出）
	noFailure   bool     // failure.json 不该存在（内部错误，或者它自己写不出）
	noRaw       bool     // raw/ 没建成
	extra       []string // 目录里除 raw 与 failure.json 之外另有的名字
	publish     bool     // 失败发生在发布 bars.csv 与 dataset.json 的时候
	writeFail   string   // 注入失败的输出相对路径
	badRow      int      // 注入的坏行序号（从 1 起）
	dataMinute  int      // 冲突或首个缺口所在的分钟
	bodyRefs    []int    // 同键冲突的两个版本所在响应，去重后按先后顺序
}

// fsec 把秒写成睡眠序列。
func fsec(sec ...int) []time.Duration {
	out := make([]time.Duration, len(sec))
	for i, s := range sec {
		out[i] = time.Duration(s) * time.Second
	}
	return out
}

// frepeat 把一段睡眠序列重复 n 次，再接上 tail。
func frepeat(n int, unit []time.Duration, tail ...time.Duration) []time.Duration {
	var out []time.Duration
	for i := 0; i < n; i++ {
		out = append(out, unit...)
	}
	return append(out, tail...)
}

// fsame 把同一份脚本给多次请求。
func fsame(sc stub.Script, ns ...int) map[int]stub.Script {
	m := map[int]stub.Script{}
	for _, n := range ns {
		m[n] = sc
	}
	return m
}

// fbody 是第 1 次请求回这段正文（HTTP 200）。
func fbody(body string) map[int]stub.Script {
	return map[int]stub.Script{1: {Body: []byte(body)}}
}

// fbadRow 是第 i 分钟那根 K 线的行，把第 field 列（从 0 起）换成 value；field 为 -1 时只留前 8 列。
func fbadRow(i, field int, value string) string {
	cols := []string{fmt.Sprint(at(i)), fbar(i).O, fbar(i).H, fbar(i).L, fbar(i).C, fbar(i).V, "1.000000001", "2.000000002", "1"}
	if field == -1 {
		cols = cols[:8]
	} else {
		cols[field] = value
	}
	lits := make([]string, len(cols))
	for j, c := range cols {
		lits[j] = fmt.Sprintf("%q", c)
	}
	return "[" + strings.Join(lits, ",") + "]"
}

// fbadBody 用逐行的字面量拼一页的正文。
func fbadBody(lits ...string) []byte {
	return []byte(`{"code":"0","msg":"","data":[` + strings.Join(lits, ",") + `]}`)
}

// fbadPage 是第 1 次请求回一页由逐行字面量拼成的正文。
func fbadPage(lits ...string) map[int]stub.Script {
	return map[int]stub.Script{1: {Body: fbadBody(lits...)}}
}

// fvalid 是一页正常的响应（第 3、2、1 分钟）。
const fvalid = `{"code":"0","msg":"","data":[["1735689780000","100.03","101.04","99.05","100.06","4.00000003","1.000000001","2.000000002","1"],["1735689720000","100.02","101.03","99.04","100.05","3.00000002","1.000000001","2.000000002","1"],["1735689660000","100.01","101.02","99.03","100.04","2.00000001","1.000000001","2.000000002","1"]]}`

// fpad 是一段超过给定上限的合法 JSON 正文。
func fpad(n int) []byte {
	return []byte(`{"code":"0","data":[],"pad":"` + strings.Repeat("x", n) + `"}`)
}

func flimit(f func(*okx.Limits)) *okx.Limits {
	lim := flim()
	f(&lim)
	return &lim
}

var (
	f429 = stub.Script{Status: http.StatusTooManyRequests, Body: []byte(`{"code":"50011","msg":"Too Many Requests"}`)}
	f502 = stub.Script{Status: http.StatusBadGateway, Body: []byte(`<html>oops</html>`)}
)

// fbudgetScript 给「每页一根、429 三次后成功」的序列写脚本：ok 报告真的成功的序号，其余都是 429。
func fbudgetScript(n int, ok func(seq int) bool) map[int]stub.Script {
	m := map[int]stub.Script{}
	for i := 1; i <= n; i++ {
		if !ok(i) {
			m[i] = f429
		}
	}
	return m
}

func fmatrix() []fk {
	const (
		net       = domain.ReasonUpstreamNetwork
		timeout   = domain.ReasonUpstreamTimeout
		truncated = domain.ReasonUpstreamBodyTruncated
		ratelimit = domain.ReasonUpstreamRateLimited
		httpStat  = domain.ReasonUpstreamHTTP
	)
	// 每页四次尝试：三次重试 1、2、4 秒，成功之后翻页前补足 250 毫秒。
	pageUnit := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 250 * time.Millisecond}
	// 短超时：每次尝试真等 250 毫秒，四次的墙钟是 1 秒。
	short := func(l *okx.Limits) { l.RequestTimeout = 250 * time.Millisecond }
	rawMkdirFails := func(s *fspy, out string) {
		s.failMkdir = func(name string) error {
			if name == filepath.Join(out, "raw") {
				return &os.PathError{Op: "mkdir", Path: name, Err: syscall.ENOSPC}
			}
			return nil
		}
	}
	cases := []fk{
		// ---- 限流 ----
		{name: "429 耗尽", reason: ratelimit, attempts: 4, slept: fsec(1, 2, 4), script: fsame(f429, 1, 2, 3, 4)},
		{name: "429 加 Retry-After 5 秒", reason: ratelimit, attempts: 4, slept: fsec(5, 5, 5),
			script: fsame(stub.Script{Status: 429, Header: map[string]string{"Retry-After": "5"}, Body: []byte(`{}`)}, 1, 2, 3, 4)},
		{name: "429 加 Retry-After 日期", reason: ratelimit, attempts: 4, slept: fsec(30, 30, 30),
			script: fsame(stub.Script{Status: 429, Header: map[string]string{"Retry-After": "Wed, 25 Nov 2026 22:00:30 GMT",
				"Date": "Wed, 25 Nov 2026 22:00:00 GMT"}, Body: []byte(`{}`)}, 1, 2, 3, 4)},
		{name: "429 加 Retry-After 无法识别", reason: ratelimit, attempts: 4, slept: fsec(1, 2, 4),
			script: fsame(stub.Script{Status: 429, Header: map[string]string{"Retry-After": "abc"}, Body: []byte(`{}`)}, 1, 2, 3, 4)},
		{name: "429 加 Retry-After 日期缺 Date 头", reason: ratelimit, attempts: 4, slept: fsec(1, 2, 4),
			script: fsame(stub.Script{Status: 429, NoDate: true, Header: map[string]string{"Retry-After": "Wed, 25 Nov 2026 22:00:30 GMT"},
				Body: []byte(`{}`)}, 1, 2, 3, 4)},
		{name: "429 加 Retry-After 超过 60 秒", reason: ratelimit,
			script: map[int]stub.Script{1: {Status: 429, Header: map[string]string{"Retry-After": "120"}, Body: []byte(`{}`)}}},
		{name: "429 加 Retry-After 日期超过 60 秒", reason: ratelimit,
			script: map[int]stub.Script{1: {Status: 429, Header: map[string]string{"Retry-After": "Wed, 25 Nov 2026 22:01:01 GMT",
				"Date": "Wed, 25 Nov 2026 22:00:00 GMT"}, Body: []byte(`{}`)}}},
		{name: "429 加 Retry-After 超出可表示范围", reason: ratelimit,
			script: map[int]stub.Script{1: {Status: 429, Header: map[string]string{"Retry-After": "9223372036854775808"}, Body: []byte(`{}`)}}},
		{name: "业务码 50011 耗尽", reason: ratelimit, attempts: 4, slept: fsec(1, 2, 4),
			script: fsame(stub.Script{Body: []byte(`{"code":"50011","msg":"System busy"}`)}, 1, 2, 3, 4)},
		{name: "业务码 50011 加 data 不是数组", reason: ratelimit, attempts: 4, slept: fsec(1, 2, 4),
			script: fsame(stub.Script{Body: []byte(`{"code":"50011","msg":"x","data":{}}`)}, 1, 2, 3, 4)},
		// ---- HTTP 状态 ----
		{name: "502 耗尽", reason: httpStat, attempts: 4, slept: fsec(1, 2, 4), script: fsame(f502, 1, 2, 3, 4)},
		{name: "5xx 混合耗尽", reason: httpStat, attempts: 4, slept: fsec(1, 2, 4),
			script: map[int]stub.Script{1: {Status: 500, Body: []byte(`{}`)}, 2: {Status: 502, Body: []byte(`{}`)},
				3: {Status: 503, Body: []byte(`{}`)}, 4: {Status: 504, Body: []byte(`{}`)}}},
		// 开发席点名的三个序列：最后一次是 5xx，但草稿不是按状态归类的（读正文超时、累计上限），或者带着过长的 Retry-After。
		{name: "502 三次后 503 读正文超时", reason: timeout, attempts: 4, slept: fsec(1, 2, 4), lim: flimit(short),
			script: map[int]stub.Script{1: f502, 2: f502, 3: f502, 4: {Status: 503, Behavior: "hangBody", Partial: []byte(`{"code":"0","data":[`)}}},
		{name: "502 之后 503 带过长的 Retry-After", reason: httpStat, attempts: 2, slept: fsec(1),
			script: map[int]stub.Script{1: f502, 2: {Status: 503, Header: map[string]string{"Retry-After": "120"}, Body: []byte(`{}`)}}},
		{name: "502 之后 503 的正文耗尽累计上限", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 2, slept: fsec(1),
			lim: flimit(func(l *okx.Limits) { l.MaxTotalBytes = 300 }), script: map[int]stub.Script{1: f502, 2: {Status: 503, Body: fpad(500)}}},
		{name: "混合序列耗尽", reason: httpStat, attempts: 4, slept: fsec(1, 2, 4), lim: flimit(short),
			// v4 第二节点名的序列：超时、502、截断、502。中间夹着别的失败，写「最后一次为」。
			script: map[int]stub.Script{1: {Behavior: "hang"}, 2: {Status: 502, Body: []byte(`{}`)},
				3: {Behavior: "shortBody", Declared: 5000, Partial: []byte(`{"code":"0","data":[["1"`)}, 4: {Status: 502, Body: []byte(`{}`)}}},
		{name: "503 加 Retry-After 7 秒", reason: httpStat, attempts: 4, slept: fsec(7, 7, 7),
			script: fsame(stub.Script{Status: 503, Header: map[string]string{"Retry-After": "7"}, Body: []byte(`{}`)}, 1, 2, 3, 4)},
		{name: "503 加 Retry-After 超过 60 秒", reason: httpStat,
			script: map[int]stub.Script{1: {Status: 503, Header: map[string]string{"Retry-After": "120"}, Body: []byte(`{}`)}}},
		{name: "400", reason: httpStat, script: map[int]stub.Script{1: {Status: 400, Body: []byte(`{}`)}}},
		{name: "403", reason: httpStat, script: map[int]stub.Script{1: {Status: 403, Body: []byte(`{}`)}}},
		{name: "404", reason: httpStat, script: map[int]stub.Script{1: {Status: 404, Body: []byte(`{}`)}}},
		{name: "204", reason: httpStat, script: map[int]stub.Script{1: {Status: 204}}},
		// 重定向的目标指向桩自己的金丝雀路径：quay 不跟随重定向（金丝雀 0 次，见公共断言）；就算跟随了也出不了外网。
		{name: "301 重定向", reason: httpStat,
			prep: func(f *fenv) {
				f.ex.Script[1] = stub.Script{Status: 301, Header: map[string]string{"Location": f.srv.URL + "/canary"}, Body: []byte(`{}`)}
			}},
		{name: "业务错误", reason: domain.ReasonUpstreamBusiness, script: fbody(`{"code":"51001","msg":"instrument does not exist"}`)},
		// ---- 网络、超时、截断、证书 ----
		{name: "超时耗尽", reason: timeout, attempts: 4, slept: fsec(1, 2, 4), lim: flimit(short),
			script: fsame(stub.Script{Behavior: "hang"}, 1, 2, 3, 4)},
		{name: "读正文超时耗尽", reason: timeout, attempts: 4, slept: fsec(1, 2, 4), lim: flimit(short),
			script: fsame(stub.Script{Behavior: "hangBody", Partial: []byte(`{"code":"0","data":[`)}, 1, 2, 3, 4)},
		{name: "断连耗尽", reason: net, attempts: 4, slept: fsec(1, 2, 4), script: fsame(stub.Script{Behavior: "abort"}, 1, 2, 3, 4)},
		{name: "证书校验失败", system: true, reason: net, hitsShort: 1},
		{name: "证书校验失败·此前握手成功过", reason: net, attempts: 5, barsN: 3, hitsShort: 4,
			slept: []time.Duration{fd(250), fd(1000), fd(2000), fd(4000)}, lim: flimit(func(l *okx.Limits) { l.PageLimit = 3 }),
			bars: fbarsFrom(0, 6), to: 6, script: map[int]stub.Script{1: {Body: fpage(fbar(5), fbar(4), fbar(3)), BreakCerts: -1}}},
		{name: "传输层截断耗尽", reason: truncated, attempts: 4, slept: fsec(1, 2, 4),
			script: fsame(stub.Script{Behavior: "shortBody", Declared: 5000, Partial: []byte(`{"code":"0","data":[["1"`)}, 1, 2, 3, 4)},
		{name: "JSON 层截断", reason: truncated, script: fbody(`{"code":"0","data":[["1"`)},
		// ---- 无法解析（都是一次尝试、不重试） ----
		{name: "空正文", reason: domain.ReasonUpstreamBadResponse, script: map[int]stub.Script{1: {}}},
		{name: "纯空白", reason: domain.ReasonUpstreamBadResponse, script: fbody("  \n\t")},
		{name: "不是 JSON", reason: domain.ReasonUpstreamBadResponse, script: fbody("<html>oops</html>")},
		{name: "带 BOM", reason: domain.ReasonUpstreamBadResponse, script: fbody("\ufeff" + fvalid)},
		{name: "JSON 之后还有内容", reason: domain.ReasonUpstreamBadResponse, script: fbody(fvalid + "]")},
		{name: "顶层不是对象", reason: domain.ReasonUpstreamBadResponse, script: fbody("[]")},
		{name: "重复的键 code", reason: domain.ReasonUpstreamBadResponse, script: fbody(`{"code":"0","code":"0","data":[]}`)},
		{name: "出现 null", reason: domain.ReasonUpstreamBadResponse, script: fbody("null")},
		{name: "嵌套超过 32 层", reason: domain.ReasonUpstreamBadResponse, script: fbody(strings.Repeat("[", 33))},
		{name: "缺少 code", reason: domain.ReasonUpstreamBadResponse, script: fbody(`{"data":[]}`)},
		{name: "code 不是字符串", reason: domain.ReasonUpstreamBadResponse, script: fbody(`{"code":0,"data":[]}`)},
		{name: "缺少 data", reason: domain.ReasonUpstreamBadResponse, script: fbody(`{"code":"0"}`)},
		{name: "data 不是数组", reason: domain.ReasonUpstreamBadResponse, script: fbody(`{"code":"0","data":{}}`)},
		{name: "Content-Encoding", reason: domain.ReasonUpstreamBadResponse,
			script: map[int]stub.Script{1: {Header: map[string]string{"Content-Encoding": "gzip"}, Body: []byte{0x1f, 0x8b, 1, 2, 3}}}},
		// ---- 分页与其他上游 ----
		{name: "条数超限", reason: domain.ReasonUpstreamRowsOverLimit,
			script: fbadPage(strings.TrimSuffix(strings.Repeat(fbar(0).Lit()+",", 301), ","))},
		{name: "301 行且首行是坏行", reason: domain.ReasonUpstreamRowsOverLimit,
			script: fbadPage(fbadRow(1, -1, ""), strings.TrimSuffix(strings.Repeat(fbar(0).Lit()+",", 300), ","))},
		{name: "游标停滞", reason: domain.ReasonUpstreamPageStalled, script: fbody(string(fpage(fbar(4), fbar(3))))},
		{name: "首页为空", reason: domain.ReasonUpstreamEmptyPage, script: fbody(string(fempty))},
		{name: "首页为空但发生在重试之后", reason: domain.ReasonUpstreamEmptyPage, attempts: 2, slept: fsec(1),
			script: map[int]stub.Script{1: f429, 2: {Body: fempty}}},
		{name: "第 2 页为空", reason: domain.ReasonUpstreamEmptyPage, attempts: 2, barsN: 3, slept: []time.Duration{fd(250)},
			lim: flimit(func(l *okx.Limits) { l.PageLimit = 3 }), bars: fbarsFrom(0, 6), to: 6,
			script: map[int]stub.Script{2: {Body: fempty}}},
		{name: "单响应超限", reason: domain.ReasonUpstreamBodyTooLarge, lim: flimit(func(l *okx.Limits) { l.MaxBodyBytes = 1024 }),
			script: map[int]stub.Script{1: {Body: fpad(2000)}}},
		{name: "单响应超限·默认上限", reason: domain.ReasonUpstreamBodyTooLarge,
			script: map[int]stub.Script{1: {Body: fpad(8<<20 + 1)}}},
		{name: "累计上限·503 的正文耗尽", reason: domain.ReasonUpstreamBudgetExceeded,
			lim: flimit(func(l *okx.Limits) { l.MaxTotalBytes = 1024 }), script: map[int]stub.Script{1: {Status: 503, Body: fpad(2000)}}},
		{name: "累计上限·200 的正文耗尽", reason: domain.ReasonUpstreamBudgetExceeded,
			lim: flimit(func(l *okx.Limits) { l.MaxTotalBytes = 1024 }), script: map[int]stub.Script{1: {Body: fpad(2000)}}},
		// ---- 尝试次数上限：最后一次本该重试而没发成 ----
		{name: "尝试次数上限·待重试的是 502", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 2, slept: fsec(1),
			lim: flimit(func(l *okx.Limits) { l.MaxAttempts = 2 }), script: fsame(f502, 1, 2)},
		{name: "尝试次数上限·待重试的是截断", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 2, slept: fsec(1),
			lim:    flimit(func(l *okx.Limits) { l.MaxAttempts = 2 }),
			script: fsame(stub.Script{Behavior: "shortBody", Declared: 5000, Partial: []byte(`{"code":"0","data":[["1"`)}, 1, 2)},
		{name: "尝试次数上限·待重试的是超时", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 2, slept: fsec(1),
			lim: flimit(func(l *okx.Limits) { l.MaxAttempts = 2; short(l) }), script: fsame(stub.Script{Behavior: "hang"}, 1, 2)},
		// ---- 尝试次数上限：每页一根，50 页恰好 200 次 ----
		{name: "尝试次数上限·第 200 次不是失败点", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 200, barsN: 50,
			slept: append(frepeat(49, pageUnit), fsec(1, 2, 4)...), lim: flimit(func(l *okx.Limits) { l.PageLimit = 1 }),
			bars: fbarsFrom(0, 51), to: 51, script: fbudgetScript(200, func(i int) bool { return i%4 == 0 })},
		{name: "尝试次数上限·第 200 次是待重试的失败", reason: domain.ReasonUpstreamBudgetExceeded, attempts: 200, barsN: 50,
			slept: append(frepeat(49, pageUnit), time.Second, fd(250), time.Second),
			lim:   flimit(func(l *okx.Limits) { l.PageLimit = 1 }), bars: fbarsFrom(0, 51), to: 51,
			script: fbudgetScript(200, func(i int) bool { return (i%4 == 0 && i <= 196) || i == 198 })},
		// ---- 数据契约 ----
		{name: "坏行·字段数不是 9", reason: domain.ReasonDataBadRow, badRow: 2,
			script: fbadPage(fbar(2).Lit(), fbadRow(1, -1, ""), fbar(0).Lit())},
		{name: "坏行·元素不是字符串", reason: domain.ReasonDataBadRow, badRow: 2,
			script: fbadPage(fbar(2).Lit(), strings.Replace(fbar(1).Lit(), `"`+fmt.Sprint(at(1))+`"`, fmt.Sprint(at(1)), 1), fbar(0).Lit())},
		{name: "坏行·价格不是数字", reason: domain.ReasonDataBadRow, badRow: 2, script: fbadPage(fbar(2).Lit(), fbadRow(1, 1, "abc"), fbar(0).Lit())},
		{name: "坏行·confirm 不是 0 或 1", reason: domain.ReasonDataBadRow, badRow: 2, script: fbadPage(fbar(2).Lit(), fbadRow(1, 8, "2"), fbar(0).Lit())},
		{name: "坏行·高低关系不成立", reason: domain.ReasonDataBadRow, badRow: 2, script: fbadPage(fbar(2).Lit(), fbadRow(1, 2, "98.00"), fbar(0).Lit())},
		{name: "坏行且游标停滞", reason: domain.ReasonDataBadRow, badRow: 1, script: fbadPage(fbadRow(4, 1, "abc"), fbar(4).Lit(), fbar(3).Lit())},
		{name: "502 后游标停滞", reason: domain.ReasonUpstreamPageStalled, attempts: 2, slept: fsec(1),
			script: map[int]stub.Script{1: f502, 2: {Body: fpage(fbar(4), fbar(3))}}},
		{name: "坏行出现在重试之后", reason: domain.ReasonDataBadRow, badRow: 2, attempts: 2, slept: fsec(1),
			script: map[int]stub.Script{1: f502, 2: {Body: fbadBody(fbar(2).Lit(), fbadRow(1, -1, ""), fbar(0).Lit())}}},
		{name: "同键冲突·同一页", reason: domain.ReasonDataConflict, dataMinute: 1, bodyRefs: []int{1}, barsN: 3,
			script: fbadPage(fbar(2).Lit(), fbarAlt(1).Lit(), fbar(0).Lit(), fbar(1).Lit())},
		{name: "同键冲突·跨页", reason: domain.ReasonDataConflict, dataMinute: 3, bodyRefs: []int{1, 2}, attempts: 2, barsN: 5, slept: []time.Duration{fd(250)},
			lim: flimit(func(l *okx.Limits) { l.PageLimit = 3 }), to: 6,
			script: map[int]stub.Script{1: {Body: fpage(fbar(5), fbar(4), fbar(3))}, 2: {Body: fpage(fbar(2), fbar(0), fbarAlt(3))}}},
		{name: "缺分钟·首段", reason: domain.ReasonDataGap, dataMinute: 1, barsN: 3, bars: []stub.Bar{fbar(0), fbar(2), fbar(3), fbar(4)}, from: 1, to: 5},
		{name: "缺分钟·首段因未确认", reason: domain.ReasonDataGap, dataMinute: 0, barsN: 4, bars: []stub.Bar{funconfirmed(0), fbar(1), fbar(2), fbar(3), fbar(4)}, to: 5},
		{name: "缺分钟·尾段", reason: domain.ReasonDataGap, dataMinute: 5, barsN: 5, bars: fbarsFrom(0, 5), to: 6},
		{name: "缺分钟·尾段因未确认", reason: domain.ReasonDataGap, dataMinute: 5, barsN: 5, bars: append(fbarsFrom(0, 5), funconfirmed(5)), to: 6},
		{name: "缺分钟·中间一段", reason: domain.ReasonDataGap, dataMinute: 2, barsN: 4, bars: []stub.Bar{fbar(0), fbar(1), fbar(3), fbar(4)}, to: 5},
		{name: "缺分钟·多段", reason: domain.ReasonDataGap, dataMinute: 1, barsN: 3, bars: []stub.Bar{fbar(0), fbar(2), fbar(4)}, to: 5},
		{name: "缺分钟·多段含尾段", reason: domain.ReasonDataGap, dataMinute: 1, barsN: 2, bars: []stub.Bar{fbar(0), fbar(2)}, to: 5},
		// 首尾两段都缺：窗口两端各放一根未确认的 K 线，翻页才能到达 --from。
		{name: "缺分钟·多段含首段和尾段", reason: domain.ReasonDataGap, dataMinute: 0, barsN: 1,
			bars: []stub.Bar{funconfirmed(0), fbar(2), funconfirmed(4)}, to: 5},
		{name: "缺分钟·整个区间未确认", reason: domain.ReasonDataGap, dataMinute: 0, barsN: 0,
			bars: []stub.Bar{funconfirmed(0), funconfirmed(1), funconfirmed(2)}, to: 3},
		// ---- 本地写入失败 ----
		{name: "raw 建不出来", reason: domain.ReasonOutWrite, noAttempts: true, noRaw: true, hitsShort: 0, fs: rawMkdirFails},
		{name: "存证失败·写正文", reason: domain.ReasonOutWrite, missingMeta: 1, writeFail: "raw/0001.body",
			script: map[int]stub.Script{1: f429}},
		{name: "存证失败·写 meta", reason: domain.ReasonOutWrite, attempts: 2, barsN: 3, missingMeta: 1, slept: []time.Duration{fd(250)},
			lim: flimit(func(l *okx.Limits) { l.PageLimit = 3 }), bars: fbarsFrom(0, 6), to: 6, writeFail: "raw/0002.meta.json"},
		{name: "存证失败且 failure.json 写不出", reason: domain.ReasonOutWrite, missingMeta: 1, noFailure: true,
			script: map[int]stub.Script{1: f429}, writeFail: "raw/0001.body"},
		{name: "写 bars.csv 失败", reason: domain.ReasonOutWrite, barsN: 3, publish: true, writeFail: "bars.csv"},
		{name: "写 dataset.json 失败", reason: domain.ReasonOutWrite, barsN: 3, publish: true, writeFail: "dataset.json"},
		{name: "写 dataset.json 失败且删 bars.csv 失败", reason: domain.ReasonOutWrite, barsN: 3, extra: []string{"bars.csv"},
			publish: true, writeFail: "dataset.json", fs: func(s *fspy, _ string) {
				s.failRemove = &os.PathError{Op: "remove", Path: "bars.csv", Err: syscall.EPERM}
			}},
		{name: "failure.json 写不出", reason: httpStat, noFailure: true, script: map[int]stub.Script{1: {Status: 403, Body: []byte(`{}`)}},
			fs: func(s *fspy, _ string) { s.failWrite = fbasename("failure.json") }},
		{name: "raw 建不出来且 failure.json 写不出", reason: domain.ReasonOutWrite, noAttempts: true, noRaw: true, noFailure: true,
			fs: func(s *fspy, out string) {
				rawMkdirFails(s, out)
				s.failWrite = fbasename("failure.json")
			}},
		// ---- 内部错误（E7）：退 4，不写 failure.json ----
		{name: "内部错误·生成步骤返回普通错误", reason: domain.ReasonEngineInvariant, barsN: 3,
			seam: func(in *fetchInput) {
				in.build = func(dataset.BuildInput) (dataset.BuildFiles, error) {
					return dataset.BuildFiles{}, errors.New("boom \x1b[2J")
				}
			}},
		{name: "内部错误·原因码不在封闭清单内", reason: domain.ReasonEngineInvariant, noAttempts: true,
			seam: func(in *fetchInput) {
				in.download = func(okx.Input) (*okx.Result, *domain.Fault) {
					return nil, &domain.Fault{Kind: domain.FaultUpstream, Reason: "mystery_code", Message: "x"}
				}
			}},
		{name: "内部错误·下载没有返回结果", reason: domain.ReasonEngineInvariant, noAttempts: true,
			seam: func(in *fetchInput) {
				in.download = func(okx.Input) (*okx.Result, *domain.Fault) { return nil, nil }
			}},
	}
	return cases
}

// fbarAlt 是第 i 分钟那根 K 线的另一个版本（收盘不同，仍在高低之间），用来造同键冲突。
func fbarAlt(i int) stub.Bar {
	b := fbar(i)
	b.C = b.O
	return b
}

// ---- 第一层：按规则的断言 ----

// fkindOf 按规则给出原因码所属的类别：上游、数据、本地写入、内部。
func fkindOf(reason string) domain.FaultKind {
	switch {
	case strings.HasPrefix(reason, "upstream_"):
		return domain.FaultUpstream
	case strings.HasPrefix(reason, "data_"):
		return domain.FaultInput
	case reason == domain.ReasonOutWrite:
		return domain.FaultIO
	}
	return domain.FaultInternal
}

// fEvidenceStatsRe 是存证中断时第 2 行里的请求数、根数与已完成证据的字节数。
var fEvidenceStatsRe = regexp.MustCompile(`已发出 (\d+) 次请求，已取得 (\d+) 根；raw/ 的证据不完整，共 (\d+) 字节`)

// fcodeOf 是类别的退出码：数据 2、上游 3、其余 4。
func fcodeOf(kind domain.FaultKind) int {
	return map[domain.FaultKind]int{domain.FaultUsage: 2, domain.FaultInput: 2, domain.FaultUpstream: 3, domain.FaultIO: 4, domain.FaultInternal: 4}[kind]
}

// fheadOf 是各类别在消息里的固定说法，紧跟其后的是请求区间。
func fheadOf(reason string) string {
	return map[string]string{
		domain.ReasonUpstreamNetwork:        "上游网络错误",
		domain.ReasonUpstreamTimeout:        "上游超时",
		domain.ReasonUpstreamBodyTruncated:  "上游正文不完整",
		domain.ReasonUpstreamRateLimited:    "上游限流",
		domain.ReasonUpstreamHTTP:           "上游返回",
		domain.ReasonUpstreamBusiness:       "OKX 返回业务错误",
		domain.ReasonUpstreamBadResponse:    "上游响应无法解析",
		domain.ReasonUpstreamRowsOverLimit:  "上游返回条数超限",
		domain.ReasonUpstreamPageStalled:    "上游分页停滞",
		domain.ReasonUpstreamEmptyPage:      "上游返回空页",
		domain.ReasonUpstreamBodyTooLarge:   "上游单响应超限",
		domain.ReasonUpstreamBudgetExceeded: "上游分页超出上限",
		domain.ReasonDataBadRow:             "上游数据不符合契约",
		domain.ReasonDataConflict:           "上游数据冲突",
		domain.ReasonDataGap:                "上游数据缺分钟",
		domain.ReasonOutWrite:               "本地写入失败",
		domain.ReasonEngineInvariant:        "内部错误",
	}[reason]
}

// futc 是测试自己格式化的时刻（UTC、到秒、带 Z），不从被测代码取。
func futc(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }

// fkcheck 对一例做第一层断言。
func fkcheck(t *testing.T, f *fenv, r fresult, c *fk) {
	t.Helper()
	out := r.in.out
	attempts := c.attempts
	if attempts == 0 && !c.noAttempts {
		attempts = 1
	}
	metaN := attempts - c.missingMeta
	kind := fkindOf(c.reason)
	code := fcodeOf(kind)
	from, to := c.from, c.to
	if to == 0 {
		to = 3
	}
	wantFailure := !c.noFailure && kind != domain.FaultInternal
	// 存证失败：raw/ 建成了，失败发生在写证据的时候。
	evidenceFailed := kind == domain.FaultIO && !c.noRaw && !c.publish
	noRequest := kind == domain.FaultInternal && attempts == 0
	span := "（区间 " + futc(at(from)) + " 至 " + futc(at(to)) + "）: "
	lines := flines(r.stderr)

	if r.code != code {
		t.Errorf("退出码应是 %d（%s）: %d\n%s", code, c.reason, r.code, r.stderr)
	}
	if r.stdout != "" {
		t.Errorf("失败时 stdout 应为空: %q", r.stdout)
	}
	if len(lines) != 3 {
		t.Fatalf("stderr 应恰三行: %q", r.stderr)
	}
	for i, l := range lines {
		if strings.Contains(l, "quay fetch --help") || strings.ContainsAny(l, "\x1b\r") {
			t.Errorf("第 %d 行不应带 help 尾注或控制字符: %q", i+1, l)
		}
	}
	// G04a：返回值是 *domain.Fault，Kind、原因码、退出码，序列化入口接受这个码。
	var fault *domain.Fault
	if !errors.As(r.err, &fault) {
		t.Fatalf("应返回 *domain.Fault，得到 %T", r.err)
	}
	if fault.Kind != kind || fault.Reason != c.reason || domain.ExitCodeOf(r.err) != code {
		t.Errorf("错误值不符: Kind %v（应 %v）、原因码 %s（应 %s）、退出码 %d（应 %d）", fault.Kind, kind, fault.Reason, c.reason, domain.ExitCodeOf(r.err), code)
	}
	if kind != domain.FaultInternal {
		if _, err := domain.FailureJSON(fault, "fetch", "okx-rest", code); err != nil {
			t.Errorf("序列化入口应接受这个码: %v", err)
		}
	}
	// 类别之后紧跟区间；message 与第 1 行逐字相同。按状态归类的类别里带着状态码，取自桩脚本（状态 0 当作 200）。
	head := "quay fetch: " + fheadOf(c.reason) + span
	if c.reason == domain.ReasonUpstreamHTTP {
		status := 200
		if sc, ok := f.ex.Script[attempts]; ok && sc.Status != 0 {
			status = sc.Status
		}
		class := "上游返回"
		if status >= 300 && status <= 399 {
			class += "重定向"
			want := fmt.Sprintf("第 %d 次请求返回重定向，quay 不跟随重定向", attempts)
			if !strings.Contains(lines[0], want) {
				t.Errorf("第 1 行应说明重定向不会跟随（%q）: %q", want, lines[0])
			}
		}
		head = fmt.Sprintf("quay fetch: %s HTTP %d%s", class, status, span)
	}
	if !strings.HasPrefix(lines[0], head) {
		t.Errorf("第 1 行应以类别加区间开头:\n got %q\nwant %q…", lines[0], head)
	}
	if fault.Message != strings.TrimPrefix(lines[0], "quay fetch: ") {
		t.Errorf("message 应与第 1 行逐字相同:\n got %q\nwant %q", fault.Message, strings.TrimPrefix(lines[0], "quay fetch: "))
	}
	// 从桩与注入取得预期位置。请求级是最后一次尝试，行级再带行号，数据级是开盘毫秒，
	// 本地级是相对输出目录的路径。内部错误没有位置。
	switch kind {
	case domain.FaultUpstream:
		if want := fmt.Sprintf("request %d", attempts); fault.Location != want {
			t.Errorf("位置应是最后一次尝试 %s: %q", want, fault.Location)
		}
	case domain.FaultInput:
		switch c.reason {
		case domain.ReasonDataBadRow:
			want := fmt.Sprintf("request %d row %d", attempts, c.badRow)
			if c.badRow < 1 || fault.Location != want || !strings.Contains(lines[0], fmt.Sprintf("data 数组第 %d 项", c.badRow)) {
				t.Errorf("位置和说明应点名实际注入的坏行 %q: %q（第 1 行 %q）", want, fault.Location, lines[0])
			}
		default:
			ms := at(c.dataMinute)
			if want := fmt.Sprint(ms); fault.Location != want {
				t.Errorf("数据级的位置应是实际注入的开盘毫秒 %q: %q", want, fault.Location)
			}
			if c.reason == domain.ReasonDataConflict && !strings.Contains(lines[0], "开盘 "+futc(ms)+" 的 K 线有两个版本") {
				t.Errorf("同键冲突应说明是哪一根: %q", lines[0])
			}
		}
	case domain.FaultIO:
		switch {
		case c.noRaw:
			if fault.Location != "raw" || !strings.Contains(lines[0], "创建目录 "+out+"/raw 失败: ") {
				t.Errorf("raw/ 建不出来时位置是 raw，说明点名目录: %q", fault.Location)
			}
		case evidenceFailed:
			if c.writeFail == "" || fault.Location != c.writeFail || !strings.Contains(lines[0], "保存原始证据 "+out+"/"+c.writeFail+" 失败: ") {
				t.Errorf("存证失败的位置和说明应点名注入失败的文件 %q: %q（第 1 行 %q）", c.writeFail, fault.Location, lines[0])
			}
		default:
			if c.writeFail == "" || fault.Location != c.writeFail {
				t.Errorf("发布失败的位置应是注入失败的文件 %q: %q", c.writeFail, fault.Location)
			}
		}
	default:
		if fault.Location != "" {
			t.Errorf("内部错误没有位置: %q", fault.Location)
		}
	}
	// 第 2 行：以标准句为底的一条拼装规则（C10、C12）；存证中断与还没发请求的内部错误另有说法。
	rawDir := filepath.Join(out, "raw")
	switch {
	case c.noRaw && wantFailure:
		if !strings.HasPrefix(lines[1], "已保留输出目录 "+out+"（只有 failure.json；尚未发出请求）") {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	case c.noRaw:
		if !strings.HasPrefix(lines[1], "已保留空的输出目录 "+out+"；failure.json 未能写出: ") {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	case evidenceFailed:
		m := fEvidenceStatsRe.FindStringSubmatch(lines[1])
		if m == nil || m[1] != fmt.Sprint(attempts) || m[2] != fmt.Sprint(c.barsN) || m[3] != fmt.Sprint(fsize(t, rawDir)) ||
			!strings.HasPrefix(lines[1], "已保留输出目录 "+out+"（") {
			t.Errorf("存证中断时第 2 行应写已发出的请求数、根数与 raw/ 的字节数: %q", lines[1])
		}
		if wantFailure != strings.Contains(lines[1], "failure.json 已写出）") {
			t.Errorf("第 2 行对 failure.json 的说法不符: %q", lines[1])
		}
	case noRequest:
		if lines[1] != "已保留输出目录 "+out+"（尚未发出请求，raw/ 为空），未写 failure.json" {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	case wantFailure:
		if !strings.HasPrefix(lines[1], "原始证据与失败详情已保留在 "+out+"（raw/ 共 ") {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	case kind == domain.FaultInternal:
		if !strings.HasPrefix(lines[1], "原始证据已保留在 "+out+"（raw/ 共 ") || !strings.HasSuffix(lines[1], "），未写 failure.json") {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	default:
		if !strings.HasPrefix(lines[1], "原始证据已保留在 "+out+"（raw/ 共 ") || !strings.Contains(lines[1], "）；failure.json 未能写出: ") {
			t.Errorf("第 2 行不符: %q", lines[1])
		}
	}
	if !c.noRaw && !evidenceFailed && !noRequest {
		n, x, m := fParseStats(t, lines[1])
		if n != attempts || m != c.barsN {
			t.Errorf("第 2 行的请求数与根数不符: 得到 %d 次、%d 根，应为 %d 次、%d 根", n, m, attempts, c.barsN)
		}
		if size := int(fsize(t, rawDir)); x != size {
			t.Errorf("第 2 行的字节数应等于 raw/ 的实际大小: 得到 %d，实际 %d", x, size)
		}
	}
	// 目录名集；raw/ 里 meta 的份数，正文文件与 meta 记录的正文字节数一一对应。
	var wantTop []string
	if !c.noRaw {
		wantTop = append(wantTop, "raw")
	}
	if wantFailure {
		wantTop = append(wantTop, "failure.json")
	}
	wantTop = append(wantTop, c.extra...)
	sort.Strings(wantTop)
	if got := fnames(t, out); fmt.Sprint(got) != fmt.Sprint(wantTop) {
		t.Errorf("目录名集不符: 得到 %v，应为 %v", got, wantTop)
	}
	var lastMeta *wire.Meta
	if !c.noRaw {
		var wantRaw []string
		for i := 1; i <= metaN; i++ {
			var meta wire.Meta
			if err := json.Unmarshal([]byte(fmustRead(t, filepath.Join(rawDir, fmt.Sprintf("%04d.meta.json", i)))), &meta); err != nil {
				t.Fatal(err)
			}
			if meta.Sequence != i {
				t.Errorf("第 %d 份 meta 的序号是 %d", i, meta.Sequence)
			}
			body, has := filepath.Join(rawDir, fmt.Sprintf("%04d.body", i)), false
			if has = fexists(body); has != (meta.BodyBytes > 0) {
				t.Errorf("第 %d 次尝试读到 %d 字节，正文文件%s", i, meta.BodyBytes, map[bool]string{true: "不该存在", false: "应存在"}[!has])
			}
			if has {
				if n := int64(len(fmustRead(t, body))); n != meta.BodyBytes {
					t.Errorf("第 %d 份正文文件应等于读到的字节: %d 与 %d", i, n, meta.BodyBytes)
				}
				wantRaw = append(wantRaw, fmt.Sprintf("%04d.body", i))
			}
			wantRaw = append(wantRaw, fmt.Sprintf("%04d.meta.json", i))
			if i == attempts {
				lastMeta = &meta
			}
		}
		// 存证中断的那次尝试：正文可能已经写出，meta 没有。
		for i := metaN + 1; i <= attempts; i++ {
			if fexists(filepath.Join(rawDir, fmt.Sprintf("%04d.body", i))) {
				wantRaw = append(wantRaw, fmt.Sprintf("%04d.body", i))
			}
		}
		sort.Strings(wantRaw)
		if got := fnames(t, rawDir); fmt.Sprint(got) != fmt.Sprint(wantRaw) {
			t.Errorf("raw/ 的文件不符: 得到 %v，应为 %v", got, wantRaw)
		}
	}
	// 证据指向与最后一次尝试的 meta 一致（E6）：读到过字节且完整写「原文见」正文，不完整写「已收到的部分见」，
	// 没读到字节写「记录见」meta；按次数触发的预算错误与缺分钟写「全部响应见」。
	switch {
	case c.reason == domain.ReasonDataGap:
		if !strings.Contains(lines[0], "全部响应见 "+out+"/raw/") {
			t.Errorf("缺分钟应点名整个 raw/: %q", lines[0])
		}
	case c.reason == domain.ReasonDataBadRow || c.reason == domain.ReasonDataConflict:
		refs := c.bodyRefs
		if c.reason == domain.ReasonDataBadRow {
			refs = []int{attempts}
		}
		want := make([]string, 0, len(refs))
		for _, seq := range refs {
			want = append(want, filepath.Join(rawDir, fmt.Sprintf("%04d.body", seq)))
		}
		got := fPointerRe.FindAllStringSubmatch(lines[0], -1)
		if len(want) == 0 || len(got) != 1 || got[0][1] != strings.Join(want, "、") ||
			!strings.Contains(lines[0], "原文见 "+strings.Join(want, "、")) {
			t.Errorf("证据指向应点名实际注入的响应正文 %v: %q", want, lines[0])
		}
	case kind == domain.FaultUpstream && metaN == attempts:
		want := ""
		switch {
		case strings.Contains(lines[0], "已发出 "+fmt.Sprint(attempts)+" 次尝试"):
			want = "全部响应见 " + out + "/raw/"
		case lastMeta.BodyBytes == 0:
			want = "记录见 " + filepath.Join(rawDir, fmt.Sprintf("%04d.meta.json", attempts))
		case lastMeta.BodyComplete:
			want = "原文见 " + filepath.Join(rawDir, fmt.Sprintf("%04d.body", attempts))
		default:
			want = "已收到的部分见 " + filepath.Join(rawDir, fmt.Sprintf("%04d.body", attempts))
		}
		if !strings.Contains(lines[0], want+"；") && !strings.HasSuffix(lines[0], want) {
			t.Errorf("证据指向应与最后一次尝试的 meta 一致（%q）: %q", want, lines[0])
		}
	}
	// failure.json：写出时整份的标识与错误值对应；按规则不写时不存在。
	fp := filepath.Join(out, "failure.json")
	if wantFailure {
		var doc domain.FailureDoc
		if err := json.Unmarshal([]byte(fmustRead(t, fp)), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.SchemaVersion != domain.FailureSchemaVersion || doc.Command != "fetch" || doc.Source != dataset.SourceOKXRest ||
			doc.ExitCode != code || doc.Reason != c.reason || doc.Location != fault.Location || doc.Message != fault.Message {
			t.Errorf("failure.json 与错误值不对应: %+v", doc)
		}
	} else if fexists(fp) {
		t.Errorf("按规则不该写 failure.json")
	}
	// 睡眠序列等于假时钟的记录。
	if got := fmt.Sprint(f.clock.Slept()); got != fmt.Sprint(c.slept) {
		t.Errorf("睡眠序列不符:\n got %s\nwant %v", got, c.slept)
	}
	// 请求数、连接、契约。
	if hits := f.ex.Hits(); hits != attempts-c.hitsShort {
		t.Errorf("桩应收到 %d 次请求: %d", attempts-c.hitsShort, hits)
	}
	if !c.system && f.ex.Conns() != attempts {
		t.Errorf("每次尝试应新建一条连接: 尝试 %d 次、新建 %d 条", attempts, f.ex.Conns())
	}
	if bad := f.ex.Bad(); len(bad) != 0 {
		t.Errorf("请求应符合契约:\n%s", strings.Join(bad, "\n"))
	}
	if f.ex.Other() != 0 {
		t.Errorf("不应跟随重定向去打别的路径: %d", f.ex.Other())
	}
	// K05、K10：写出的先后与边界。failure.json 是最后一个写出的文件；没有进入发布阶段就不碰 bars.csv 与 dataset.json；
	// 进入发布阶段时 bars.csv 在 dataset.json 之前写；bars.csv 写出之后失败，就先删它、再写 failure.json，第 2 行说明处置。
	calls := f.spy.snapshot()
	barsPath := filepath.Join(out, "bars.csv")
	if wantFailure && (len(calls) == 0 || calls[len(calls)-1] != "write "+filepath.Join(out, "failure.json")) {
		t.Errorf("failure.json 应是最后写出的文件: %v", calls)
	}
	barsWritten, barsFailed, removedAt, failureAt := false, false, -1, -1
	for i, call := range calls {
		onData := strings.Contains(call, "bars.csv") || strings.Contains(call, "dataset.json")
		if onData && !c.publish {
			t.Errorf("没有进入发布阶段，不应碰数据文件: %v", calls)
			break
		}
		switch {
		case call == "write "+barsPath:
			barsWritten = true
		case call == "write-fail "+barsPath:
			barsFailed = true
		case strings.HasPrefix(call, "remove") && strings.Contains(call, "bars.csv"):
			removedAt = i
		case call == "write "+filepath.Join(out, "failure.json"):
			failureAt = i
		}
	}
	if barsWritten && !strings.HasSuffix(lines[1], "已删除 bars.csv") && !strings.Contains(lines[1], "删除 bars.csv 失败") {
		t.Errorf("bars.csv 已写出而运行失败时，第 2 行应说明它的处置: %q", lines[1])
	}
	if barsWritten && removedAt < 0 || removedAt > failureAt {
		t.Errorf("应先删 bars.csv 再写 failure.json: %v", calls)
	}
	if barsFailed && fexists(barsPath) {
		t.Errorf("bars.csv 写失败时不应留下它: %v", calls)
	}
	// stderr 以「原文见」「记录见」「已收到的部分见」「全部响应见」点名的证据都存在。
	// 「保存原始证据 … 失败」点名的是没写出来的那个文件，不算。
	norm := strings.ReplaceAll(r.stderr, out, "<out>")
	for _, m := range fPointerRe.FindAllStringSubmatch(norm, -1) {
		for _, ptr := range strings.Split(m[1], "、") {
			if !fexists(filepath.Join(out, strings.TrimPrefix(strings.TrimSpace(ptr), "<out>/"))) {
				t.Errorf("stderr 点名的证据应存在: %s", ptr)
			}
		}
	}
}

// ---- K03：跑矩阵、两层断言、黄金比对 ----

func TestFetchFailureMatrix(t *testing.T) {
	cases := fmatrix()
	records := make([]string, len(cases))
	var mu sync.Mutex
	// 并行的子用例在「用例」这个子测试返回后才跑，而 t.Run 要等它们全部结束才返回，所以黄金比对在最后。
	t.Run("用例", func(t *testing.T) {
		for i := range cases {
			c := &cases[i]
			t.Run(fmt.Sprintf("%03d %s", i+1, c.name), func(t *testing.T) {
				t.Parallel()
				lim := flim()
				if c.lim != nil {
					lim = *c.lim
				}
				bars := c.bars
				if bars == nil {
					bars = fbarsFrom(0, 6)
				}
				f := newFenv(t, bars, lim)
				for n, sc := range c.script {
					f.ex.Script[n] = sc
				}
				if c.prep != nil {
					c.prep(f)
				}
				if c.writeFail != "" {
					name := filepath.Base(c.writeFail)
					if c.noFailure {
						f.spy.failWrite = fbasename2(name, "failure.json")
					} else {
						f.spy.failWrite = fbasename(name)
					}
				}
				if c.fs != nil {
					c.fs(f.spy, filepath.Join(f.root, "ds"))
				}
				from, to := c.from, c.to
				if to == 0 {
					to = 3
				}
				r := f.run(t, from, to, func(in *fetchInput) {
					if c.system {
						in.roots = nil
					}
					if c.seam != nil {
						c.seam(in)
					}
				})
				fkcheck(t, f, r, c)
				mu.Lock()
				// 桩的地址带着每次不同的端口，换成占位符（只有「301 重定向」的 Location 用到它）。
				records[i] = strings.ReplaceAll(fRecord(t, c.name, r), f.srv.URL, "<stub>")
				mu.Unlock()
			})
		}
	})
	fCompareGolden(t, "failures.txt", records)
}

func TestFetchDuplicateDoesNotHideGap(t *testing.T) {
	f := newFenv(t, fbarsFrom(0, 3), flim())
	f.ex.Script[1] = stub.Script{Body: fpage(fbar(2), fdup(2), fbar(0))}
	r := f.run(t, 0, 3, nil)
	fkcheck(t, f, r, &fk{reason: domain.ReasonDataGap, dataMinute: 1, barsN: 2})
	if !strings.Contains(flines(r.stderr)[0], "应有 3 根，实得 2 根，缺 1 根") {
		t.Errorf("重复行不应占用缺少的分钟槽位：%q", r.stderr)
	}
}

// ---- K04：封闭 ----
//
// 矩阵里的原因码都在 domain 的封闭清单里；除 fixed_point_overflow（由引擎层用例守住）、data_window（VoyageFeed 的模拟时钟）和 user_interrupted（实时录制）之外，
// 清单里每个码在矩阵里至少有一例；没有重名。
func TestFetchReasonClosure(t *testing.T) {
	seen, names := map[string]bool{}, map[string]bool{}
	for _, c := range fmatrix() {
		if names[c.name] {
			t.Errorf("矩阵里有重名: %s", c.name)
		}
		names[c.name] = true
		if !domain.IsFailureReason(c.reason) {
			t.Errorf("%s 的原因码 %s 不在封闭清单里", c.name, c.reason)
		}
		seen[c.reason] = true
	}
	for reason := range domain.FailureReasonText {
		if !seen[reason] && reason != domain.ReasonFixedPointOverflow && reason != domain.ReasonDataWindow && reason != domain.ReasonUserInterrupted {
			t.Errorf("原因码 %s 在失败矩阵里没有用例", reason)
		}
	}
}

// ---- K03-I：非 Fault 的错误发生在 bars.csv 已写之后 ----
//
// 直接调收尾函数：同样删 bars.csv、退 4、内部错误的三行（E7）；错误文本过片段级净化，stderr 仍恰三行、没有 0x1b。
func TestFetchInternalAfterPublish(t *testing.T) {
	lim := flim()
	out := filepath.Join(t.TempDir(), "ds")
	fake := clock.NewFake(fNow)
	rec := wire.NewRecorder(outdir.OSFS{}, out, fake)
	for _, d := range []string{out, filepath.Join(out, "raw")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Save(wire.Meta{SchemaVersion: wire.MetaSchemaVersion, Sequence: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "bars.csv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := &fetchRun{in: fetchInput{out: out, fromMS: at(0), toMS: at(3), limits: lim, fs: outdir.OSFS{}, clock: fake},
		progress: fetchProgress{attempts: 1}, rec: rec, publishing: true}
	err := run.fail(errors.New("boom \x1b[2J"))
	var eb bytes.Buffer
	fetchFailure(&eb, err)
	if code := domain.ExitCodeOf(err); code != 4 {
		t.Errorf("应退 4: %d", code)
	}
	want := "quay fetch: 内部错误（区间 2025-01-01T00:00:00Z 至 2025-01-01T00:03:00Z）: boom \uFFFD[2J\n" +
		"原始证据已保留在 " + out + "（raw/ 共 1 次请求、" + fmt.Sprint(rec.Bytes()) + " 字节，已取得 0 根），未写 failure.json；已删除 bars.csv\n" +
		"这是 quay 的缺陷，请连同 raw/ 目录反馈\n"
	if got := eb.String(); got != want {
		t.Errorf("stderr 不符:\n got %q\nwant %q", got, want)
	}
	if names := fnames(t, out); fmt.Sprint(names) != fmt.Sprint([]string{"raw"}) {
		t.Errorf("应只剩 raw/（bars.csv 已删，没有 failure.json）: %v", names)
	}

	// 包着 Fault 的错误值（fmt.Errorf 的 %w）：收尾认出里面的 Fault，按它的类别处理，不 panic；
	// 用法类的 Fault 到了收尾按内部错误处理。场景与上面相同：bars.csv 已写出，之后才失败。
	barsPath := filepath.Join(out, "bars.csv")
	for _, c := range []struct {
		name string
		f    *domain.Fault
		code int
		// line1 非空时逐字核对 stderr 的第 1 行（去掉前缀）。
		line1 string
	}{
		{"上游类", &domain.Fault{Kind: domain.FaultUpstream, Reason: domain.ReasonUpstreamHTTP, Location: "request 1",
			Message: "上游返回 HTTP 500（区间 x）: 第 1 次请求返回 HTTP 500"}, 3, ""},
		{"用法类（清单外的码）", &domain.Fault{Kind: domain.FaultUsage, Reason: "base_url", Message: "--base-url 无效"}, 4, ""},
		// 清单内的码也一样：用法类到了收尾按内部错误处理，不写 failure.json。
		{"用法类（清单内的码）", &domain.Fault{Kind: domain.FaultUsage, Reason: domain.ReasonOutWrite, Message: "x"}, 4, ""},
		// 内部类的消息带换行与控制字符：补前缀时换成「；」、净化，第 1 行仍是单行。
		{"内部类（带换行与控制字符）", &domain.Fault{Kind: domain.FaultInternal, Reason: domain.ReasonEngineInvariant,
			Message: "boom \nline2\x1b[2J"}, 4, "内部错误（区间 " + futc(at(0)) + " 至 " + futc(at(3)) + "）: boom ；line2\uFFFD[2J"},
	} {
		os.Remove(filepath.Join(out, "failure.json"))
		if err := os.WriteFile(barsPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		run.publishing = true
		err := run.fail(fmt.Errorf("下载步骤: %w", c.f))
		var eb bytes.Buffer
		fetchFailure(&eb, err)
		var got *domain.Fault
		lines := flines(eb.String())
		if code := domain.ExitCodeOf(err); code != c.code || !errors.As(err, &got) || len(lines) != 3 ||
			strings.HasPrefix(lines[0], "quay fetch: quay fetch:") || fexists(barsPath) {
			t.Errorf("%s：应退 %d、返回里面的 Fault、恰三行且不重复前缀、删掉 bars.csv: code=%d\n%s", c.name, c.code, code, eb.String())
		}
		if c.code == 3 && (got != c.f || !fexists(filepath.Join(out, "failure.json"))) {
			t.Errorf("%s：应返回里面的那个 Fault 并写出 failure.json", c.name)
		}
		if c.code == 4 && fexists(filepath.Join(out, "failure.json")) {
			t.Errorf("%s：内部错误不该写 failure.json", c.name)
		}
		if c.line1 != "" && lines[0] != "quay fetch: "+c.line1 {
			t.Errorf("%s：第 1 行不符:\n got %q\nwant %q", c.name, lines[0], "quay fetch: "+c.line1)
		}
	}

	// 本地类同理：没有前缀的本地类 Fault 在收尾时补上前缀，换行换成「；」、控制字符净化；failure.json 照写。
	os.Remove(filepath.Join(out, "failure.json"))
	run.publishing = false
	err = run.fail(&domain.Fault{Kind: domain.FaultIO, Reason: domain.ReasonOutWrite, Location: "bars.csv", Message: "x\ny\x1b[2J"})
	eb.Reset()
	fetchFailure(&eb, err)
	want1 := "quay fetch: 本地写入失败（区间 " + futc(at(0)) + " 至 " + futc(at(3)) + "）: x；y\uFFFD[2J"
	if lines := flines(eb.String()); domain.ExitCodeOf(err) != 4 || len(lines) != 3 || lines[0] != want1 || !fexists(filepath.Join(out, "failure.json")) {
		t.Errorf("本地类（未加前缀）：应退 4、恰三行、第 1 行净化、写出 failure.json: code=%d\n%s", domain.ExitCodeOf(err), eb.String())
	}
}
