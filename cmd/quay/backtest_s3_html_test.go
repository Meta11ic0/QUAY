package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 本文件是 report.html 的六层结构断言（钩子、分词、良构性、片段、SVG 语义、离线性）
// 与三个专项断言（信号与成交在不同分钟、缺口处连线断开、无外部资源含注入探针），
// 以及一条 44,641 根运行的规模与耗时上界用例。

// tokenize 用正则取标签名与属性名，返回约定的版面元素序列。
func tokenize(html string) []string {
	var order []string
	for _, m := range regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9]*)([^>]*)>`).FindAllStringSubmatch(html, -1) {
		switch m[1] {
		case "h1", "h2", "table", "svg", "ul", "details", "div", "p":
			id := regexp.MustCompile(` id="([^"]*)"`).FindStringSubmatch(m[2])
			class := regexp.MustCompile(` class="([^"]*)"`).FindStringSubmatch(m[2])
			key := m[1]
			if id != nil {
				key += "#" + id[1]
			}
			if class != nil {
				key += "." + strings.Join(strings.Fields(class[1]), ".")
			}
			order = append(order, key)
		}
	}
	return order
}

// 版面顺序：每张表都放在自己的横向滚动容器里；三张图之后各跟一行图例；订单表之后有一句对「—」的说明。
const goldenHTMLOrder = "h1,p#identity,h2,div.scroll,table#summary,h2,p.muted,div.scroll,svg#chart-price," +
	"svg#chart-equity,svg#chart-drawdown,p.legend,p.legend,p.legend,ul.notes,h2,div.scroll,table#orders,p.muted,h2," +
	"div.scroll,p.muted,h2,div.scroll,table#quality,h2,ul.notes,p.muted"

// 黄金外部信号运行的 report.html：六层断言与专项断言一（信号与成交在不同分钟）。
func TestS3GoldenExternalHTML(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "golden-report")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", goldenSignalsCSV, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html) // 第三层：良构性

	// 第一层：钩子。各图、摘要表、订单表、数据质量的 id；data-bar 为 K 线开盘毫秒；标记带 data-* 属性。
	for _, id := range []string{"chart-price", "chart-equity", "chart-drawdown", "summary", "orders", "quality"} {
		if byID(els, id) == nil {
			t.Errorf("缺少钩子 id=%s", id)
		}
	}
	if byID(els, "signals") != nil {
		t.Errorf("黄金外部信号运行没有未进入订单的信号，不应有 signals 表")
	}
	for _, e := range svgOf(els, "price") {
		if e.hasClass("candle") && !regexp.MustCompile(`^[0-9]+$`).MatchString(e.attrs["data-bar"]) {
			t.Errorf("K 线的 data-bar 应为开盘毫秒: %q", e.attrs["data-bar"])
		}
	}

	// 第二层：分词。元素按约定的版面顺序出现。
	if got := strings.Join(tokenize(html), ","); got != goldenHTMLOrder {
		t.Errorf("元素顺序不符:\n got %s\nwant %s", got, goldenHTMLOrder)
	}

	// 第四层：片段。摘要表与订单表归一化空白后与手写片段逐字节比较。
	wantSummary := `<table id="summary"><caption>运行摘要</caption><tbody>` +
		`<tr><th scope="row">期末净值</th><td class="num">1005.40100000</td><td>USDT</td></tr>` +
		`<tr><th scope="row">收益率</th><td class="num">0.00540100</td><td>比例（0.540100%）</td></tr>` +
		`<tr><th scope="row">最大回撤</th><td class="num">0.00236954</td><td>比例（0.236954%）</td></tr>` +
		`<tr><th scope="row">手续费合计</th><td class="num">2.29900000</td><td>USDT</td></tr>` +
		`<tr><th scope="row">成交笔数</th><td class="num">2</td><td>笔</td></tr></tbody></table>`
	if got := tableFragment(t, html, "summary"); got != wantSummary {
		t.Errorf("摘要表片段不符:\n got %s\nwant %s", got, wantSummary)
	}
	wantOrders := `<table id="orders"><caption>订单（2 行）</caption><thead><tr>` +
		`<th scope="col">来源</th><th scope="col">信号 ID</th><th scope="col">方向</th><th scope="col">目标仓位（BTC）</th>` +
		`<th scope="col">数量（BTC）</th><th scope="col">状态</th><th scope="col">原因</th><th scope="col">零量跳过</th>` +
		`<th scope="col">成交价（USDT）</th><th scope="col">名义额（USDT）</th><th scope="col">手续费（USDT）</th>` +
		`<th scope="col">模拟成交时刻（UTC）</th><th scope="col">记录时刻（UTC）</th><th scope="col">成交后现金（USDT）</th>` +
		`<th scope="col">成交后持仓（BTC）</th></tr></thead><tbody>` +
		`<tr><td>fixture</td><td>buy-1</td><td>买入（buy）</td><td>1.00000000</td><td>1.00000000</td><td>已成交（filled）</td><td>—</td><td>0</td>` +
		`<td>111.10000000</td><td>111.10000000</td><td>1.11100000</td><td>2025-01-01T00:02:00Z</td><td>2025-01-01T00:03:00Z</td>` +
		`<td>887.78900000</td><td>1.00000000</td></tr>` +
		`<tr><td>fixture</td><td>sell-1</td><td>卖出（sell）</td><td>0.00000000</td><td>1.00000000</td><td>已成交（filled）</td><td>—</td><td>0</td>` +
		`<td>118.80000000</td><td>118.80000000</td><td>1.18800000</td><td>2025-01-01T00:04:00Z</td><td>2025-01-01T00:05:00Z</td>` +
		`<td>1005.40100000</td><td>0.00000000</td></tr></tbody></table>`
	if got := tableFragment(t, html, "orders"); got != wantOrders {
		t.Errorf("订单表片段不符:\n got %s\nwant %s", got, wantOrders)
	}

	// 第六层：离线性。
	checkOffline(t, html, els)

	// 标题与身份行来自视图模型：标的、UTC 区间、模拟成交声明与状态，模板不写死。
	wantTitle := "quay 回测报告 · BTC-USDT · 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z"
	if title := byID(els, "identity"); title == nil {
		t.Fatal("缺少身份行")
	} else {
		var head, h1 string
		for _, e := range els {
			if e.name == "title" && e.parent >= 0 && els[e.parent].name == "head" {
				head = e.text
			}
			if e.name == "h1" {
				h1 = e.text
			}
		}
		if head != wantTitle || h1 != wantTitle {
			t.Errorf("文档标题与一级标题不符: %q %q", head, h1)
		}
		var parts []string
		for _, c := range children(els, indexOf(els, title)) {
			parts = append(parts, c.text)
		}
		wantParts := []string{"来源 内置黄金样本（fixture）", "市场 fixture-spot", "标的 BTC-USDT", "周期 1m",
			"信号 外部目标仓位文件", "UTC 区间 2025-01-01T00:00:00Z 至 2025-01-01T00:05:00Z（左闭右开）",
			"成交 全部为模拟账户成交，不是实盘下单", "状态 正常结束（completed）"}
		if strings.Join(parts, "|") != strings.Join(wantParts, "|") {
			t.Errorf("身份行不符:\n got %v\nwant %v", parts, wantParts)
		}
	}

	// 第五层：SVG 语义，与同目录的 CSV 交叉核对（含每个标记的分钟与槽位中心横坐标、三图对齐）。
	checkSVGAgainstLedger(t, out, w.data, els)

	// 专项一：信号在 {00:01, 00:03}、成交在 {00:02, 00:04}；每笔成交所在分钟严格大于它自己的信号所在分钟。
	var sigMinutes, fillMinutes []string
	for i, e := range els {
		switch {
		case e.attrs["data-kind"] == "signal" && e.parent == indexOf(els, byID(els, "chart-price")):
			sigMinutes = append(sigMinutes, minuteOf(t, e.attrs["data-t"]))
			for _, a := range []string{"data-source", "data-id", "data-pos", "data-t"} {
				if e.attrs[a] == "" {
					t.Errorf("信号点应带 %s", a)
				}
			}
			if _, ok := e.attrs["data-side"]; ok {
				t.Errorf("信号点不应带 data-side")
			}
			if text := titleText(els, i); !strings.Contains(text, "已接受（accepted）") || !strings.Contains(text, "可用 2025-01-01T00:0") {
				t.Errorf("悬浮信号点应能看到结果与可用时刻: %q", text)
			}
		case e.attrs["data-kind"] == "fill" && e.parent == indexOf(els, byID(els, "chart-price")):
			fillMinutes = append(fillMinutes, minuteOf(t, e.attrs["data-t"]))
			if e.attrs["data-side"] != "buy" && e.attrs["data-side"] != "sell" {
				t.Errorf("成交点应带 data-side: %v", e.attrs)
			}
			if text := titleText(els, i); !strings.Contains(text, "模拟 2025-01-01T") || !strings.Contains(text, "记录 2025-01-01T") {
				t.Errorf("悬浮成交点应同时给出模拟时刻与记录时刻: %q", text)
			}
		}
	}
	if strings.Join(sigMinutes, ",") != "1,3" || strings.Join(fillMinutes, ",") != "2,4" {
		t.Errorf("信号应在 {00:01, 00:03}、成交应在 {00:02, 00:04}: %v %v", sigMinutes, fillMinutes)
	}
	// 三图对齐：净值与回撤各逐根悬浮五列，与五根蜡烛的槽位一一对应。
	for _, kind := range []string{"equity", "drawdown"} {
		cols := 0
		for _, e := range svgOf(els, kind) {
			if e.hasClass("hover") {
				cols++
			}
		}
		if cols != 5 {
			t.Errorf("%s 图应逐根悬浮五列: %d", kind, cols)
		}
	}
}

// 黄金 SMA 运行：信号画在可用时刻所在的 00:02 而不是产生它的收盘所在的 00:01；净值纵轴的刻度标签互不相同；
// 订单表一行并带单位标识。
func TestS3GoldenSMAHTML(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "sma-report")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSMASettings, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html)
	if got := strings.Join(tokenize(html), ","); got != goldenHTMLOrder {
		t.Errorf("元素顺序不符:\n got %s", got)
	}
	checkOffline(t, html, els)
	checkSVGAgainstLedger(t, out, w.data, els)
	var sigAt, fillAt string
	for _, e := range svgOf(els, "price") {
		switch e.attrs["data-kind"] {
		case "signal":
			sigAt = minuteOf(t, e.attrs["data-t"])
		case "fill":
			fillAt = minuteOf(t, e.attrs["data-t"])
		}
	}
	if sigAt != "2" || fillAt != "3" {
		t.Errorf("SMA 的信号应在 00:02（不是 00:01）、成交应在 00:03: %s %s", sigAt, fillAt)
	}
	// 纵轴标签互不相同由 axisOf 断言；这里再钉住 SMA 净值纵轴的实际刻度。
	var labels []string
	for _, e := range svgOf(els, "equity") {
		if e.hasClass("ylab") {
			labels = append(labels, e.text)
		}
	}
	if strings.Join(labels, ",") != "999.9980,999.9985,999.9990,999.9995,1000.0000" {
		t.Errorf("SMA 净值纵轴的刻度不符: %v", labels)
	}
	// 订单表一行：单位标识来自数据集。
	if got := tableFragment(t, html, "orders"); !strings.Contains(got, `<th scope="col">数量（BTC）</th>`) ||
		!strings.Contains(got, `<td>买入（buy）</td><td>0.01000000</td><td>0.01000000</td>`) || strings.Count(got, "<tr>") != 2 {
		t.Errorf("订单表应为一行并带单位标识: %s", got)
	}
}

// 专项二：缺口处连线断开。稀疏数据集缺分钟 2，净值与回撤各断成两段，任何一段不跨过色带。
func TestS3GapBreaksLines(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "sparse")
	writeDataset(t, d, []string{flatBar(0, "100"), flatBar(1, "101"), flatBar(3, "103"), flatBar(4, "102")},
		"sparse", "historical-close", at(0), at(5), 1, 4)
	empty := w.write(t, "empty.csv", signalHeader)
	out := filepath.Join(w.root, "sparse-run")
	if _, stderr, code := runBT(t, "--dataset", d, "--config", goldenSignalsSettings, "--signals", empty, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	// run.json 自述的是完整输入：稀疏数据集的 missing_count 等于 dataset.json 的值。
	checkRunJSON(t, out, d, goldenSignalsSettings, empty)
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html)
	checkOffline(t, html, els)
	checkSVGAgainstLedger(t, out, d, els)
	for _, kind := range []string{"equity", "drawdown"} {
		lines, bands := 0, 0
		for _, e := range svgOf(els, kind) {
			if e.name == "polyline" && e.hasClass(kind) {
				lines++
			}
			if e.hasClass("band") {
				bands++
				// 色带标出缺失的根数，悬浮给出起止的 UTC 时刻。
				if text := titleText(els, indexOf(els, e)); !strings.Contains(text, "2025-01-01T00:02:00Z 至 2025-01-01T00:03:00Z") {
					t.Errorf("色带的悬浮说明应给出起止时刻: %q", text)
				}
			}
		}
		if lines != 2 || bands != 1 {
			t.Errorf("%s 图应有一条色带、两段折线: %d %d", kind, bands, lines)
		}
	}
	if !strings.Contains(mustRead(t, filepath.Join(out, "run.json")), `"missing_count": 1`) {
		t.Errorf("run.json 的 missing_count 应等于 dataset.json 的值")
	}
	if !strings.Contains(html, "缺 1 根") || !strings.Contains(html, "缺口 1 段、共 1 根") {
		t.Errorf("报告应标出缺失的根数")
	}
	// 数据质量块列出这段缺口。
	if q := tableFragment(t, html, "quality"); !strings.Contains(q, `<td class="wrap">1 段，共 1 根</td>`) {
		t.Errorf("数据质量块应写明缺口: %s", q)
	}
	if g := tableFragment(t, html, "gaps"); !strings.Contains(g, "<td>2025-01-01T00:02:00Z</td><td>2025-01-01T00:03:00Z</td><td class=\"num\">1</td>") {
		t.Errorf("缺口明细不符: %s", g)
	}
}

// 同键重复信号只有首条进入订单，重复行仍保留在报告的信号表中。
func TestBacktestHTMLKeepsDuplicateSignal(t *testing.T) {
	w := newWS(t)
	lines := strings.Split(strings.TrimSuffix(mustRead(t, goldenSignalsCSV), "\n"), "\n")
	signals := w.write(t, "duplicates.csv", strings.Join([]string{lines[0], lines[1], lines[1], lines[2]}, "\n")+"\n")
	out := filepath.Join(w.root, "duplicate-run")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", signals, "--out", out)
	if code != 0 || !strings.Contains(stdout, "signals=3 fills=2 final_equity=1005.40100000") {
		t.Fatalf("回测结果不符: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	wantSignals := "source,id,event_time_ms,available_at_ms,target_base,result,reason\n" +
		"fixture,buy-1,1735689660000,1735689660000,1.00000000,accepted,\n" +
		"fixture,buy-1,1735689660000,1735689660000,1.00000000,duplicate,\n" +
		"fixture,sell-1,1735689780000,1735689780000,0.00000000,accepted,\n"
	if got := mustRead(t, filepath.Join(out, "signals.csv")); got != wantSignals {
		t.Errorf("信号账本不符:\n%s", got)
	}
	html := mustRead(t, filepath.Join(out, "report.html"))
	if got := tableFragment(t, html, "orders"); !strings.Contains(got, "<caption>订单（2 行）</caption>") {
		t.Errorf("应只保留两条原有订单: %s", got)
	}
	want := `<tbody><tr><td>fixture</td><td>buy-1</td><td>2025-01-01T00:01:00Z</td><td>2025-01-01T00:01:00Z</td><td>1.00000000</td><td>重复（duplicate）</td><td>—</td></tr></tbody>`
	if got := tableFragment(t, html, "signals"); !strings.Contains(got, want) {
		t.Errorf("信号表应仅保留重复信号这一行: %s", got)
	}
	if strings.Contains(html, "每条信号都进入了订单") {
		t.Error("有重复信号时不应显示空表提示")
	}
}

// 专项三：无外部资源，含注入探针。市场名取 "><script>，输出里不能出现 script 元素，且仍良构。
func TestS3NoExternalResourcesProbe(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "probe")
	lines := w.goldenBarLines(t)
	writeDataset(t, d, lines[1:], "sparse", "historical-close", at(0), at(5), 0, 5)
	// VoyageFeed 的市场名来自输入，报告应按文本呈现。
	raw := mustRead(t, filepath.Join(d, "dataset.json"))
	meta := strings.NewReplacer(
		`"source": "fixture"`, `"source": "voyagefeed-rest"`,
		`"market": "fixture-spot"`, `"market": "\"><script>alert(1)</script>"`,
		`"instrument": "BTC-USDT"`, `"instrument": "D14001F4649BOP"`,
		`"base_unit": "BTC"`, `"base_unit": "SHARE"`,
		`"quote_unit": "USDT"`, `"quote_unit": "SIM"`,
	).Replace(raw)
	if strings.Count(meta, "voyagefeed-rest") != 1 || !strings.Contains(meta, "<script>") {
		t.Fatal("准备数据有误：没有改到来源与市场名")
	}
	if err := os.WriteFile(filepath.Join(d, "dataset.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(w.root, "probe-run")
	if _, stderr, code := runBT(t, "--dataset", d, "--config", goldenSMASettings, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html)
	checkOffline(t, html, els)
	for _, e := range els {
		if e.name == "script" || e.name == "img" {
			t.Errorf("出现注入的元素 <%s>", e.name)
		}
	}
	// 引号与尖括号在文本里分别转义成 &#34; 与 &lt; &gt;，原样显示而不成为标记。
	if !strings.Contains(html, `&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;`) {
		t.Errorf("探针应被转义后原样显示")
	}
	// 三个 JSON 同样只含数据，不含标记。
	for _, name := range []string{"run.json", "summary.json"} {
		if strings.Contains(mustRead(t, filepath.Join(out, name)), "<script") {
			t.Errorf("%s 里出现了未转义的标记", name)
		}
	}
}

// 44,641 根（一天的分钟数）、约三分之二的根带锚点的运行：量 report.html 的大小与生成耗时，并给出耗时上界。
// 锚点数超过 4000，悬浮改为每一列一个汇总。
func TestS3DayRunWithinTimeBound(t *testing.T) {
	w := newWS(t)
	const n = 44641
	bars := make([]string, n)
	for i := range bars {
		bars[i] = flatBar(i, "100")
	}
	d := filepath.Join(w.root, "day")
	writeDataset(t, d, bars, "dense", "historical-close", at(0), at(n), 0, n)
	// 第一条买入成交后，其余信号的目标都等于持仓，判为 unchanged：每三根里的两根带一个信号点。
	var sig strings.Builder
	sig.WriteString(signalHeader)
	sig.WriteString(signalLine("buy-1", at(0), "0.01"))
	for i := 1; i < n; i++ {
		if i%3 != 0 {
			sig.WriteString(signalLine(fmt.Sprintf("s%d", i), at(i), "0.01"))
		}
	}
	sigPath := w.write(t, "day.csv", sig.String())
	out := filepath.Join(w.root, "day-run")
	start := time.Now()
	_, stderr, code := runBT(t, "--dataset", d, "--config", goldenSignalsSettings, "--signals", sigPath, "--out", out)
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatal(stderr)
	}
	info, err := os.Stat(filepath.Join(out, "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("44,641 根、约 66%% 的根带锚点：report.html %d 字节，整次运行 %s", info.Size(), elapsed.Round(time.Millisecond))
	// 上界取得很宽：只防数量级退化（例如把逐点比较写成平方复杂度）。体积上界防折叠或汇总阈值改动让体积失控。
	if limit := 30 * time.Second; elapsed > limit {
		t.Errorf("整次运行耗时 %s 超过上界 %s", elapsed, limit)
	}
	if limit := int64(40 << 20); info.Size() > limit {
		t.Errorf("report.html %d 字节超过上界 %d 字节", info.Size(), limit)
	}
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html)
	checkOffline(t, html, els)
	checkSVGAgainstLedger(t, out, d, els)
	anchors := 0
	for i := 1; i < n; i++ {
		if i%3 != 0 {
			anchors++
		}
	}
	columns := 0
	for _, e := range svgOf(els, "price") {
		if e.hasClass("hover") {
			columns++
		}
	}
	// 锚点所在的根：每条 unchanged 信号落在它可用时刻所在的那根上（historical-close 下可用时刻等于上一根的收盘时刻，信号在上一根收盘后、本根开盘时可用），加上成交所在的那根。
	if columns != anchors+1 {
		t.Errorf("锚点过多时应每个带标记的槽位一列汇总: %d（锚点 %d）", columns, anchors+1)
	}
	if permille := anchors * 1000 / n; permille < 660 || permille > 670 {
		t.Errorf("准备数据有误：带锚点的根应约占 66%%: %d‰", permille)
	}
}
