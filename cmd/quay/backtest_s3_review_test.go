package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
	"example.com/quay/internal/report"
)

// 本文件是 S3 四席复核后补的命令层用例：测试席、开发席与量化席指出的测试缺口。

// goldenSignalsRejectedCSV 是目视验收用的样本：黄金信号文件的两行之间加一条目标超过仓位上限的信号。
const goldenSignalsRejectedCSV = "../../testdata/golden/signals-rejected.csv"

// 命令层一例成交落在本来会被抽掉的下标上：下标 1 是桶 [0,3) 的中间一根，不是收盘价、净值、回撤
// 任何一条在桶内的极值，也没有信号点落在它上面。只靠「成交所在根并入锚点」它才保留。
// 旧用例选的下标 1 恰好是净值最小值与回撤最大值所在的根，不给锚点也会保留，没有检出力。
func TestReviewFillAnchorHasDetectionPower(t *testing.T) {
	w := newWS(t)
	const n = 2501
	bars := make([]string, n)
	for i := range bars {
		switch {
		case i >= 2 && i <= 10:
			bars[i] = flatBar(i, "90")
		case i >= 11:
			bars[i] = flatBar(i, "150")
		default:
			bars[i] = flatBar(i, "100")
		}
	}
	d := filepath.Join(w.root, "day")
	writeDataset(t, d, bars, "dense", "historical-close", at(0), at(n), 0, n)
	sig := w.write(t, "s.csv", signalHeader+signalLine("buy-1", at(0), "0.01"))
	out := filepath.Join(w.root, "day-run")
	if _, stderr, code := runBT(t, "--dataset", d, "--config", goldenSignalsSettings, "--signals", sig, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	if width := report.BucketWidth(n); width != 3 {
		t.Fatalf("准备数据有误：桶宽应为 3，得到 %d", width)
	}
	if got := dataRows(t, out, "fills.csv"); len(got) != 1 || strings.Split(got[0], ",")[7] != fmt.Sprint(at(1)) {
		t.Fatalf("成交应落在下标 1 的那根: %v", got)
	}
	// 下标 1 不是任何一条序列在桶 [0,3) 内的极值：净值 1000、999.9799、999.8799 递减，回撤 0、0.0000201、0.0001201 递增，
	// 收盘价 100、100、90 的最大值并列取最早的下标 0。三条折线在横坐标 90（下标 1 的槽位中心）都必须有顶点。
	html := mustRead(t, filepath.Join(out, "report.html"))
	els := parseHTML(t, html)
	checkSVGAgainstLedger(t, out, d, els)
	x := leftPX + minSlotPX + minSlotPX/2
	for kind, class := range map[string]string{"price": "close", "equity": "equity", "drawdown": "drawdown"} {
		found := false
		for _, e := range svgOf(els, kind) {
			if e.name == "polyline" && e.hasClass(class) {
				for _, p := range points(t, e) {
					found = found || p[0] == x
				}
			}
		}
		if !found {
			t.Errorf("%s 图的折线应在成交所在那一根（横坐标 %d）有顶点：成交锚点没有传给抽样", kind, x)
		}
	}
	marked := false
	for _, e := range svgOf(els, "price") {
		marked = marked || (e.attrs["data-kind"] == "fill" && xCenter(t, e) == x)
	}
	if !marked {
		t.Errorf("成交点应画在下标 1 的槽位中心")
	}
}

// recordingFS 记录全部文件操作，用来证明某条路径没有碰文件系统。
type recordingFS struct{ calls []string }

func (f *recordingFS) Mkdir(name string) error {
	f.calls = append(f.calls, "mkdir:"+name)
	return nil
}

func (f *recordingFS) Stat(string) (fs.FileInfo, error) { return nil, os.ErrNotExist }

func (f *recordingFS) WriteFile(name string, _ []byte) error {
	f.calls = append(f.calls, "write:"+name)
	return nil
}

func (f *recordingFS) Remove(name string) error {
	f.calls = append(f.calls, "rm:"+name)
	return nil
}

func (f *recordingFS) RemoveAll(name string) error {
	f.calls = append(f.calls, "remove:"+name)
	return nil
}

// 失败目录只对「OnBar 返回的内部错误」而写，另外四种情形都退回只有 stderr：原错误原样返回、退出码不变、
// 不碰文件系统。前两种在命令层不可达（经数据集校验后走不到），黑盒测不到，所以直接调 failedRun。
func TestReviewFailedRunScope(t *testing.T) {
	w := newWS(t)
	e5 := e5Fixture(t)
	var e6 failFixture
	for _, fx := range failFixtures() {
		if strings.HasPrefix(fx.desc, "E6 ") {
			e6 = fx
		}
	}
	data5, cfg5, sig5 := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
	data6, cfg6, _ := prepareFixture(t, w, e6)
	overflow := domain.NewFault(domain.FaultInternal, domain.ReasonFixedPointOverflow, "1735689840000",
		"净值 92233720369.34595747 超出 8 位定点范围（约 922 亿）（第 4 根，开盘 2025-01-01T00:03:00Z）")
	cases := []struct {
		desc        string
		err         error
		failedAt    int
		data, cfg   string
		denseReplay bool // 重放不沿用数据集的 sparse 标记
		exit        int
	}{
		{"不在 OnBar 里出错的内部错误（构造、收尾、取结果）",
			domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "引擎不变量被破坏"), -1, data5, cfg5, false, 4},
		// 原因码故意取清单内的值：真实的数据契约错误原因码都不在清单里，会被序列化层拦下；
		// 这里要让序列化层拦不住，才能证明是「按错误类型」这一层把它挡在了失败目录之外。
		{"OnBar 返回的数据契约错误（即便原因码在清单内）",
			domain.NewFault(domain.FaultInput, domain.ReasonFixedPointOverflow, "1735689720000", "dense 数据集在 1735689660000 与 1735689720000 之间缺根"), 2, data5, cfg5, false, 2},
		{"重放自身出错：稀疏数据集的重放被当成 dense，在缺口处失败", overflow, 3, data6, cfg6, true, 4},
		{"失败输出生成不出：原因码不在封闭清单内",
			domain.NewFault(domain.FaultInternal, "made_up_reason", "", "x"), 3, data5, cfg5, false, 4},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			ds, err := dataset.Load(c.data)
			if err != nil {
				t.Fatal(err)
			}
			fake := &recordingFS{}
			in := backtestInput{out: "/o/x", datasetDir: c.data, configPath: c.cfg, signalsPath: sig5, fs: fake}
			win := engine.Window{FromMS: ds.Meta.FromMS, ToMS: ds.Meta.ToMS}
			if !c.denseReplay {
				win.Sparse = ds.Meta.GapPolicy == dataset.GapPolicySparse
			}
			got := in.failedRun(c.err, c.failedAt, ds, []byte(mustRead(t, c.cfg)), nil, "", win)
			if got != c.err || domain.ExitCodeOf(got) != c.exit {
				t.Errorf("应原样返回原错误、退出码 %d: %v（退出码 %d）", c.exit, got, domain.ExitCodeOf(got))
			}
			if len(fake.calls) != 0 {
				t.Errorf("不应碰文件系统: %v", fake.calls)
			}
		})
	}
}

// 共识第 12 条的另外两种情形：失败详情因父目录不存在、或输出路径被文件占用而写不出时，
// 不写任何文件；stderr 第一行仍是运行错误，第二行说明原因，第三行是溢出指引。
func TestReviewFailureOutputCannotBeWritten(t *testing.T) {
	cases := []struct {
		desc    string
		prepare func(t *testing.T, w *ws) string // 返回 --out 的路径
		reason  string
		kept    bool // 该路径是预先存在的文件，失败后应原样保留
	}{
		{"父目录不存在", func(t *testing.T, w *ws) string {
			return filepath.Join(w.root, "no", "parent", "x")
		}, "", false},
		{"输出路径被一个文件占用", func(t *testing.T, w *ws) string {
			return w.write(t, "occupied", "keep me")
		}, "", true},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			w := newWS(t)
			e5 := e5Fixture(t)
			data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
			out := c.prepare(t, w)
			stdout, stderr, code := runBT(t, failureArgs(data, cfg, sig, out)...)
			if code != 4 || stdout != "" {
				t.Fatalf("code=%d stdout=%q stderr:\n%s", code, stdout, stderr)
			}
			lines := strings.Split(stderr, "\n")
			var want2 string
			if c.kept {
				want2 = "失败详情未写出：输出路径已被一个文件占用: " + out + "；请换一个新的目录名（如追加 -2）重试"
			} else {
				want2 = "失败详情未写出：父目录不存在: " + filepath.Dir(out) + "；请先创建父目录，或改用已存在父目录下的新目录名"
			}
			if len(lines) != 4 || !strings.HasPrefix(lines[0], "quay backtest: 内部错误: 净值 ") || lines[1] != want2 ||
				lines[2] != overflowLine || lines[3] != "" {
				t.Errorf("stderr 不符:\n%s\n第二行应为 %q", stderr, want2)
			}
			if c.kept {
				if got := mustRead(t, out); got != "keep me" {
					t.Errorf("原文件被改动: %q", got)
				}
			} else if _, err := os.Lstat(filepath.Dir(filepath.Dir(out))); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("不应创建任何目录: %v", err)
			}
		})
	}
}

// 摘要表「成交笔数」取的是成交数而不是信号数：稀疏 SMA 运行有 1 条信号、0 笔成交，
// 两条黄金路径的信号数与成交数相等，区分不了这两个字段。
func TestReviewSummaryFillsCountDiffers(t *testing.T) {
	w := newWS(t)
	d := filepath.Join(w.root, "sparse")
	writeDataset(t, d, []string{flatBar(0, "100"), flatBar(1, "101"), flatBar(3, "103"), flatBar(4, "102")},
		"sparse", "historical-close", at(0), at(5), 1, 4)
	out := filepath.Join(w.root, "sparse-run")
	if _, stderr, code := runBT(t, "--dataset", d, "--config", goldenSMASettings, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	if sum := checkSummary(t, out); sum["signals_count"] != "1" || sum["fills_count"] != "0" {
		t.Fatalf("准备数据有误：应有一条信号、零笔成交: %v", sum)
	}
	want := `<table id="summary"><caption>运行摘要</caption><tbody>` +
		`<tr><th scope="row">期末净值</th><td class="num">1000.00000000</td><td>USDT</td></tr>` +
		`<tr><th scope="row">收益率</th><td class="num">0.00000000</td><td>比例（0.000000%）</td></tr>` +
		`<tr><th scope="row">最大回撤</th><td class="num">0.00000000</td><td>比例（0.000000%）</td></tr>` +
		`<tr><th scope="row">手续费合计</th><td class="num">0.00000000</td><td>USDT</td></tr>` +
		`<tr><th scope="row">成交笔数</th><td class="num">0</td><td>笔</td></tr></tbody></table>`
	if got := tableFragment(t, mustRead(t, filepath.Join(out, "report.html")), "summary"); got != want {
		t.Errorf("摘要表片段不符:\n got %s\nwant %s", got, want)
	}
}

// 发布顺序的期望用手写的七个文件名，不取自被测的常量表：常量表与实际发布同时改错时这里才会报出来。
func TestReviewPublishOrderLiteralNames(t *testing.T) {
	w := newWS(t)
	fake := &recordingFS{}
	line, err := runBacktestWith(backtestInput{
		out: "/o/x", datasetDir: w.data, configPath: goldenSMASettings, fs: fake,
	})
	if err != nil || line == "" {
		t.Fatalf("应成功: %v %q", err, line)
	}
	names := callNames(fake, "/o/x")
	want := "mkdir:/o/x,run.json,signals.csv,orders.csv,fills.csv,equity.csv,report.html,summary.json"
	if strings.Join(names, ",") != want {
		t.Errorf("发布顺序不符:\n got %v\nwant %s", names, want)
	}
	// 失败运行的七个文件同样钉住：有 failure.json、没有 report.html。
	e5 := e5Fixture(t)
	data, cfg, sig := prepareFailure(t, w, e5.bars, e5.settings, e5.signals)
	fake = &recordingFS{}
	if _, err := runBacktestWith(backtestInput{out: "/o/y", datasetDir: data, configPath: cfg, signalsPath: sig, fs: fake}); domain.ExitCodeOf(err) != 4 {
		t.Fatalf("应退出 4: %v", err)
	}
	names = callNames(fake, "/o/y")
	want = "mkdir:/o/y,run.json,signals.csv,orders.csv,fills.csv,equity.csv,failure.json,summary.json"
	if strings.Join(names, ",") != want {
		t.Errorf("失败运行的发布顺序不符:\n got %v\nwant %s", names, want)
	}
}

// callNames 把文件操作序列写成「mkdir:目录」与各个文件名。
func callNames(fake *recordingFS, dir string) []string {
	names := make([]string, 0, len(fake.calls))
	for _, c := range fake.calls {
		if strings.HasPrefix(c, "mkdir:") {
			names = append(names, c)
		} else {
			names = append(names, strings.TrimPrefix(c, "write:"+dir+"/"))
		}
	}
	return names
}

// 每张表都放在自己的横向滚动容器里：订单表有 15 列，不让整页出现横向滚动条。
func TestReviewTablesInScrollContainers(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "golden-report")
	if _, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", goldenSignalsCSV, "--out", out); code != 0 {
		t.Fatal(stderr)
	}
	els := parseHTML(t, mustRead(t, filepath.Join(out, "report.html")))
	tables := 0
	for _, e := range els {
		if e.name != "table" {
			continue
		}
		tables++
		// 表格的直接父元素是滚动容器；长表折叠在 details 里时，details 的父元素是滚动容器。
		p := els[e.parent]
		if p.name == "details" {
			p = els[p.parent]
		}
		if !p.hasClass("scroll") {
			t.Errorf("表格 %s 不在横向滚动容器里", e.attrs["id"])
		}
	}
	if tables != 3 {
		t.Errorf("黄金运行应有摘要、订单、数据质量三张表，得到 %d", tables)
	}
	// 页面主体不横向滚动：滚动只发生在各个容器内部。容器是每张表一个、三张图共用一个、信号一节一个（没有信号时是一句说明）。
	scrolls := 0
	for _, e := range els {
		if e.hasClass("scroll") {
			scrolls++
		}
	}
	if scrolls != tables+2 {
		t.Errorf("每张表一个滚动容器，另有图表与信号两处: 容器 %d，表格 %d", scrolls, tables)
	}
}

// 带一条被拒信号的样本：黄金信号文件的两行之间加一条目标超过仓位上限的信号。
// 供目视验收核对「悬浮信号点能看到结果与原因」，也钉住异常提示行。
func TestReviewRejectedSignalSample(t *testing.T) {
	w := newWS(t)
	out := filepath.Join(w.root, "rejected-report")
	stdout, stderr, code := runBT(t, "--dataset", w.data, "--config", goldenSignalsSettings,
		"--signals", goldenSignalsRejectedCSV, "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ok out=" + out + " mode=signals bars=5 signals=3 fills=2 final_equity=1005.40100000\n"; stdout != want {
		t.Fatalf("stdout 不符:\n got %q\nwant %q", stdout, want)
	}
	// 被拒的信号不影响成交：四个账本里只有 signals.csv 多一行。
	for name, want := range map[string]string{
		"orders.csv": goldenExternalOrders, "fills.csv": goldenExternalFills, "equity.csv": goldenExternalEquity,
	} {
		if got := mustRead(t, filepath.Join(out, name)); got != want {
			t.Errorf("%s 应与黄金外部信号运行逐字节相同（被拒的信号不成交）:\n got:\n%s\nwant:\n%s", name, got, want)
		}
	}
	wantSignals := signalsHeader +
		"fixture,buy-1,1735689660000,1735689660000,1.00000000,accepted,\n" +
		"fixture,rej-1,1735689720000,1735689720000,5.00000000,rejected,target_limit\n" +
		"fixture,sell-1,1735689780000,1735689780000,0.00000000,accepted,\n"
	if got := mustRead(t, filepath.Join(out, "signals.csv")); got != wantSignals {
		t.Errorf("signals.csv 不符:\n got:\n%s\nwant:\n%s", got, wantSignals)
	}
	// 报告：异常提示行列出被拒的信号；00:02 的信号点是红色，悬浮能看到结果与原因。
	els := parseHTML(t, mustRead(t, filepath.Join(out, "report.html")))
	checkOffline(t, mustRead(t, filepath.Join(out, "report.html")), els)
	checkSVGAgainstLedger(t, out, w.data, els)
	for _, e := range els {
		if e.name == "li" && e.text != "" && strings.HasPrefix(e.text, "信号：") &&
			!strings.Contains(e.text, "被拒（rejected） 1 条") {
			t.Errorf("异常提示行应列出被拒的信号: %q", e.text)
		}
	}
	xm := layoutX([]int64{at(0), at(1), at(2), at(3), at(4)}, at(0), at(5), frameX(t, svgOf(els, "price")))
	x := xm.center(2)
	var at2 *hElem
	for _, e := range svgOf(els, "price") {
		if e.attrs["data-kind"] == "signal" && xCenter(t, e) == x {
			at2 = e
		}
	}
	if at2 == nil || at2.attrs["data-count"] != "" || !at2.hasClass("sig-rejected") || at2.attrs["data-id"] != "rej-1" {
		t.Fatalf("00:02 应有一个红色的被拒信号点: %+v", at2)
	}
	text := titleText(els, indexOf(els, at2))
	for _, want := range []string{"信号 fixture/rej-1", "目标 5.00000000 BTC", "已拒绝（rejected）", "原因 超过仓位上限（target_limit）"} {
		if !strings.Contains(text, want) {
			t.Errorf("合并点的悬浮应含 %q: %q", want, text)
		}
	}
}
