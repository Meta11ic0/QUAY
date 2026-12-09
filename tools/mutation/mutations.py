# -*- coding: utf-8 -*-
"""quay S3 与 S4 的变异清单（S7 订正了 C10、O4、O5，新增 S7-internalized）。

每个变异是一组「文件、原串、替换串」的编辑（同一文件的多处编辑按顺序施加）。
原串在该文件里必须恰好出现一次；原串一律不跨 gofmt 可能改动的对齐空白（结构体字段、
常量块里补出来的那类空格），替换后对 .go 文件以 gofmt 的结果为准。

分组与提出方按 RECORD「变异验证（统一清单）」；175 个清单之外的 5 个
（X-markers-under-columns、X-tail-any-gap、X-tail-first-gap、X-untitled-above-columns、
X-untitled-keep-title）在 RECORD 里没有分组标题，这里单列为「后续新增」。
desc 是 RECORD 的一句话说明（原样），note 记下说明有歧义时这里的取舍。
"""
from __future__ import annotations


def L(*lines: str) -> str:
    """把多行拼成一个字符串：行内用 \\t 写缩进，一眼看得出是制表符。"""
    return "\n".join(lines)


GROUP_ORDER = [
    "图表", "其他", "抽样", "量化席", "run.json", "摘要", "截断", "测试席", "写入",
    "新增行为", "后续新增", "开发席等价", "测试席等价", "量化席文字",
]

MAIN = "主 Agent"
QUANT = "量化席"
TEST = "测试席"
MAIN_EQ_DEV = "主 Agent（为开发席意见补写）"
MAIN_EQ_TEST = "主 Agent（为测试席意见补写）"
MAIN_EQ_QUANT = "主 Agent（为量化席意见补写）"

CHARTS = "internal/report/charts.go"
LAYOUT = "internal/report/layout.go"
VIEW = "internal/report/view.go"
JSON = "internal/report/json.go"
TABLES = "internal/report/tables.go"
FORMAT = "internal/report/format.go"
FS = "internal/report/fs.go"
HTML = "internal/report/html.go"
TMPL = "internal/report/report.tmpl"
BACKTEST = "cmd/quay/backtest.go"
MAINGO = "cmd/quay/main.go"
ENGINE = "internal/engine/engine.go"
GAPS = "internal/dataset/gaps.go"

MUTATIONS: list[dict] = []


def _add(mid: str, proposer: str, group: str, desc: str, edits: list, note: str = "") -> None:
    fixed = []
    for rel, old, new in edits:
        assert old != new, f"{mid}: 原串与替换串相同"
        fixed.append((rel, old, new))
    MUTATIONS.append({"id": mid, "proposer": proposer, "group": group, "desc": desc,
                      "edits": fixed, "note": note})


# ============================ 批次 1：图表（20 个，主 Agent 首轮） ============================

_add("C1", MAIN, "图表", "信号画在产生它的那一分钟而不是可用时刻所在分钟", [(
    CHARTS,
    "locate(xm, slotOf, in.Gaps, sg.AvailableAtMS, in.Meta.ToMS)",
    "locate(xm, slotOf, in.Gaps, sg.EventTimeMS-1, in.Meta.ToMS)")],
    "落点改按事件时刻所在的分钟（左闭右开：恰在分钟边界上的时刻算作刚结束的那一分钟）。"
    "不能直接用 sg.EventTimeMS：引擎给策略信号记的 event_time_ms 是「本根收盘时刻」，"
    "historical-close 下它与可用时刻相同，直接用它落点与原程序没有差别（首轮全量时就是这样存活的）。"
    "按左闭右开算，收盘时刻属于产生它的那根 K 线，SMA 信号于是落回产生它的那一根。"
    "只改落点；悬浮与 data-t 仍取可用时刻。QS-Q01 是「可用时刻的前一分钟」，与此不同。")

_add("C2", MAIN, "图表", "成交画在记录时刻而不是模拟成交时刻", [(
    CHARTS,
    "i, ok := slotOf[f.ModeledFillTimeMS]",
    "i, ok := slotOf[f.RecordedAtMS]")],
    "只改成交点所在的槽位；data-t 仍取模拟时刻。与 QS-Q02 是同一处编辑。")

POLYLINE_OLD = L(
    "\tprev := -1",
    "\tfor _, i := range kept {",
    "\t\tif segOf[i] != prev {",
    "\t\t\tflush()",
    "\t\t}",
    "\t\tlx, ly = xm.center(i), y(i)",
    '\t\tpts = append(pts, strconv.Itoa(lx)+","+strconv.Itoa(ly))',
    "\t\tprev = segOf[i]",
    "\t}",
)
POLYLINE_NEW = L(
    "\tfor _, i := range kept {",
    "\t\tlx, ly = xm.center(i), y(i)",
    '\t\tpts = append(pts, strconv.Itoa(lx)+","+strconv.Itoa(ly))',
    "\t}",
)
STEPLINE_OLD = L(
    "\tprev := -1",
    "\tfor _, i := range kept {",
    "\t\tx, yy := xm.center(i), y(i)",
    "\t\tif segOf[i] != prev {",
    "\t\t\tflush()",
    "\t\t}",
    "\t\tif have {",
    '\t\t\tpts = append(pts, fmt.Sprintf("%d,%d", x, ly), fmt.Sprintf("%d,%d", x, yy))',
    "\t\t} else {",
    '\t\t\tpts = append(pts, fmt.Sprintf("%d,%d", x, yy))',
    "\t\t}",
    "\t\tlx, ly, have, prev = x, yy, true, segOf[i]",
    "\t}",
)
STEPLINE_NEW = L(
    "\tfor _, i := range kept {",
    "\t\tx, yy := xm.center(i), y(i)",
    "\t\tif have {",
    '\t\t\tpts = append(pts, fmt.Sprintf("%d,%d", x, ly), fmt.Sprintf("%d,%d", x, yy))',
    "\t\t} else {",
    '\t\t\tpts = append(pts, fmt.Sprintf("%d,%d", x, yy))',
    "\t\t}",
    "\t\tlx, ly, have = x, yy, true",
    "\t}",
)
NOTES_BREAK = ("去掉「不在同一连续段就断开」的判定与 prev 的维护（prev 只剩赋值会编译不过，所以一并删掉）；"
               "段首仍由循环后的 flush() 收尾，所以整条线连成一段。")

_add("C5", MAIN, "图表", "折线与阶梯线在缺口处不断开", [
    (CHARTS, POLYLINE_OLD, POLYLINE_NEW),
    (CHARTS, STEPLINE_OLD, STEPLINE_NEW),
], NOTES_BREAK + " 折线（polyline）与阶梯线（stepLine）两处一起改。")

_add("C3", MAIN, "图表", "抽样阈值写成大于等于", [
    (LAYOUT,
     "if n <= sampleThreshold {",
     "if n < sampleThreshold {"),
    (CHARTS,
     "sampled := n > sampleThreshold",
     "sampled := n >= sampleThreshold"),
], "阈值判断在 c494efd 里有两处，一起改：Sample 的恒等捷径由「不超过 2000 根」改成「少于 2000 根」，"
   "buildCharts 的 sampled 由「超过 2000 根」改成「不少于 2000 根」。只改前一处是等价的："
   "恰 2000 根时桶宽为 2，每桶的首尾根就是全部根。")

_add("C4", MAIN, "图表", "纵轴范围不含成交价", [(
    CHARTS,
    L("\tfor _, f := range res.Fills {",
      "\t\tif f.Price < pLo {",
      "\t\t\tpLo = f.Price",
      "\t\t}",
      "\t\tif f.Price > pHi {",
      "\t\t\tpHi = f.Price",
      "\t\t}",
      "\t}"),
    "")])

_add("C6", MAIN, "图表", "色带位置错后一个槽位", [(
    LAYOUT,
    "m.bandX[bi] = plotX + bi*bandWidth + i*slot",
    "m.bandX[bi] = plotX + bi*bandWidth + (i+1)*slot")],
    "非尾段缺口的色带落到它之后第一根 K 线的槽位之后。")

_add("C7", MAIN, "图表", "峰值阶梯线画成净值本身", [(
    CHARTS,
    'return ey(peaks[i]) }, "step")',
    'return ey(ser.equity[i]) }, "step")')])

_add("C8", MAIN, "图表", "百分比换算的进位移错", [(
    FORMAT,
    "units/1_000_000, units%1_000_000)",
    "units/100_000, units%100_000)")],
    "小数点多移一位（除以 10 万而不是 100 万）。QS-Q35 是反方向少移一位。")

_add("C9", MAIN, "图表", "纵轴标签的小数换算写错", [(
    LAYOUT,
    "q, r := new(big.Int).QuoRem(abs, big.NewInt(100_000_000), new(big.Int))",
    "q, r := new(big.Int).QuoRem(abs, big.NewInt(10_000_000), new(big.Int))")],
    "取 decimalsBig 里整数部分与小数部分的分界（8 位定点写成 7 位）；没有改 pow10 的下标，"
    "因为下标挪一位会在 8 位小数的标签上越界 panic。")

_add("C10", MAIN, "图表", "时间按本地时区格式化", [(
    FORMAT,
    L("func utcSecond(ms int64) string {",
      "\tt := time.UnixMilli(ms).UTC()"),
    L("func utcSecond(ms int64) string {",
      "\tt := time.UnixMilli(ms)"))],
    "去掉 .UTC()，按进程的本地时区格式化。S7 订正：utcSecond 在 S6 改成多行并支持毫秒，"
    "原串改为函数签名加 t := 一行（axisLabel 里也有同样的 t := …UTC()，带上签名才唯一），意图不变。")

_add("C11", MAIN, "图表", "成交点画在信号点之前（不盖在蜡烛之上）", [(
    CHARTS,
    "price.Markers = append(append([]Marker{}, mergedSignals...), fills...)",
    "price.Markers = append(append([]Marker{}, fills...), mergedSignals...)")])

NEWHIGH_OLD = L(
    "\t\tanchor[i] = true",
    "\t}",
    "\tfor i := range bars {",
)

_add("C12", MAIN, "图表", "创新高的根不并入锚点", [(
    CHARTS, NEWHIGH_OLD,
    L("\t}", "\tfor i := range bars {"))],
    "删掉峰值上升循环里的 anchor[i] = true。与 QS-Q15 是同一处编辑。")

_add("C13", MAIN, "图表", "最高价、最低价、最大回撤所在的根不并入锚点", [(
    CHARTS,
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = true, true, true",
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = false, false, false")])

_add("C14", MAIN, "图表", "规整步长的取整写错", [(
    LAYOUT,
    "case desired <= 2*p:",
    "case desired < 2*p:")],
    "niceStepAtLeast 里「不超过 2p 取 2p」的边界由闭区间改成开区间，恰为 2p 时跳到 5p。"
    "说明没指明哪一处取整，这里取步长档位的边界。")

_add("C15", MAIN, "图表", "纵轴下端不补刻度（数据下界落在范围之外）", [(
    LAYOUT,
    "first.Sub(first, big.NewInt(1))",
    "// 变异 C15：纵轴下端不补刻度")],
    "tickRange 里去掉向下补的那一条；上端照旧。")

_add("C16", MAIN, "图表", "信号点画进绘图区而不是上方的信号带", [(
    CHARTS,
    "signals[k].Y = price.PlotY - signalBand/2",
    "signals[k].Y = price.PlotY + signalBand/2")])

_add("C17", MAIN, "图表", "落在缺口的信号落点类型写错", [(
    CHARTS,
    "return xm.bandCenter(b), posGap, -1, b",
    "return xm.bandCenter(b), posSlot, -1, b")],
    "位置不变，data-pos 由 gap 写成 slot。")

_add("C18", MAIN, "图表", "文档标题在模板里写死", [(
    TMPL,
    "<title>{{.Title}}</title>\n<style>",
    "<title>quay 回测报告</title>\n<style>")],
    "改的是 <head> 里那份（后跟 <style>）；<svg> 里还有一份同文的 <title>，所以原串带上下一行。")

_add("C19", MAIN, "图表", "身份行的状态在视图模型里写死", [(
    VIEW,
    "status, err := StatusForStop(in.StopReason)",
    "status, err := StatusForStop(StopCompleted)")],
    "状态一律按 completed 查表，不随 stop_reason 变；直接把那一项写成常量会让 status 未使用而编译不过。")

_add("C20", MAIN, "图表", "不用 html/template 的上下文转义", [(
    HTML,
    '"html/template"',
    '"text/template"')])

# ============================ 批次 2：其他（7 个）、抽样（8 个）、run.json（7 个）、摘要（6 个） ============================

_add("O1", MAIN, "其他", "缺口计算漏掉尾段", [(
    GAPS,
    L("\tif cursor < to {",
      "\t\tgaps = append(gaps, Gap{StartMS: cursor, EndMS: to})",
      "\t}"),
    "")], "删掉 dataset.Gaps 末尾补尾段缺口的分支；首段与中段照旧。")

_add("O2", MAIN, "其他", "缺口计算漏掉中段", [(
    GAPS,
    "if b.OpenTimeMS > cursor {",
    "if b.OpenTimeMS > cursor && cursor == from {")],
    "只有 cursor 仍等于区间起点（即首段缺口）时才记，中段缺口被漏掉。")

_add("O3", MAIN, "其他", "非测试代码引入浮点", [(
    LAYOUT,
    "return widest * 62 / 10",
    "return int(float64(widest) * 6.2)")],
    "纵轴标签宽度估算由整数运算改成经 float64 相乘（同时引入浮点类型与浮点字面量）。")

_add("O4", MAIN, "其他", "非测试代码调用 time.Now", [(
    FORMAT,
    L("func utcSecond(ms int64) string {",
      "\tt := time.UnixMilli(ms).UTC()"),
    L("func utcSecond(ms int64) string {",
      "\t_ = time.Now()",
      "\tt := time.UnixMilli(ms).UTC()"))],
    "调用后丢弃结果，行为不变，只有 AST 守卫能拦下。S7 订正：同 C10。")

_add("O5", MAIN, "其他", "非测试代码引用本地时区", [(
    FORMAT,
    L("func utcSecond(ms int64) string {",
      "\tt := time.UnixMilli(ms).UTC()"),
    L("func utcSecond(ms int64) string {",
      "\tt := time.UnixMilli(ms).In(time.Local)"))],
    "utcSecond 按本地时区格式化。S7 订正：同 C10，把 .UTC() 换成 .In(time.Local)。")

_add("O6", MAIN, "其他", "槽位宽度的上限不生效", [(
    LAYOUT,
    L("\tif slot > maxSlot {", "\t\tslot = maxSlot", "\t}", ""),
    "")])

_add("O7", MAIN, "其他", "槽位宽度的下限不生效", [(
    LAYOUT,
    L("\tif slot < minSlot {", "\t\tslot = minSlot", "\t}", ""),
    "")])

# ---- 抽样 ----

_add("P1", MAIN, "抽样", "桶宽向下取整", [(
    LAYOUT,
    "w := (n + sampleBuckets - 1) / sampleBuckets",
    "w := n / sampleBuckets")],
    "与 QS-Q23 是同一处编辑。")

_add("P2", MAIN, "抽样", "丢桶内首尾根", [(
    LAYOUT,
    "\t\t\tkept[b], kept[e-1] = true, true\n",
    "")],
    "与 QS-Q20 是同一处编辑。")

_add("P3", MAIN, "抽样", "只给第一个连续段分桶（其余段的根丢失）", [(
    LAYOUT,
    "for _, sg := range segmentsOf(bars) {",
    "for _, sg := range segmentsOf(bars)[:1] {")],
    "只遍历第一个连续段；锚点并入之后仍会保住带标记的根，其余段的常规点全部丢失。")

_add("P4", MAIN, "抽样", "渲染器不把锚点传给抽样", [(
    CHARTS,
    "kept := Sample(bars, ser, anchors)",
    "kept := Sample(bars, ser, nil)")])

_add("P5", MAIN, "抽样", "抽样后按保留序号重排横坐标", [
    (CHARTS,
     L("\tfor _, i := range kept {",
       "\t\tif segOf[i] != prev {",
       "\t\t\tflush()",
       "\t\t}",
       "\t\tlx, ly = xm.center(i), y(i)"),
     L("\tfor k, i := range kept {",
       "\t\tif segOf[i] != prev {",
       "\t\t\tflush()",
       "\t\t}",
       "\t\tlx, ly = xm.center(k), y(i)")),
    (CHARTS,
     L("\tfor _, i := range kept {", "\t\tx, yy := xm.center(i), y(i)"),
     L("\tfor k, i := range kept {", "\t\tx, yy := xm.center(k), y(i)")),
], "折线（polyline）与阶梯线（stepLine）都改成按「这是第几个保留点」而不是 K 线自己的下标取横坐标。")

_add("P6", MAIN, "抽样", "逐列汇总的阈值写成大于等于", [(
    CHARTS,
    "if len(anchors) > manyAnchors {",
    "if len(anchors) >= manyAnchors {")])

_add("P7", MAIN, "抽样", "细刻度带的阈值写成大于等于", [(
    CHARTS,
    "thin := len(signals) > manySignals",
    "thin := len(signals) >= manySignals")])

_add("P8", MAIN, "抽样", "纵轴按保留点而不是全部 K 线取范围", [(
    CHARTS,
    L("\tfor _, b := range bars {", "\t\tif b.Low < pLo {"),
    L("\tfor _, i := range Sample(bars, ser, nil) {", "\t\tb := bars[i]", "\t\tif b.Low < pLo {"))],
    "价格纵轴的高低价范围只扫抽样后常规保留的根（不含锚点）。RECORD 第 947 行说首轮的 P8 其实是"
    "「只扫前一半 K 线」，与清单的文字不符，这里按清单文字重写：若按含锚点的保留点取范围，"
    "最高价、最低价所在的根本身就是锚点，结果与原程序相同。净值、回撤两条纵轴的极值根由抽样规则本身保留，"
    "按保留点取范围与原程序相同，所以没有改。")

# ---- run.json ----

_add("R1", MAIN, "run.json", "config_sha256 取成信号文件指纹", [(
    VIEW, "in.ConfigSHA,", "in.SignalsSHA,")])

_add("R2", MAIN, "run.json", "signals_sha256 恒为空", [(
    VIEW, "in.SignalsSHA,", '"",')])

_add("R3", MAIN, "run.json", "signals 模式写出 strategy: null", [(
    JSON, 'json:"strategy,omitempty"', 'json:"strategy"')],
    "去掉 omitempty；signals 模式下 Strategy 为 nil，于是写出 null。")

_add("R4", MAIN, "run.json", "run_mode 写成 live", [
    (BACKTEST,
     L('\tfiles, last, err := (report.Input{', '\t\tCommand: "backtest", RunMode: report.RunModeReplay,'),
     L('\tfiles, last, err := (report.Input{', '\t\tCommand: "backtest", RunMode: report.RunModeLive,')),
    (BACKTEST,
     L('\tfiles, last, rerr := (report.Input{', '\t\tCommand: "backtest", RunMode: report.RunModeReplay,'),
     L('\tfiles, last, rerr := (report.Input{', '\t\tCommand: "backtest", RunMode: report.RunModeLive,')),
], "成功运行与失败运行两处一起改。")

_add("R5", MAIN, "run.json", "发布时第一个文件不是 run.json", [(
    VIEW,
    L('\t\t{Name: "run.json", Data: runJSON},', '\t\t{Name: "signals.csv", Data: SignalsCSV(rows)},'),
    L('\t\t{Name: "signals.csv", Data: SignalsCSV(rows)},', '\t\t{Name: "run.json", Data: runJSON},'))],
    "run.json 与 signals.csv 对调，run.json 排到第二个。")

_add("R6", MAIN, "run.json", "dataset 子对象的 missing_count 恒为 0", [(
    JSON, "MissingCount: m.MissingCount,", "MissingCount: 0,")])

_add("R7", MAIN, "run.json", "失败运行的 run.json 漏写信号指纹", [(
    BACKTEST,
    L("Result: ledger,", "\t\tSignalsSHA: signalsSHA,"),
    L("Result: ledger,", '\t\tSignalsSHA: "",'))],
    "只改 failedRun 里那一份；成功运行的那一份原串相同，所以带上前一行。")

# ---- 摘要 ----

_add("S1", MAIN, "摘要", "收益率取成最大回撤", [(
    JSON, "s.ReturnRatio.String(),", "s.MaxDrawdownRatio.String(),")],
    "改 summary.json 的 return_ratio。QS-Q37 改的是引擎摘要里的同一个字段。")

_add("S2", MAIN, "摘要", "internal_error 归为正常结束", [(
    JSON, "StatusFailed,\n}", "StatusCompleted,\n}")],
    "stopStatus 表的最后一项；为了不跨对齐空白，原串只取值与紧随的闭括号。")

_add("S3", MAIN, "摘要", "初始现金写成 JSON 数字", [
    (JSON,
     L('import (', '\t"encoding/json"', '\t"fmt"', '', '\t"example.com/quay/internal/dataset"'),
     L('import (', '\t"bytes"', '\t"encoding/json"', '\t"fmt"', '', '\t"example.com/quay/internal/dataset"')),
    (JSON,
     "func SummaryJSON(doc SummaryDoc) ([]byte, error) { return encodeJSON(doc) }",
     L("func SummaryJSON(doc SummaryDoc) ([]byte, error) {",
       "\traw, err := encodeJSON(doc)",
       "\tif err != nil {",
       "\t\treturn nil, err",
       "\t}",
       "\treturn bytes.Replace(raw, []byte(`\"initial_cash\": \"`+doc.InitialCash+`\"`), "
       "[]byte(`\"initial_cash\": `+doc.InitialCash), 1), nil",
       "}")),
], "summary.json 的 initial_cash 去掉引号写成 1000.00000000 这样的数字，键序不变。"
   "常规做法是把 SummaryDoc.InitialCash 改成 json.Number，但那要跨结构体字段的对齐空白匹配，"
   "所以改在序列化入口上。")

_add("S4", MAIN, "摘要", "最大回撤取末行", [(
    ENGINE,
    L("\tfor _, p := range e.equity {",
      "\t\tif p.Drawdown > s.MaxDrawdownRatio {",
      "\t\t\ts.MaxDrawdownRatio = p.Drawdown",
      "\t\t}",
      "\t}"),
    L("\tif n := len(e.equity); n > 0 {",
      "\t\ts.MaxDrawdownRatio = e.equity[n-1].Drawdown",
      "\t}"))],
    "引擎摘要里的最大回撤由逐行取最大值改成取末行（report.SummaryFrom 只拿得到摘要值，改不了这一项）。")

_add("S5", MAIN, "摘要", "schema_version 写成 2", [(
    JSON, "SchemaVersion = 1", "SchemaVersion = 2")],
    "常量被 run.json、summary.json、failure.json 共用，三个文件都变成 2。")

_add("S6", MAIN, "摘要", "摘要表比例的百分比取成回撤", [(
    VIEW, "Percent(s.ReturnRatio)", "Percent(s.MaxDrawdownRatio)")],
    "收益率一行的括号里显示最大回撤的百分比。")

# ============================ 批次 3：截断（10 个）、写入（6 个） ============================

_add("T1", MAIN, "截断", "未判定的信号行被写出", [(
    VIEW,
    L('\t\t\tif r.Result != "" {', "\t\t\t\trows = append(rows, r)", "\t\t\t}", ""),
    "\t\t\trows = append(rows, r)\n")],
    "失败运行不再过滤掉 Result 为空的行。与 QS-Q33 是同一处编辑。")

_add("T2", MAIN, "截断", "加载期已判定的 duplicate 行被漏写", [(
    VIEW,
    'if r.Result != "" {',
    'if r.Result != "" && r.Result != domain.ResultDuplicate {')])

_add("T3", MAIN, "截断", "signals_count 取输入行数", [(
    VIEW,
    "sum.SignalsCount = int64(len(rows))",
    "sum.SignalsCount = int64(len(in.Result.Signals))")],
    "与 QS-Q32 是同一处编辑。")

_add("T4", MAIN, "截断", "前缀重放多喂一根（到出错根）", [(
    BACKTEST,
    "replayPrefix(cfg, win, ds.Bars[:failedAt], rows)",
    "replayPrefix(cfg, win, ds.Bars[:failedAt+1], rows)")],
    "与 QS-Q31 是同一处编辑。出错下标至多是 len(bars)-1，所以切片不会越界；重放会再次撞上同一个错误。")

_add("T5", MAIN, "截断", "前缀重放按正常结束收尾而不是中断", [(
    BACKTEST,
    "eng.Finish(engine.StopInterrupted)",
    "eng.Finish(engine.StopCompleted)")],
    "与 QS-Q30 是同一处编辑。")

_add("T6", MAIN, "截断", "OnBar 出错时不记出错下标（不写失败目录）", [
    (BACKTEST,
     "return engine.Result{}, i, err",
     "return engine.Result{}, -1, err"),
    (BACKTEST,
     "\tfor i, c := range bars {\n\t\tif err := eng.OnBar(c); err != nil {",
     "\tfor _, c := range bars {\n\t\tif err := eng.OnBar(c); err != nil {"),
], "出错时一律返回 -1；循环变量 i 随之不再使用，所以循环头一并改成不取下标。")

_add("T7", MAIN, "截断", "溢出误判为 engine_invariant", [(
    ENGINE,
    "return domain.NewFault(domain.FaultInternal, domain.ReasonFixedPointOverflow, \"\",",
    "return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, \"\",")],
    "改 arithmeticFault 里溢出分支的原因码；消息不变。")

_add("T8", MAIN, "截断", "出错根的序号多算一根", [(
    ENGINE,
    '"（第 %d 根，开盘 %s）", e.bars+1,',
    '"（第 %d 根，开盘 %s）", e.bars+2,')],
    "引擎给错误消息追加的根序号多 1。")

_add("T9", MAIN, "截断", "内部错误一律不写失败目录", [(
    BACKTEST,
    "f.Kind != domain.FaultInternal {",
    "f.Kind == domain.FaultInternal {")],
    "判定写反：内部错误直接退回只有 stderr。")

_add("T10", MAIN, "截断", "failure.json 接受清单外的原因码", [(
    JSON,
    L('\tif !domain.IsFailureReason(f.Reason) {',
      '\t\treturn nil, fmt.Errorf("原因码 %q 不在 failure.json 的封闭清单内", f.Reason)',
      "\t}", ""),
    "")])

# ---- 写入 ----

_add("W1", MAIN, "写入", "摘要不在最后写", [
    (FS,
     L("func Publish(fs FS, dir string, files []File, last File) error {", "\tfor _, f := range files {"),
     L("func Publish(fs FS, dir string, files []File, last File) error {",
       "\tif err := writeOne(fs, dir, last); err != nil {",
       "\t\treturn err",
       "\t}",
       "\tfor _, f := range files {")),
    (FS, L("\treturn writeOne(fs, dir, last)", "}"), L("\treturn nil", "}")),
], "收尾标记 summary.json 挪到最前面写，其余六个文件的顺序不变。")

_add("W2", MAIN, "写入", "写入失败后不清理目录", [(
    BACKTEST,
    r'&plain{fmt.Errorf("%w\n%s", err, report.CleanupOnFailure(in.fs, in.out))}',
    r'&plain{fmt.Errorf("%w\n输出目录 %s 未清理", err, in.out)}')],
    "成功运行的发布失败后不再调用清理；第二行换成一句说明。失败运行那条路径的清理由共识第 13 条单列，没有改。")

_add("W3", MAIN, "写入", "清理失败时仍写「已删除」", [(
    FS,
    L('\tif err := fs.RemoveAll(dir); err != nil {',
      '\t\treturn fmt.Sprintf("清理输出目录 %s 失败: %v，请手动删除", dir, err)',
      "\t}", ""),
    "\t_ = fs.RemoveAll(dir)\n")])

_add("W4", MAIN, "写入", "输出目录已存在也放行", [(
    FS,
    "if err := fs.Mkdir(dir); err != nil {",
    "if err := fs.Mkdir(dir); err != nil && !errors.Is(err, os.ErrExist) {")],
    "把「已存在」当成建目录成功；父目录不存在等其他错误照旧。")

_add("W5", MAIN, "写入", "失败运行在目录已存在时照常写入", [(
    BACKTEST,
    "if mkdirErr := report.CreateDir(in.fs, in.out); mkdirErr != nil {",
    'if mkdirErr := report.CreateDir(in.fs, in.out); mkdirErr != nil && mkdirErr.(*domain.Fault).Reason != "out_exists" {')],
    "只放过 out_exists（往预存目录里写失败输出）；父目录不存在、建目录失败照旧不写。")

FAILED_CREATE = L(
    '\tif mkdirErr := report.CreateDir(in.fs, in.out); mkdirErr != nil {',
    "\t\t// 目录已被占用、父目录不存在或建目录失败：不写任何文件，预存目录不动。",
    "\t\treturn finish(\"失败详情未写出：\" + strings.ReplaceAll(mkdirErr.Error(), \"\\n\", \"；\"))",
    "\t}",
)
_add("W6", MAIN, "写入", "全部字节不是先在内存生成（建目录先于渲染）", [
    # 成功运行：建目录挪到渲染之前
    (BACKTEST,
     L("\tif err := report.CreateDir(in.fs, in.out); err != nil {", '\t\treturn "", &plain{err}', "\t}",
       "\tif err := report.Publish(in.fs, in.out, files, last); err != nil {"),
     "\tif err := report.Publish(in.fs, in.out, files, last); err != nil {"),
    (BACKTEST,
     "\t// 全部计算成功后、建目录之前，把七个文件都在内存里渲染好：渲染错误不会留下半成品目录。\n",
     L("\tif err := report.CreateDir(in.fs, in.out); err != nil {", '\t\treturn "", &plain{err}', "\t}",
       "\t// 全部计算成功后、建目录之前，把七个文件都在内存里渲染好：渲染错误不会留下半成品目录。") + "\n"),
    # 失败运行：同样把建目录挪到渲染之前
    (BACKTEST,
     L("\t\t// 重放后的账本渲染不出失败输出：退回只有 stderr。", "\t\treturn err", "\t}", FAILED_CREATE,
       "\tif perr := report.Publish("),
     L("\t\t// 重放后的账本渲染不出失败输出：退回只有 stderr。", "\t\treturn err", "\t}",
       "\tif perr := report.Publish(")),
    (BACKTEST,
     L("\tfiles, last, rerr := (report.Input{", '\t\tCommand: "backtest", RunMode: report.RunModeReplay,'),
     L(FAILED_CREATE, "\tfiles, last, rerr := (report.Input{", '\t\tCommand: "backtest", RunMode: report.RunModeReplay,')),
], "成功与失败两条路径都把建目录挪到 Files() 之前。成功路径上渲染失败在 S3 不可达，"
   "检出靠失败路径：失败输出渲染不出时目录已经建了。")

# ============================ 批次 4：量化席（45 个） ============================
# 量化席清单里有几条与主 Agent 首轮的条目说的是同一处改动（Q02=C2、Q15=C12、Q20=P2、Q21=TS-P9、
# Q23=P1、Q25=C4、Q30=T5、Q31=T4、Q32=T3、Q33=T1）；RECORD 把它们分开计数，这里照旧分开定义。

_add("QS-Q01-signal-previous-minute", QUANT, "量化席", "信号画在可用时刻的前一分钟（SMA 信号会落到产生它的那根）", [(
    CHARTS,
    "if i, ok := slotOf[t-t%domain.BarMs]; ok {",
    "if i, ok := slotOf[t-t%domain.BarMs-domain.BarMs]; ok {")],
    "locate 里查槽位用「可用时刻所在分钟再往前一分钟」。")

_add("QS-Q02-fill-at-recorded-time", QUANT, "量化席", "成交画在记录时刻所在的那根", [(
    CHARTS,
    "i, ok := slotOf[f.ModeledFillTimeMS]",
    "i, ok := slotOf[f.RecordedAtMS]")],
    "与 C2 是同一处编辑。")

_add("QS-Q03-fill-y-at-open", QUANT, "量化席", "成交点的纵坐标用开盘价而不是成交价", [(
    CHARTS,
    "fills[k].Y = py(fills[k].price)",
    "fills[k].Y = py(bars[fills[k].slot].Open)")])

_add("QS-Q04-signal-hover-no-available", QUANT, "量化席", "信号悬浮的可用时刻写成事件时刻", [(
    CHARTS,
    "utcSecond(s.EventTimeMS), utcSecond(s.AvailableAtMS))",
    "utcSecond(s.EventTimeMS), utcSecond(s.EventTimeMS))")])

_add("QS-Q05-peak-from-first-equity", QUANT, "量化席", "峰值从首根净值起算而不是初始现金", [(
    CHARTS,
    "peak := res.Summary.InitialCash",
    "peak := res.Equity[0].Equity")])

_add("QS-Q06-peak-reset-at-gap", QUANT, "量化席", "峰值在缺口处重置（违反「跨缺口不重置」）", [(
    CHARTS,
    L("\tfor i, p := range res.Equity {", "\t\tif p.Equity > peak {"),
    L("\tfor i, p := range res.Equity {",
      "\t\tif i > 0 && p.BarOpenTimeMS != res.Equity[i-1].BarOpenTimeMS+domain.BarMs {",
      "\t\t\tpeak = res.Summary.InitialCash",
      "\t\t}",
      "\t\tif p.Equity > peak {"))],
    "peaksOf 拿不到 K 线，用相邻两行净值的开盘时刻是否相隔一个周期来认缺口；缺口后的第一行把峰值重置为初始现金。")

_add("QS-Q07-step-vertical-first", QUANT, "量化席", "阶梯线先垂直后水平", [(
    CHARTS,
    'fmt.Sprintf("%d,%d", x, ly), fmt.Sprintf("%d,%d", x, yy))',
    'fmt.Sprintf("%d,%d", lx, yy), fmt.Sprintf("%d,%d", x, yy))')],
    "由「先水平到新的一列、再垂直到新的值」改成「先在原来那一列垂直到新的值、再水平过去」。")

_add("QS-Q08-step-not-broken-at-gap", QUANT, "量化席", "阶梯线在缺口处不断开", [(
    CHARTS, STEPLINE_OLD, STEPLINE_NEW)], NOTES_BREAK)

_add("QS-Q09-equity-not-broken-at-gap", QUANT, "量化席", "净值/回撤折线在缺口处不断开", [(
    CHARTS, POLYLINE_OLD, POLYLINE_NEW)], NOTES_BREAK)

_add("QS-Q10-hover-peak-is-equity", QUANT, "量化席", "悬浮里的峰值写成净值", [(
    CHARTS,
    "when, p.Equity, unit, peaks[i], unit, p.Drawdown",
    "when, p.Equity, unit, p.Equity, unit, p.Drawdown")])

_add("QS-Q11-hover-time-is-available", QUANT, "量化席", "逐列悬浮的时刻用可用时刻而不是开盘时刻", [(
    CHARTS,
    "when := utcSecond(bars[i].OpenTimeMS)",
    "when := utcSecond(bars[i].AvailableAtMS)")])

_add("QS-Q12-fill-not-anchored", QUANT, "量化席", "成交所在根不并入锚点", [(
    CHARTS,
    L("\t\tanchor[i] = true", "\t\tfills = append(fills, Marker{"),
    "\t\tfills = append(fills, Marker{")],
    "与 TS-F1 是同一处编辑。")

_add("QS-Q13-signal-not-anchored", QUANT, "量化席", "信号所在根不并入锚点", [(
    CHARTS,
    L("\t\tif slot >= 0 {", "\t\t\tanchor[slot] = true", "\t\t}", ""),
    "")],
    "与 TS-F2 是同一处编辑。")

_add("QS-Q14-newhigh-anchor-off-by-one", QUANT, "量化席", "创新高的根错位一根", [(
    CHARTS, NEWHIGH_OLD,
    L("\t\tif i > 0 {", "\t\t\tanchor[i-1] = true", "\t\t}", "\t}", "\tfor i := range bars {"))],
    "并入的是创新高那根的前一根（首根没有前一根，跳过）。")

_add("QS-Q15-newhigh-anchor-dropped", QUANT, "量化席", "创新高的根不并入锚点", [(
    CHARTS, NEWHIGH_OLD,
    L("\t}", "\tfor i := range bars {"))],
    "与 C12 是同一处编辑。")

_add("QS-Q16-hilo-anchor-dropped", QUANT, "量化席", "最高价、最低价所在根不并入锚点", [(
    CHARTS,
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = true, true, true",
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = false, false, true")])

_add("QS-Q17-maxdd-anchor-dropped", QUANT, "量化席", "最大回撤所在根不并入锚点", [(
    CHARTS,
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = true, true, true",
    "anchor[hiAt], anchor[loAt], anchor[ddAt] = true, true, false")])

_add("QS-Q18-ties-take-latest-sample", QUANT, "量化席", "抽样并列时取序号最大（最小值）", [(
    LAYOUT,
    "if vals[i] < vals[lo] {",
    "if vals[i] <= vals[lo] {")],
    "只有最小值一侧改成并列取后者；TS-P10 是两侧都改。")

_add("QS-Q19-ties-take-latest-anchors", QUANT, "量化席", "最大回撤并列时取序号最大", [(
    CHARTS,
    "if res.Equity[i].Drawdown > maxDD {",
    "if res.Equity[i].Drawdown >= maxDD {")])

_add("QS-Q20-bucket-first-last-dropped", QUANT, "量化席", "丢掉桶内首尾根", [(
    LAYOUT,
    "\t\t\tkept[b], kept[e-1] = true, true\n",
    "")],
    "与 P2 是同一处编辑。")

_add("QS-Q21-bucket-crosses-gap", QUANT, "量化席", "桶跨缺口", [(
    LAYOUT,
    "\tfor _, sg := range segmentsOf(bars) {",
    "\tfor _, sg := range []segment{{start: 0, end: n}} {")],
    "不再按连续段分桶，改成把全部 K 线当成 [0,n) 一段、每 w 根一桶，桶可以跨过缺口。与 TS-P9 是同一处编辑。")

_add("QS-Q22-segments-never-split", QUANT, "量化席", "连续性判定失效：全部 K 线算一段", [(
    LAYOUT,
    "if i == 0 || bars[i].OpenTimeMS != bars[i-1].CloseTimeMS {",
    "if i == 0 {")],
    "segmentsOf 不再比较相邻两根是否首尾相接，只在首根处开新段。")

_add("QS-Q23-width-floor", QUANT, "量化席", "桶宽向下取整", [(
    LAYOUT,
    "w := (n + sampleBuckets - 1) / sampleBuckets",
    "w := n / sampleBuckets")],
    "与 P1 是同一处编辑。")

_add("QS-Q24-equity-axis-excludes-cash", QUANT, "量化席", "净值纵轴不含初始现金", [(
    CHARTS,
    "eLo, eHi := res.Summary.InitialCash, res.Summary.InitialCash",
    "eLo, eHi := ser.equity[0], ser.equity[0]")],
    "净值范围的初值由初始现金改成首根净值。与 X-equity-axis-no-initial 是同一处编辑。")

_add("QS-Q25-price-axis-excludes-fills", QUANT, "量化席", "价格纵轴不含成交价", [(
    CHARTS,
    L("\tfor _, f := range res.Fills {",
      "\t\tif f.Price < pLo {",
      "\t\t\tpLo = f.Price",
      "\t\t}",
      "\t\tif f.Price > pHi {",
      "\t\t\tpHi = f.Price",
      "\t\t}",
      "\t}"),
    "")],
    "与 C4 是同一处编辑。")

_add("QS-Q26-price-axis-close-only", QUANT, "量化席", "价格纵轴只按收盘价（不含高低价）", [
    (CHARTS, "if b.Low < pLo {", "if b.Close < pLo {"),
    (CHARTS, "if b.High > pHi {", "if b.Close > pHi {"),
])

_add("QS-Q27-drawdown-axis-not-from-zero", QUANT, "量化席", "回撤纵轴退化（不区分各点）", [(
    CHARTS,
    "da := newAxis(0, dHi, valueTop, ddPlotH)",
    "da := newAxis(0, 0, valueTop, ddPlotH)")],
    "回撤纵轴的范围恒为 0 到 0，只剩一条刻度，所有回撤点落在绘图区正中。")

_add("QS-Q28-wick-open-to-close", QUANT, "量化席", "影线画成开到收", [(
    CHARTS,
    "WickY1: y(b.High), WickY2: y(b.Low)",
    "WickY1: y(b.Open), WickY2: y(b.Close)")])

_add("QS-Q29-maxdd-marker-last", QUANT, "量化席", "最大回撤点画在最后一根", [(
    CHARTS,
    'Kind: "maxdd", X: xm.center(ddAt), Y: dy(maxDD),',
    'Kind: "maxdd", X: xm.center(len(bars) - 1), Y: dy(maxDD),')],
    "只改横坐标；纵坐标、data-t 与悬浮文字仍是最大回撤所在那根的。")

_add("QS-Q30-replay-finish-completed", QUANT, "量化席", "失败账本按正常结束收尾", [(
    BACKTEST,
    "eng.Finish(engine.StopInterrupted)",
    "eng.Finish(engine.StopCompleted)")],
    "与 T5 是同一处编辑。")

_add("QS-Q31-replay-one-more-bar", QUANT, "量化席", "失败账本多喂一根（出错根）", [(
    BACKTEST,
    "replayPrefix(cfg, win, ds.Bars[:failedAt], rows)",
    "replayPrefix(cfg, win, ds.Bars[:failedAt+1], rows)")],
    "与 T4 是同一处编辑。")

_add("QS-Q32-signals-count-input-rows", QUANT, "量化席", "失败摘要的 signals_count 取未过滤的行数", [(
    VIEW,
    "sum.SignalsCount = int64(len(rows))",
    "sum.SignalsCount = int64(len(in.Result.Signals))")],
    "与 T3 是同一处编辑。")

_add("QS-Q33-unjudged-rows-written", QUANT, "量化席", "未判定的信号行被写出", [(
    VIEW,
    L('\t\t\tif r.Result != "" {', "\t\t\t\trows = append(rows, r)", "\t\t\t}", ""),
    "\t\t\trows = append(rows, r)\n")],
    "与 T1 是同一处编辑。")

_add("QS-Q34-prejudged-rows-dropped", QUANT, "量化席", "加载期已判定的区间外/重复行被漏写", [(
    VIEW,
    'if r.Result != "" {',
    'if r.Result != "" && r.Result != domain.ResultDuplicate && r.Result != domain.ResultOutsideWindow {')],
    "同时漏掉 duplicate 与 outside_window 两类；T2 只漏 duplicate。")

_add("QS-Q35-summary-percent-shift", QUANT, "量化席", "百分比小数点少移一位", [(
    FORMAT,
    'return fmt.Sprintf("%s%d.%06d%%", sign, units/1_000_000, units%1_000_000)',
    'return fmt.Sprintf("%s%d.%07d%%", sign, units/10_000_000, units%10_000_000)')],
    "百分比由「比例乘 100」变成「比例乘 10」，小数位相应多留一位。")

_add("QS-Q36-summary-final-equity-first-row", QUANT, "量化席", "摘要的期末净值取首行", [(
    ENGINE,
    "s.FinalEquity = e.equity[n-1].Equity",
    "s.FinalEquity = e.equity[0].Equity")])

_add("QS-Q37-return-ratio-is-maxdd", QUANT, "量化席", "摘要的收益率写成最大回撤", [(
    ENGINE,
    "if s.ReturnRatio, err = domain.RatioRound(diff, s.InitialCash); err != nil {",
    L("s.ReturnRatio = s.MaxDrawdownRatio",
      "\tif _, err = domain.RatioRound(diff, s.InitialCash); err != nil {"))],
    "引擎摘要里的 ReturnRatio 直接取最大回撤；溢出检查照做。S1 改的是 report 序列化时的同一个字段。")

_add("QS-Q45-maxdd-title-time-available", QUANT, "量化席", "最大回撤点悬浮的时刻用可用时刻", [(
    CHARTS,
    "utcSecond(bars[ddAt].OpenTimeMS)),",
    "utcSecond(bars[ddAt].AvailableAtMS)),")])

_add("QS-Q46-maxdd-data-t-available", QUANT, "量化席", "最大回撤点的 data-t 用可用时刻", [(
    CHARTS,
    "strconv.FormatInt(bars[ddAt].OpenTimeMS, 10)",
    "strconv.FormatInt(bars[ddAt].AvailableAtMS, 10)")])

_add("QS-Q47-fill-hover-times-swapped", QUANT, "量化席", "成交悬浮的模拟时刻与记录时刻对调", [(
    CHARTS,
    "utcSecond(f.ModeledFillTimeMS), utcSecond(f.RecordedAtMS))",
    "utcSecond(f.RecordedAtMS), utcSecond(f.ModeledFillTimeMS))")])

_add("QS-Q48-fill-hover-recorded-is-modeled", QUANT, "量化席", "成交悬浮的记录时刻写成模拟时刻", [(
    CHARTS,
    "utcSecond(f.ModeledFillTimeMS), utcSecond(f.RecordedAtMS))",
    "utcSecond(f.ModeledFillTimeMS), utcSecond(f.ModeledFillTimeMS))")])

XTICK_LABEL = "Label: axisLabel(bars[i].OpenTimeMS, withDate)})"
_add("QS-Q51-xtick-labels-all-first", QUANT, "量化席", "横轴时间标签全部写成首根的时刻", [(
    CHARTS, XTICK_LABEL, "Label: axisLabel(bars[0].OpenTimeMS, withDate)})")])

_add("QS-Q52-xtick-labels-by-pixel", QUANT, "量化席", "横轴时间标签按别的根推算", [(
    CHARTS, XTICK_LABEL,
    "Label: axisLabel(bars[min((x-xm.plotX)/xm.slotW, n-1)].OpenTimeMS, withDate)})")],
    "由标签的横坐标反推根序号（忽略了缺口色带占的宽度），带缺口的版面上会推到别的根上。"
    "TS-T1 是按像素位置对时间做线性插值，两者不同。")

REPLAY_NEW = "eng, err := engine.New(cfg, cfg.Strategy, win, rows)"
_add("QS-Q66-replay-window-not-sparse", QUANT, "量化席", "失败重放不沿用 sparse 标记（稀疏数据集上失败时写不出失败目录）", [(
    BACKTEST, REPLAY_NEW,
    "eng, err := engine.New(cfg, cfg.Strategy, engine.Window{FromMS: win.FromMS, ToMS: win.ToMS}, rows)")],
    "重放的区间只带 from_ms、to_ms，Sparse 取零值。与 X-sparse-replay 是同一处编辑。")

_add("QS-Q67-replay-window-shifted", QUANT, "量化席", "失败重放的区间起点偏移一分钟", [(
    BACKTEST, REPLAY_NEW,
    "eng, err := engine.New(cfg, cfg.Strategy, engine.Window{FromMS: win.FromMS - domain.BarMs, "
    "ToMS: win.ToMS, Sparse: win.Sparse}, rows)")],
    "重放的区间起点比数据集的 from_ms 早一分钟。")

# ============================ 批次 5：测试席（32 个） ============================

_add("TS-A1", TEST, "测试席", "价格纵轴忽略最高价/最低价，只按开盘价与成交价取范围（最高价、最低价所在的根仍是锚点）", [
    (CHARTS, "if b.Low < pLo {", "if b.Open < pLo {"),
    (CHARTS, "if b.High > pHi {", "if b.Open > pHi {"),
])

_add("TS-A2", TEST, "测试席", "价格纵轴下端不含成交价（只去掉下侧）", [(
    CHARTS,
    L("\t\tif f.Price < pLo {", "\t\t\tpLo = f.Price", "\t\t}", ""),
    "")])

_add("TS-A3", TEST, "测试席", "回撤纵轴上界放大一倍", [(
    CHARTS,
    "da := newAxis(0, dHi, valueTop, ddPlotH)",
    "da := newAxis(0, dHi*2, valueTop, ddPlotH)")])

_add("TS-A4", TEST, "测试席", "【对照】净值纵轴上界不随净值抬升（恒为初始现金）", [(
    CHARTS,
    L("\t\tif v > eHi {", "\t\t\teHi = v", "\t\t}", ""),
    "")])

_add("TS-A5", TEST, "测试席", "【对照】净值纵轴下界不随净值下移（恒为初始现金）", [(
    CHARTS,
    L("\t\tif v < eLo {", "\t\t\teLo = v", "\t\t}", ""),
    "")])

_add("TS-E1", TEST, "测试席", "净值与回撤图的逐根悬浮列没有 <title>（不可悬浮）", [(
    TMPL,
    '{{with .Bar}} data-bar="{{.}}"{{end}}><title>{{.Title}}</title></rect>',
    '{{with .Bar}} data-bar="{{.}}"{{end}}></rect>')],
    "色带也用 <title>{{.Title}}</title></rect>，所以原串带上悬浮列独有的 data-bar 一段。")

_add("TS-F1", TEST, "测试席", "渲染器只丢掉成交锚点（信号锚点、新高、极值锚点照旧）", [(
    CHARTS,
    L("\t\tanchor[i] = true", "\t\tfills = append(fills, Marker{"),
    "\t\tfills = append(fills, Marker{")],
    "与 QS-Q12 是同一处编辑。")

_add("TS-F2", TEST, "测试席", "渲染器只丢掉信号锚点", [(
    CHARTS,
    L("\t\tif slot >= 0 {", "\t\t\tanchor[slot] = true", "\t\t}", ""),
    "")],
    "与 QS-Q13 是同一处编辑。")

FS_STAT = "func (OSFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(name) }"

_add("TS-G1", TEST, "测试席", "非测试代码调用 os.LookupEnv（不在禁止清单里）", [(
    FS, FS_STAT,
    L("func (OSFS) Stat(name string) (fs.FileInfo, error) {",
      '\t_, _ = os.LookupEnv("PATH")',
      "\treturn os.Stat(name)",
      "}"))],
    "说明里的「不在禁止清单里」是复核前的状态；清单后来补上了 os.LookupEnv。调用后丢弃结果，行为不变。")

_add("TS-G2", TEST, "测试席", "非测试代码经别名导入调用 time.Now（守卫按包名匹配，别名可绕过）", [
    (FS,
     L('\t"os"', '\t"path/filepath"', "", '\t"example.com/quay/internal/domain"', ")"),
     L('\t"os"', '\t"path/filepath"', '\ttm "time"', "", '\t"example.com/quay/internal/domain"', ")")),
    (FS, FS_STAT,
     L("func (OSFS) Stat(name string) (fs.FileInfo, error) {",
      "\t_ = tm.Now()",
      "\treturn os.Stat(name)",
      "}")),
], "以别名 tm 导入 time 后调用 tm.Now；「别名可绕过」是复核前的状态，守卫后来改成按导入路径匹配。")

_add("TS-H1", TEST, "测试席", "成交点悬浮里名义额与手续费对调", [(
    CHARTS,
    "f.Price, unit, f.Notional, unit, f.Fee, unit,",
    "f.Price, unit, f.Fee, unit, f.Notional, unit,")])

_add("TS-H2", TEST, "测试席", "净值图逐根悬浮里净值与峰值对调", [(
    CHARTS,
    "when, p.Equity, unit, peaks[i], unit, p.Drawdown",
    "when, peaks[i], unit, p.Equity, unit, p.Drawdown")])

_add("TS-H3", TEST, "测试席", "K 线悬浮里最高价与最低价对调", [(
    CHARTS,
    "utcSecond(b.OpenTimeMS), b.Open, b.High, b.Low, b.Close, b.Volume, base)",
    "utcSecond(b.OpenTimeMS), b.Open, b.Low, b.High, b.Close, b.Volume, base)")])

_add("TS-H4", TEST, "测试席", "信号点悬浮不显示事件时刻与可用时刻", [(
    CHARTS,
    '\tfmt.Fprintf(&b, "\\n事件 %s\\n可用 %s", utcSecond(s.EventTimeMS), utcSecond(s.AvailableAtMS))\n',
    "")])

_add("TS-M1", TEST, "测试席", "摘要表「成交笔数」显示成信号条数（两条黄金路径里这两个数恰好相等：2 与 2、1 与 1）", [(
    VIEW,
    'strconv.FormatInt(s.FillsCount, 10), Unit: "笔"',
    'strconv.FormatInt(s.SignalsCount, 10), Unit: "笔"')])

_add("TS-N1", TEST, "测试席", "图注「另有 N 条区间外、M 条重复信号未画出」的两个计数对调", [(
    CHARTS,
    '"另有 %d 条区间外、%d 条重复信号未画出。", outside, dups)',
    '"另有 %d 条区间外、%d 条重复信号未画出。", dups, outside)')])

_add("TS-N2", TEST, "测试席", "数据质量块「缺口 N 段，共 M 根」的两个计数对调", [(
    TABLES,
    'fmt.Sprintf("%d 段，共 %d 根", len(in.Gaps), q.GapTotal))',
    'fmt.Sprintf("%d 段，共 %d 根", q.GapTotal, len(in.Gaps)))')])

_add("TS-N3", TEST, "测试席", "异常提示行「缺口 N 段、共 M 根」的两个计数对调", [(
    VIEW,
    "len(gaps), total))",
    "total, len(gaps)))")])

SUCCESS_LIST = 'SuccessFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "report.html", "summary.json"}'
FAILURE_LIST = 'FailureFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "failure.json", "summary.json"}'
_add("TS-O1", TEST, "测试席", "【三点协同】orders.csv 与 fills.csv 对调（常量表与实际发布同时改）", [
    (FS, SUCCESS_LIST, SUCCESS_LIST.replace('"orders.csv", "fills.csv"', '"fills.csv", "orders.csv"')),
    (FS, FAILURE_LIST, FAILURE_LIST.replace('"orders.csv", "fills.csv"', '"fills.csv", "orders.csv"')),
    (VIEW,
     L('\t\t{Name: "orders.csv", Data: OrdersCSV(in.Result.Orders)},',
       '\t\t{Name: "fills.csv", Data: FillsCSV(in.Result.Fills)},'),
     L('\t\t{Name: "fills.csv", Data: OrdersCSV(in.Result.Orders)},',
       '\t\t{Name: "orders.csv", Data: FillsCSV(in.Result.Fills)},')),
], "三处一起改：SuccessFiles、FailureFiles 两张常量表与 Files() 里的实际文件名。"
   "LedgerFiles（只列名字、不带顺序语义）没有动。")

_add("TS-P9", TEST, "测试席", "桶跨缺口（全程按根序号分桶，不按连续段）", [(
    LAYOUT,
    "\tfor _, sg := range segmentsOf(bars) {",
    "\tfor _, sg := range []segment{{start: 0, end: n}} {")],
    "与 QS-Q21 是同一处编辑。")

_add("TS-P10", TEST, "测试席", "并列时取序号最大的一根（< 与 > 改成 <= 与 >=）", [
    (LAYOUT, "if vals[i] < vals[lo] {", "if vals[i] <= vals[lo] {"),
    (LAYOUT, "if vals[i] > vals[hi] {", "if vals[i] >= vals[hi] {"),
])

_add("TS-Q1", TEST, "测试席", "数据质量块「已处理根数」多写一根", [(
    TABLES,
    "strconv.FormatInt(int64(n), 10)",
    "strconv.FormatInt(int64(n+1), 10)")])

_add("TS-Q2", TEST, "测试席", "数据质量块「零成交量的根数」恒为 0", [(
    TABLES,
    "strconv.FormatInt(zeroVol, 10)",
    "strconv.FormatInt(0, 10)")])

_add("TS-R1", TEST, "测试席", "失败详情因父目录不存在或建目录失败而未写出时，不再写第二行说明（目录已存在的情形照旧）", [(
    BACKTEST,
    "\t\treturn finish(\"失败详情未写出：\" + strings.ReplaceAll(mkdirErr.Error(), \"\\n\", \"；\"))\n\t}\n",
    L("\t\tvar dirErr *domain.Fault",
      "\t\tif errors.As(mkdirErr, &dirErr) && dirErr.Reason != \"out_exists\" {",
      "\t\t\treturn err",
      "\t\t}",
      "\t\treturn finish(\"失败详情未写出：\" + strings.ReplaceAll(mkdirErr.Error(), \"\\n\", \"；\"))",
      "\t}", ""))],
    "只对 out_exists 保留第二行说明；其余建目录错误原样返回原错误（第一行仍是运行错误，溢出指引照附）。")

CIRCLE_MARK = ('<circle class="{{.Class}}" cx="{{.X}}" cy="{{.Y}}" r="{{.R}}" '
               'data-kind="{{.Kind}}"{{with .Source}} data-source="{{.}}"{{end}}{{with .ID}} data-id="{{.}}"{{end}}')
_add("TS-S2", TEST, "测试席", "信号点的 data-id 写成常量（不取信号自己的 id）", [(
    TMPL, CIRCLE_MARK,
    CIRCLE_MARK.replace('{{with .ID}} data-id="{{.}}"{{end}}',
                        '{{if eq .Kind "signal"}} data-id="signal"{{else}}{{with .ID}} data-id="{{.}}"{{end}}{{end}}'))],
    "画信号点的 circle 分支（非细刻度）里，信号点的 data-id 恒为 signal；成交点、最大回撤点的 data-id 照旧。"
    "rect 与 circle 两个分支的这段文本相同，所以原串从 <circle 起头。")

_add("TS-T1", TEST, "测试席", "横轴时间标签按像素位置线性推算，而不是取该槽位 K 线的真实开盘时刻", [(
    CHARTS, XTICK_LABEL,
    "Label: axisLabel(bars[0].OpenTimeMS+int64((x-xm.center(0))/xm.slotW)*domain.BarMs, withDate)})")],
    "由首根时刻按像素距离线性推算；没有缺口的版面推算结果恰好等于真实开盘时刻，带缺口的版面会错。")

_add("TS-T3", TEST, "测试席", "缺口带标签不抽稀", [(
    CHARTS,
    "if x-last >= bandLabelGap {",
    "if x-last >= 0 {")])

_add("TS-T4", TEST, "测试席", "横轴时间标签永不带日期（窗口超过一天时也不带）", [(
    CHARTS,
    "withDate := in.Meta.ToMS-in.Meta.FromMS > 24*60*60*1000",
    "withDate := false")])

_add("TS-TM1", TEST, "测试席", "细刻度带的刻度没有 <title>（不可悬浮）", [(
    TMPL,
    ">{{with .Title}}<title>{{.}}</title>{{end}}</rect>{{else}}",
    "></rect>{{else}}")],
    "只改 marker 模板里细刻度的 rect 分支。")

_add("TS-X1", TEST, "测试席", "横轴时间标签画到 viewBox 之外（纵坐标下移 100 像素）", [(
    CHARTS,
    "c.XTicks = xTicks(xm, bars, top+plotH+18, withDate)",
    "c.XTicks = xTicks(xm, bars, top+plotH+118, withDate)")])

_add("TS-Y1", TEST, "测试席", "像素换算的并列半像素向下取整（>= 写成 >）", [(
    LAYOUT,
    "if r.Lsh(r, 1).Cmp(span) >= 0 {",
    "if r.Lsh(r, 1).Cmp(span) > 0 {")])

_add("TS-T2", TEST, "测试席", "横轴时间标签不抽稀（每 step 根都画，间距条件恒真）【等价，存活】", [(
    CHARTS,
    "if x-last >= gap {",
    "if x-last >= 0 {")],
    "间距条件恒真（相邻候选标签的横坐标递增），每个候选都画。RECORD 标为等价变异，应当存活。")

# ============================ 批次 6：新增行为（20 个） ============================

_add("X-band-seconds", MAIN, "新增行为", "色带悬浮的时刻不带秒", [(
    CHARTS,
    "utcSecond(g.StartMS), utcSecond(g.EndMS), g.Minutes())",
    "axisLabel(g.StartMS, true), axisLabel(g.EndMS, true), g.Minutes())")],
    "起止时刻改用横轴标签那种不带秒的写法（01-02 15:04）。")

_add("X-dash-note", MAIN, "新增行为", "订单表后没有对「—」的说明", [(
    TMPL,
    '<p class="muted">「—」表示没有这一项：未成交的订单没有成交明细，已成交的订单没有原因。</p>',
    "")],
    "删掉那段文字，外层的 {{if .Orders.Rows}} 留着（输出空行）。")

_add("X-dated-gap", MAIN, "新增行为", "带日期的时间标签仍按 60 像素抽稀（互相重叠）", [(
    CHARTS,
    L("\tif withDate {", "\t\tgap = datedLabelGap", "\t}", ""),
    "")],
    "去掉「带日期时最小间距取 80 像素」的分支，只用 60 像素。")

_add("X-explain-codes", MAIN, "新增行为", "逐列汇只用原始码不给释义", [(
    CHARTS,
    "Explain(signalResultText, signalResults[r]), cnt)",
    "signalResults[r], cnt)")])

_add("X-hint-aggregated", MAIN, "新增行为", "提示行不说明逐列汇总", [(
    VIEW,
    L('\tcase len(price.Columns) > 0:',
      '\t\tparts = append(parts, "价格图：带标记的根太多，悬浮改为每一列的汇总")', ""),
    "")],
    "去掉逐列汇总那个分支；逐列汇总时必然已抽样，于是落到「抽样」那句。")

_add("X-hint-no-hover", MAIN, "新增行为", "净值图没有逐列悬浮时提示行仍说有", [(
    VIEW,
    "if len(equity.Columns) > 0 {",
    "if len(equity.Columns) >= 0 {")],
    "条件恒真，后半句永远是「逐列悬浮，给出该分钟的数值」。")

_add("X-hint-sampled", MAIN, "新增行为", "提示行不说明抽样", [(
    VIEW,
    L("\tcase price.Sampled:",
      '\t\tparts = append(parts, "价格图：抽样后的收盘价折线不悬浮，信号点与成交点可悬浮")', ""),
    "")],
    "去掉抽样那个分支；只抽样、未逐列汇总时落到「悬浮 K 线」那句。")

HOVER_TMPL = ('{{range .Columns}}<rect class="hover" x="{{.X}}" y="{{.Y}}" width="{{.W}}" height="{{.H}}"'
              '{{with .Bar}} data-bar="{{.}}"{{end}}><title>{{.Title}}</title></rect>\n{{end}}')
UNTITLED_TMPL = '{{range .Untitled}}{{template "marker" .}}{{end}}'
MARKERS_TMPL = '{{range .Markers}}{{template "marker" .}}{{end}}'
LINES_TMPL = '{{range .Lines}}<polyline class="{{.Class}}" points="{{.Points}}" />\n'

_add("X-hover-columns-first", MAIN, "新增行为", "悬浮列画在折线之前（折线正上方悬浮不出）", [
    (TMPL, UNTITLED_TMPL + HOVER_TMPL + "\n", UNTITLED_TMPL + "\n"),
    (TMPL, LINES_TMPL, HOVER_TMPL + LINES_TMPL),
], "把悬浮列那一组从折线之后挪到折线之前（无说明的标记之后）。RECORD 第 1153 行说这条已按新的模板顺序改写。")

_add("X-last-label-rule", MAIN, "新增行为", "末根标签的替换判定写反（丢掉末根标签）", [(
    CHARTS,
    "x-out[len(out)-2].X >= gap {",
    "x-out[len(out)-2].X < gap {")],
    "「去掉上一个标签后放得下」写成「放不下」才替换上一个；挤在一起时末根标签画不出来。")

_add("X-legend-fills", MAIN, "新增行为", "图例不列成交方向", [(
    CHARTS,
    L('\tfor _, side := range []string{domain.SideBuy, domain.SideSell} {',
      "\t\tif sides[side] {",
      '\t\t\titems = append(items, LegendItem{Class: "fill-" + side, Label: Explain(sideText, side) + "成交点（画在成交价上）"})',
      "\t\t}",
      "\t}", ""),
    "")])

_add("X-legend-maxdd", MAIN, "新增行为", "图例不列最大回撤点", [(
    CHARTS,
    L("\tif maxDD > 0 {",
      '\t\tdrawdown.Legend = append(drawdown.Legend, LegendItem{Class: "maxdd", Label: "最大回撤"})',
      "\t}", ""),
    "")])

_add("X-legend-signals", MAIN, "新增行为", "图例不列信号结果", [(
    CHARTS,
    L("\tfor _, r := range signalPriority {",
      "\t\tif present[r] {",
      '\t\t\titems = append(items, LegendItem{Class: "sig-" + r, Label: Explain(signalResultText, r) + "的信号点（价格上方）"})',
      "\t\t}",
      "\t}", ""),
    "")])

_add("X-merge-count", MAIN, "新增行为", "合并点的条数恒为 1", [(
    CHARTS,
    'm.Class, m.Source, m.ID, m.Count = signals[best].Class, "", "", j-i',
    'm.Class, m.Source, m.ID, m.Count = signals[best].Class, "", "", 1')])

_add("X-merge-off", MAIN, "新增行为", "同一落点的信号不合并（互相遮蔽）", [(
    CHARTS,
    "mergedSignals := mergeSignals(signals)",
    "mergedSignals := append([]Marker{}, signals...)")],
    "调用处不再合并，逐条照画；mergeSignals 留在原处不再被调用。")

PRIORITY = "\tdomain.ResultRejected, domain.ResultIgnored, domain.ResultGapSkipped, domain.ResultAccepted, domain.ResultUnchanged,"
_add("X-merge-priority", MAIN, "新增行为", "合并点的着色优先级颠倒（已接受优先于被拒）", [(
    CHARTS, PRIORITY,
    "\tdomain.ResultUnchanged, domain.ResultAccepted, domain.ResultGapSkipped, domain.ResultIgnored, domain.ResultRejected,")],
    "整张优先级表倒过来，图例的顺序也跟着倒。")

_add("X-step-dots-dropped", MAIN, "新增行为", "单点段的峰值点一律不画", [
    (CHARTS,
     L("\tvar stepDots []Dot",
       '\tequity.Steps, stepDots = stepLine(xm, segOf, kept, func(i int) int { return ey(peaks[i]) }, "step")'),
     '\tequity.Steps, _ = stepLine(xm, segOf, kept, func(i int) int { return ey(peaks[i]) }, "step")'),
    (CHARTS,
     L("\t// 单点段的峰值点只在与净值点重合时省略；缺口后回落时峰值高于净值，那个点要画出来。",
       "\tfor _, d := range stepDots {",
       "\t\tsame := false",
       "\t\tfor _, e := range equity.Dots {",
       "\t\t\tsame = same || (e.X == d.X && e.Y == d.Y)",
       "\t\t}",
       "\t\tif !same {",
       "\t\t\tequity.Dots = append(equity.Dots, d)",
       "\t\t}",
       "\t}", ""),
     "")],
    "丢弃 stepLine 返回的单点段峰值点，连同并入净值点的那段一起删掉。")

_add("X-summary-caption", MAIN, "新增行为", "摘要表标题与节标题重复", [(
    TMPL, "<caption>运行摘要</caption>", "<caption>摘要</caption>")],
    "表题改回与 <h2> 相同的「摘要」。")

_add("X-summary-merged-count", MAIN, "新增行为", "图注里画在同一点的信号条数算成被隐藏的条数", [(
    CHARTS, "merged += m.Count", "merged += m.Count - 1")],
    "每个合并点少算一条，合计等于被遮蔽的条数。")

_add("X-table-scroll", MAIN, "新增行为", "订单表不在滚动容器里（整页横向滚动）", [(
    TMPL,
    "<h2>订单</h2>\n<div class=\"scroll\">\n{{template \"table\" .Orders}}\n</div>\n",
    "<h2>订单</h2>\n{{template \"table\" .Orders}}\n")])

LOCATE_GAP = "if g.Contains(t) || (g.EndMS == winTo && t == winTo) {"
_add("X-tail-end-edge", MAIN, "新增行为", "可用时刻等于区间终点的信号贴右边缘而不落在尾段色带中心", [(
    CHARTS, LOCATE_GAP, "if g.Contains(t) {")],
    "去掉「区间终点属于尾段缺口」的子句，可用时刻等于 to_ms 时不再落进尾段色带。")

# ============================ 批次 7：后续新增（5 个，RECORD 的 175 清单之外） ============================
# 前 3 个见 RECORD 第 1153 行（确认轮新增），后 2 个见第 1220 行（增量确认轮新增）。
# RECORD 第 1167 行把它们并入「主 Agent 补写 37 个」；其中 X-tail-any-gap、X-tail-first-gap
# 原是测试席的两个探针（第 1140 行）。RECORD 没有给这 5 个分组标题，这里单列一组。

_add("X-markers-under-columns", MAIN, "后续新增", "带说明的标记画到悬浮列之下", [
    (TMPL, UNTITLED_TMPL + HOVER_TMPL, MARKERS_TMPL + UNTITLED_TMPL + HOVER_TMPL),
    (TMPL, "{{end}}\n" + MARKERS_TMPL + "\n</svg>", "{{end}}\n</svg>"),
], "RECORD 只给了编号与一句话（第 1134、1153 行）：模板顺序由「无说明的标记 → 悬浮列 → 带说明的标记」"
   "改成「带说明的标记 → 无说明的标记 → 悬浮列」。")

_add("X-tail-any-gap", MAIN, "后续新增", "有缺口时区间终点的信号就落进色带（只有中段缺口时不贴右边缘）", [(
    CHARTS, LOCATE_GAP, "if g.Contains(t) || (len(gaps) > 0 && t == winTo) {")],
    "RECORD 没有给文字说明，只有编号与出处（第 1140 行：TestSignalAtWindowEnd 补「只有中段缺口时贴右边缘、"
    "不落进中段色带」一段数据，两个探针入清单）。这里取「不要求是尾段缺口，只要有缺口就把区间终点归进去」。")

_add("X-tail-first-gap", MAIN, "后续新增", "有首段与尾段缺口时区间终点的信号落在首段色带而不是尾段", [(
    CHARTS, LOCATE_GAP, "if g.Contains(t) || (b == 0 && t == winTo) {")],
    "同上，出处第 1140 行：「首尾都有缺口时落在尾段色带中心、不是首段」。这里取「区间终点归到第一段色带」。")

_add("X-untitled-above-columns", MAIN, "后续新增", "无说明的标记画到悬浮列之上", [
    (TMPL, UNTITLED_TMPL + HOVER_TMPL, HOVER_TMPL),
    (TMPL, HOVER_TMPL + "\n" + MARKERS_TMPL, HOVER_TMPL + UNTITLED_TMPL + "\n" + MARKERS_TMPL),
], "RECORD 第 1220 行：无说明的标记由悬浮列之下挪到之上，会挡住该列的汇总悬浮。")

_add("X-untitled-keep-title", MAIN, "后续新增", "说明文字没清空", [(
    CHARTS,
    L("\t\tfor k := range price.Markers {", '\t\t\tprice.Markers[k].Title = ""', "\t\t}", ""),
    "")],
    "RECORD 第 1220 行：移到「无说明」一组时不再清空 Title，说明文字照旧写进报告。")

# ============================ 批次 8：开发席等价（10 个，主 Agent 为开发席意见补写） ============================
# 组名里的「等价」指主 Agent 把开发席的定向变异改写成能编译的同一意思（RECORD 第 878、1000 行），
# 不是「与原程序等价」；RECORD 的最终结果里这 10 个全部被杀死。

_add("X-drawdown-axis-not-zero", MAIN_EQ_DEV, "开发席等价", "回撤纵轴不从 0 起", [(
    CHARTS,
    "da := newAxis(0, dHi, valueTop, ddPlotH)",
    "da := newAxis(dHi/2, dHi, valueTop, ddPlotH)")],
    "下界由 0 改成最大回撤的一半。RECORD 第 1139 行说这条原先在「夹具回撤恒为 0」时没有检出力、"
    "换非零夹具后被 TestAxisCoverageAndTightness 杀死，所以下界须在最大回撤为 0 时仍是 0；"
    "若改成「取回撤的最小值」，回撤非负且首根恒为 0，下界恒为 0，与原程序等价。")

_add("X-equity-axis-no-initial", MAIN_EQ_DEV, "开发席等价", "净值纵轴不含初始现金", [(
    CHARTS,
    "eLo, eHi := res.Summary.InitialCash, res.Summary.InitialCash",
    "eLo, eHi := ser.equity[0], ser.equity[0]")],
    "与 QS-Q24 是同一处编辑。")

_add("X-failed-at-minus-one", MAIN_EQ_DEV, "开发席等价", "不在 OnBar 里出错的内部错误也去写失败目录", [(
    BACKTEST,
    "if failedAt < 0 || !errors.As(err, &f)",
    "if !errors.As(err, &f)")],
    "去掉 failedAt < 0 的拦截；这种错误的 failedAt 是 -1，后面的 ds.Bars[:failedAt] 会越界 panic，"
    "用例（TestReviewFailedRunScope）因此失败。")

_add("X-failed-data-error", MAIN_EQ_DEV, "开发席等价", "OnBar 返回的数据契约错误也去写失败目录", [(
    BACKTEST,
    " || f.Kind != domain.FaultInternal {",
    " {")],
    "去掉错误类别的拦截。RECORD 第 1006 行：对真实输入等价（数据契约错误的原因码都不在清单里，会被序列化层拦下），"
    "用例改用原因码在清单内的合成错误把它钉住。")

_add("X-fill-y-coupling", MAIN_EQ_DEV, "开发席等价", "成交点纵坐标按未过滤的下标取价格", [(
    CHARTS,
    "fills[k].Y = py(fills[k].price)",
    "fills[k].Y = py(res.Fills[k].Price)")],
    "按上图成交的序号去取全部成交里同序号的那一笔的价格（RECORD 第 966 行开发席指出的写法）。")

_add("X-left-margin-fixed", MAIN_EQ_DEV, "开发席等价", "左边距写死，大额运行的纵轴标签被左裁", [(
    CHARTS,
    "leftMarginFor(pa, ea, da)",
    "leftMargin")])

_add("X-rename-no-cleanup", MAIN_EQ_DEV, "开发席等价", "改名失败时不清理临时文件", [(
    FS,
    L("\t\tos.Remove(tmp)", "\t\treturn err", "\t}", "\treturn nil", "}"),
    L("\t\treturn err", "\t}", "\treturn nil", "}"))])

_add("X-sparse-replay", MAIN_EQ_DEV, "开发席等价", "失败运行的前缀重放不沿用 sparse 标记", [(
    BACKTEST, REPLAY_NEW,
    "eng, err := engine.New(cfg, cfg.Strategy, engine.Window{FromMS: win.FromMS, ToMS: win.ToMS}, rows)")],
    "与 QS-Q66 是同一处编辑。")

_add("X-tick-count-cap", MAIN_EQ_DEV, "开发席等价", "纵轴条数上界失效（极窄区间跳出 8 条）", [(
    LAYOUT,
    L("\t// 区间只有几个定点单位时步长已是最小单位，条数仍可能超过 8：改用更大的步长压回去。",
      "\tfor count > 8 {",
      "\t\tstep = niceStepAbove(step)",
      "\t\tfirst, last = tickRange(loData, hiData, step)",
      "\t\tcount = new(big.Int).Sub(last, first).Int64() + 1",
      "\t}", ""),
    "")],
    "删掉 newAxis 里「超过 8 条就换更大步长」的循环。")

_add("X-tmpfail-no-cleanup", MAIN_EQ_DEV, "开发席等价", "临时文件写失败时不清理", [(
    FS,
    L("\t\tif fi, statErr := os.Lstat(tmp); statErr == nil && fi.Mode().IsRegular() {",
      "\t\t\tos.Remove(tmp)", "\t\t}", ""),
    "")])

# ============================ 批次 9：测试席等价（2 个）、量化席文字（2 个） ============================

_add("X-expand-env", MAIN_EQ_TEST, "测试席等价", "非测试代码调用 os.ExpandEnv", [(
    MAINGO,
    L("func main() {", "\tos.Exit(run(os.Stdout, os.Stderr, os.Args[1:]))", "}"),
    L("func main() {", '\t_ = os.ExpandEnv("$HOME")', "\tos.Exit(run(os.Stdout, os.Stderr, os.Args[1:]))", "}"))],
    "调用后丢弃结果，行为不变，只有 AST 守卫能拦下。")

_add("X-lookup-env", MAIN_EQ_TEST, "测试席等价", "非测试代码调用 os.LookupEnv", [(
    MAINGO,
    L("func main() {", "\tos.Exit(run(os.Stdout, os.Stderr, os.Args[1:]))", "}"),
    L("func main() {", '\t_, _ = os.LookupEnv("HOME")', "\tos.Exit(run(os.Stdout, os.Stderr, os.Args[1:]))", "}"))],
    "与 TS-G1 是同一个被禁的调用，写在另一处。")

_add("X-method-fee-rounding", MAIN_EQ_QUANT, "量化席文字", "手续费的取整精度写回「向上取整」", [(
    TABLES, "后向上取到 8 位小数。", "后向上取整。")])

_add("X-method-first-bar", MAIN_EQ_QUANT, "量化席文字", "「第一根有正成交量的 K 线」写回「第一根 K 线」", [(
    TABLES,
    "的第一根有正成交量的 K 线上以开盘价模拟成交",
    "的第一根 K 线上以开盘价模拟成交")])


def _add_s4_mutations() -> None:
    """登记 S4 的新增变异，并将 13 个 S3 变异移到现有源码位置。"""
    JUDGE = "internal/source/okx/judge.go"
    PAGE = "internal/source/okx/page.go"
    CLIENT = "internal/source/okx/client.go"
    MSGS = "internal/source/okx/messages.go"
    URL = "internal/source/okx/url.go"
    LIMITS = "internal/source/okx/limits.go"
    WIRE = "internal/wire/wire.go"
    EVID = "internal/wire/evidence.go"
    WCLIENT = "internal/wire/client.go"
    JSONX = "internal/domain/jsonx.go"
    TEXT = "internal/domain/text.go"
    FAULT = "internal/domain/fault.go"
    FAIL = "internal/domain/failure.go"
    MERGE = "internal/dataset/merge.go"
    BUILD = "internal/dataset/build.go"
    OUTDIR = "internal/outdir/fs.go"
    FETCH = "cmd/quay/fetch.go"
    MAIN = "cmd/quay/main.go"
    REPORT_JSON = "internal/report/json.go"
    NAMES = "internal/report/names.go"
    MAIN_AGENT = "主 Agent"
    TEST = "测试席"
    STUB = "internal/teststub/okx/okx.go"
    BACKTEST = "cmd/quay/backtest.go"

    REVISIONS = {}

    # ============================ R 组：下载循环（分页、重试、节流、预算） ============================

    _add("S4-R1", MAIN_AGENT, "S4 下载循环", "翻页游标多走一根（漏掉边界上的一根）", [(
        CLIENT, "\t\tcursor = page.MinTS\n", "\t\tcursor = page.MinTS + domain.BarMs\n")],
        "上一页最早一根不再出现在下一页的 after 里；窗口内紧跟其后的一根取不到，应当以 data_gap 失败而不是成功。")

    _add("S4-R2", MAIN_AGENT, "S4 下载循环", "首个游标不是 to（漏掉最后一根）", [(
        CLIENT, "\tcursor := in.ToMS\n", "\tcursor := in.ToMS - domain.BarMs\n")],
        "桩只给严格早于 after 的行，所以 to 之前的那一根取不到。")

    _add("S4-R3", MAIN_AGENT, "S4 下载循环", "终止条件差一根（最小开盘恰等于 from 时还翻一页）", [(
        CLIENT, "\t\tif page.MinTS <= in.FromMS {\n\t\t\tbreak\n", "\t\tif page.MinTS < in.FromMS {\n\t\t\tbreak\n")],
        "恰在 from 的一根就是覆盖，应当停；多翻一页会多一次请求，或者在没有更早数据时报空页。")

    _add("S4-R4", MAIN_AGENT, "S4 下载循环", "游标停滞的判定差一（最小开盘恰等于游标时不报）", [(
        CLIENT, "\t\tif page.MinTS >= cursor {\n", "\t\tif page.MinTS > cursor {\n")],
        "恰等于游标就翻不动；不报的话下一次请求与这一次完全相同。")

    _add("S4-R5", MAIN_AGENT, "S4 下载循环", "重试预算按整次下载计而不是按请求计", [(
        CLIENT, "if !dec.retry || trail.retries >= d.in.Limits.MaxRetries {", "if !dec.retry || d.retries >= d.in.Limits.MaxRetries {")],
        "第二页起一次失败都不能重试。")

    _add("S4-R6", MAIN_AGENT, "S4 下载循环", "退避不递增（每次都等 1 秒）", [(
        CLIENT, "\treturn b[min(retry, len(b)-1)]\n", "\treturn b[0]\n")],
        "睡眠序列应当是 1、2、4 秒。")

    _add("S4-R7", MAIN_AGENT, "S4 下载循环", "重试前的等待只取退避，不看 Retry-After", [(
        CLIENT, "\t\twait := wire.WaitForRetry(backoff, dec.retryAfter.Wait, d.throttleWait())\n", "\t\twait := backoff\n")],
        "Retry-After: 5 应当睡 5 秒。")

    _add("S4-R8", MAIN_AGENT, "S4 下载循环", "相邻两次尝试之间不节流", [(
        CLIENT, "\treturn max(d.in.Limits.MinInterval-d.in.Clock.Now().Sub(d.lastStart), 0)\n", "\treturn 0\n")],
        "翻页前应当补足 250 毫秒。")

    _add("S4-R9", MAIN_AGENT, "S4 下载循环", "翻到新页时不判尝试次数的上限", [(
        CLIENT, L("\t\t// 翻到新页（或首页）时次数已满。重试路径在循环末尾先判，不会睡一轮才到这里。",
                  "\t\tif d.attempts >= d.in.Limits.MaxAttempts {"),
        "\t\tif false {")],
        "恰 200 次允许、第 201 次不发。")

    _add("S4-R10", MAIN_AGENT, "S4 下载循环", "首个请求之前也节流", [(
        CLIENT, "\tif d.lastStart.IsZero() {\n\t\treturn 0\n\t}\n\treturn max(d.in.Limits.MinInterval", "\tif d.lastStart.IsZero() {\n\t\treturn d.in.Limits.MinInterval\n\t}\n\treturn max(d.in.Limits.MinInterval")],
        "首个请求前不睡。")

    _add("S4-R11", MAIN_AGENT, "S4 下载循环", "覆盖 from 之后继续翻页", [(
        CLIENT, "\t\tif page.MinTS <= in.FromMS {\n\t\t\tbreak\n", "\t\tif false {\n\t\t\tbreak\n")],
        "其后不发请求；31 天满页恰 149 次。")

    _add("S4-R12", MAIN_AGENT, "S4 下载循环", "退避按整次下载累计而不是每页从 1 秒起", [(
        CLIENT, "\t\tbackoff := d.backoff(trail.retries)\n", "\t\tbackoff := d.backoff(d.retries)\n")],
        "第 3 页的第一次重试应当等 1 秒，不是 4 秒。")

    _add("S4-R13", TEST, "S4 下载循环", "上一次失败本该重试而次数已满时先睡满退避再报", [(
        CLIENT, L("\t\tif d.attempts >= d.in.Limits.MaxAttempts {",
                  "\t\t\t// 这一次失败本该重试，但尝试次数已到上限：不再等，也不再发，消息里带上这一次的结果。",
                  "\t\t\treturn nil, trail, d.budgetFault(trail, dec.draft)",
                  "\t\t}"),
        "\t\tif false {\n\t\t}")],
        "v4.2 C5：次数已满时不为发不出的重试等待；睡眠序列的末尾不该多一次。")

    _add("S4-R14", TEST, "S4 下载循环", "预算消息不带最后一次尝试的结果", [(
        CLIENT, L("\tif pending != nil {",
                  "\t\tdraft.detail += fmt.Sprintf(\"；第 %d 次请求的结果是%s，因达到尝试次数上限没有再重试\", d.attempts, resultText(pending))"),
        "\tif false {\n\t\tdraft.detail += fmt.Sprintf(\"；第 %d 次请求的结果是%s，因达到尝试次数上限没有再重试\", d.attempts, resultText(pending))")],
        "v4.2 C5：第 200 次是待重试的失败时，消息带上它的结果。")

    _add("S4-R15", TEST, "S4 下载循环", "把合法的 Unix 纪元零毫秒当作最小值未初始化", [(
        PAGE, "\t\tif k == 0 || row.OpenMS < page.MinTS {\n",
        "\t\tif page.MinTS == 0 || row.OpenMS < page.MinTS {\n")],
        "升序页同时包含 0 和 60000 时，最小开盘必须为 0；完整区间无需再发请求。")

    # ============================ B 组：正文、限长读与上限 ============================

    _add("S4-B1", MAIN_AGENT, "S4 正文与上限", "读到「上限加一字节」不判超限（多读一字节才判）", [(
        JUDGE, "\tlimitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) > a.limit\n",
        "\tlimitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) > a.limit+1\n")],
        "恰等于上限允许、多一字节拒绝。")

    _add("S4-B2", MAIN_AGENT, "S4 正文与上限", "读上限不取累计剩余", [(
        CLIENT, "\ta.limit = min(lim.MaxBodyBytes, max(lim.MaxTotalBytes-d.total, 0))\n", "\ta.limit = lim.MaxBodyBytes\n")],
        "累计上限应当在最后一页触发。")

    _add("S4-B3", MAIN_AGENT, "S4 正文与上限", "累计字节数不计正文", [(
        CLIENT, "\td.total += int64(len(body))\n\ta.body = body\n", "\ta.body = body\n")],
        "累计上限永远不会触发。")

    _add("S4-B4", MAIN_AGENT, "S4 正文与上限", "被截断的正文也标成完整", [(
        CLIENT, "\tmeta.BodyComplete = rerr == nil && int64(len(body)) <= a.limit\n", "\tmeta.BodyComplete = true\n")],
        "证据指向要按完整性二选一。")

    _add("S4-B5", MAIN_AGENT, "S4 正文与上限", "截断说明里已收到的字节数写成 0", [(
        JUDGE, 'fmt.Sprintf("的正文传输中断，已收到 %d 字节", len(a.body))', 'fmt.Sprintf("的正文传输中断，已收到 %d 字节", 0)')],
        "说明里写的是实际读到的字节数。")

    _add("S4-B6", MAIN_AGENT, "S4 正文与上限", "读正文超时在 429、5xx 上不重试", [(
        JUDGE, "\t\tif a.status == http.StatusOK || retryableStatus(a.status) {\n\t\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,\n\t\t\t\tlocation: a.loc(), detail: \"读正文时超出时间预算\"}",
        "\t\tif a.status == http.StatusOK {\n\t\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,\n\t\t\t\tlocation: a.loc(), detail: \"读正文时超出时间预算\"}")],
        "v4.2：会被重试的状态上读正文超时是 upstream_timeout，重试。")

    _add("S4-B7", MAIN_AGENT, "S4 正文与上限", "单响应超限也重试", [(
        JUDGE, L("\t\treturn failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTooLarge, category: catTooLarge,",
                 "\t\t\tlocation: a.loc(), detail: \"的正文超过单响应上限 \" + limitText(lim.MaxBodyBytes)})"),
        L("\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTooLarge, category: catTooLarge,",
          "\t\t\tlocation: a.loc(), detail: \"的正文超过单响应上限 \" + limitText(lim.MaxBodyBytes)}, wire.RetryAfter{})"))],
        "单响应超限不重试，恰 1 次尝试。")

    _add("S4-B8", MAIN_AGENT, "S4 正文与上限", "没读到字节也建 .body", [(
        EVID, "\tif len(body) > 0 {\n\t\tif err := r.write(BodyName(seq), body); err != nil {",
        "\tif true {\n\t\tif err := r.write(BodyName(seq), body); err != nil {")],
        "没有读到任何字节时不建 .body。")

    _add("S4-B9", MAIN_AGENT, "S4 正文与上限", "JSON 在值的中途结束被当成空页", [(
        PAGE, L("\t\tif je.Kind == domain.JSONTruncated {",
                "\t\t\treturn nil, draftUpstream(domain.ReasonUpstreamBodyTruncated,",
                "\t\t\t\t\"的正文已收齐（%d 字节），但 JSON 在值的中途结束\", len(body))",
                "\t\t}"),
        "\t\tif je.Kind == domain.JSONTruncated {\n\t\t\treturn &Page{}, nil\n\t\t}")],
        "两者同为退 3、不重试、恰 1 次尝试，只有原因码不同。")

    _add("S4-B10", MAIN_AGENT, "S4 正文与上限", "限长读少读一字节（恰等于上限的正文被截断）", [(
        WIRE, "\treturn io.ReadAll(io.LimitReader(r, limit+1))\n", "\treturn io.ReadAll(io.LimitReader(r, limit))\n")],
        "恰等于上限应通过。")

    _add("S4-B11", MAIN_AGENT, "S4 正文与上限", "单响应上限差一（恰等于上限也判超限）", [(
        JUDGE, "\tlimitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) > a.limit\n",
        "\tlimitHit := a.readErr == nil && !a.readTimeout && int64(len(a.body)) >= a.limit\n")],
        "恰等于上限允许。")

    _add("S4-B12", MAIN_AGENT, "S4 正文与上限", "累计上限被触及时也重试", [(
        JUDGE, L("\t\treturn failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget,",
                 "\t\t\tlocation: a.loc(), detail: \"正文的累计字节数达到单次下载上限 \" + limitText(lim.MaxTotalBytes)})"),
        L("\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBudgetExceeded, category: catBudget,",
          "\t\t\tlocation: a.loc(), detail: \"正文的累计字节数达到单次下载上限 \" + limitText(lim.MaxTotalBytes)}, wire.RetryAfter{})"))],
        "累计上限是本地预算，不重试。")

    _add("S4-B13", MAIN_AGENT, "S4 正文与上限", "JSON 层截断被重试", [(
        JUDGE, "\treturn failing(draft)\n}\n",
        "\tif draft.reason == domain.ReasonUpstreamBodyTruncated {\n\t\treturn retrying(draft, wire.RetryAfter{})\n\t}\n\treturn failing(draft)\n}\n")],
        "JSON 在值的中途结束不重试。")

    _add("S4-B14", MAIN_AGENT, "S4 正文与上限", "成帧层截断不重试", [(
        JUDGE, L("\tif a.readErr != nil {",
                 "\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTruncated, category: catTruncated,",
                 "\t\t\tlocation: a.loc(), detail: fmt.Sprintf(\"的正文传输中断，已收到 %d 字节\", len(a.body))}, wire.RetryAfter{})"),
        L("\tif a.readErr != nil {",
          "\t\treturn failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBodyTruncated, category: catTruncated,",
          "\t\t\tlocation: a.loc(), detail: fmt.Sprintf(\"的正文传输中断，已收到 %d 字节\", len(a.body))})"))],
        "成帧层截断重试。")

    _add("S4-B15", MAIN_AGENT, "S4 正文与上限", "读正文超时的原因码写成网络错误", [(
        JUDGE, "\t\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,\n\t\t\t\tlocation: a.loc(), detail: \"读正文时超出时间预算\"}",
        "\t\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,\n\t\t\t\tlocation: a.loc(), detail: \"读正文时超出时间预算\"}")],
        "原因码应为 upstream_timeout。")

    _add("S4-B16", MAIN_AGENT, "S4 正文与上限", "读正文超时的部分正文被当成完整", [(
        MSGS, "\tif a.readErr == nil && !a.readTimeout && int64(len(a.body)) <= a.limit {\n",
        "\tif a.readErr == nil && int64(len(a.body)) <= a.limit {\n")],
        "不完整写「已收到的部分见」。")

    _add("S4-B17", MAIN_AGENT, "S4 正文与上限", "上限恰为 8 MiB 时报了预算码", [(
        JUDGE, "\tif limitHit && a.limit < lim.MaxBodyBytes {\n", "\tif limitHit && a.limit <= lim.MaxBodyBytes {\n")],
        "v4.1 C19：剩余额度恰等于 8 MiB 时归单响应超限。")

    # ============================ J 组：JSON、信封与行校验 ============================

    _add("S4-J1", MAIN_AGENT, "S4 JSON 与行", "行数上限差一（恰等于 limit 的页被拒）", [(
        PAGE, "\tif len(rows) > pageLimit {\n", "\tif len(rows) >= pageLimit {\n")],
        "满页恰 300 行应通过。")

    _add("S4-J2", MAIN_AGENT, "S4 JSON 与行", "行数上限不判", [(
        PAGE, "\tif len(rows) > pageLimit {\n", "\tif false {\n")],
        "单页超过 300 行是 upstream_rows_over_limit。")

    _add("S4-J3", MAIN_AGENT, "S4 JSON 与行", "confirm 的取值不校验", [(
        PAGE, "\tif s[8] != \"0\" && s[8] != \"1\" {\n", "\tif false {\n")],
        "confirm 只能是 \"0\" 或 \"1\"。")

    _add("S4-J4", MAIN_AGENT, "S4 JSON 与行", "字段数不校验", [(
        PAGE, "\tif len(cols) != rowColumns {\n", "\tif false {\n")],
        "每行恰 9 个字符串；字段数不对还继续取 s[8] 会越界，或者放过坏行。")

    _add("S4-J5", MAIN_AGENT, "S4 JSON 与行", "元素不是字符串不校验【等价，存活】", [(
        PAGE, "\t\tif len(c) == 0 || c[0] != '\"' {\n", "\t\tif false {\n")],
        "DecodeString 对数字会报错，那一条路仍拒；带转义的写法不同在说明上，原预期由黄金杀死，实测入口等价：WalkStrict 拦住 null，数组元素不会是空 token，其它非字符串在 DecodeString 返回同一句列错误，转义字符串两边都由同一解码器处理（RECORD 2026-12-01 三席复核）。")

    _add("S4-J6", MAIN_AGENT, "S4 JSON 与行", "ts 不对齐分钟也接受", [(
        PAGE, "\tif err != nil || ms%domain.BarMs != 0 {\n", "\tif err != nil {\n")],
        "ts 须对齐分钟。")

    _add("S4-J7", MAIN_AGENT, "S4 JSON 与行", "行校验只看第一行", [(
        PAGE, "\tfor k, raw := range rows {\n", "\tfor k, raw := range rows[:min(len(rows), 1)] {\n")],
        "整页逐行校验，含窗口外与未确认的行。")

    _add("S4-J8", MAIN_AGENT, "S4 JSON 与行", "null 被容忍", [(
        JSONX, "\tcase nil:\n\t\treturn &JSONError{Kind: JSONNull, Path: path, Message: \"不允许 null\"}\n", "\tcase nil:\n\t\treturn nil\n")],
        "任意位置不出现 null。")

    _add("S4-J9", MAIN_AGENT, "S4 JSON 与行", "重复键被容忍", [(
        JSONX, "\t\tif seen[key] {\n\t\t\treturn &JSONError{Kind: JSONDuplicateKey", "\t\tif false {\n\t\t\treturn &JSONError{Kind: JSONDuplicateKey")],
        "同一对象内无重复键。")

    _add("S4-J10", MAIN_AGENT, "S4 JSON 与行", "尾随内容被容忍", [(
        JSONX, "\tif _, err := dec.Token(); !errors.Is(err, io.EOF) {\n\t\treturn &JSONError{Kind: JSONTrailing, Message: \"尾随多余的 JSON 内容\"}\n\t}\n",
        "")],
        "值之后除空白外没有其他内容。")

    _add("S4-J11", MAIN_AGENT, "S4 JSON 与行", "空内容不报", [(
        JSONX, "\tif len(bytes.TrimSpace(raw)) == 0 {\n\t\treturn &JSONError{Kind: JSONEmpty, Message: \"内容为空，不是合法的 JSON\"}\n\t}\n", "")],
        "空正文或纯空白是 upstream_bad_response；不报的话解码器自己报语法错，类别不同。")

    _add("S4-J12", MAIN_AGENT, "S4 JSON 与行", "缺 data 被容忍", [(
        PAGE, "\tdataRaw, ok := fields[\"data\"]\n\tif !ok {\n", "\tdataRaw, ok := fields[\"data\"]\n\tif false {\n")],
        "说明应是「缺少 data」。")

    _add("S4-J13", MAIN_AGENT, "S4 JSON 与行", "code 不是字符串被容忍", [(
        PAGE, "\tcode, err := domain.DecodeString(codeRaw)\n\tif err != nil {\n", "\tcode, err := domain.DecodeString(codeRaw)\n\tif false {\n")],
        "不拦的话 code 为空串，被当成业务错误，原因码不对。")

    _add("S4-J14", MAIN_AGENT, "S4 JSON 与行", "code 先于 data 判断的次序对调", [(
        PAGE, "\t// code 先于 data 判断：错误响应里 data 的任意形态不该把业务错误掩盖成解析错误。\n\tif code != \"0\" {\n",
        "\tif raw, ok := fields[\"data\"]; !ok || len(raw) == 0 || raw[0] != '[' {\n\t\tif code == \"0\" {\n\t\t\treturn nil, draftUpstream(domain.ReasonUpstreamBadResponse, \"的正文不是合法的响应信封（data 不是数组）\")\n\t\t}\n\t}\n\tif code != \"0\" {\n")],
        "code=50011 加 data 不是数组应归 upstream_rate_limited（双故障子表）。")

    _add("S4-J15", MAIN_AGENT, "S4 JSON 与行", "业务码 50011 当普通业务错误", [(
        PAGE, "\t\tif code == \"50011\" {\n", "\t\tif false {\n")],
        "50011 是限流，重试。")

    _add("S4-J16", MAIN_AGENT, "S4 JSON 与行", "普通业务码当限流重试", [(
        PAGE, "\t\treturn nil, &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBusiness, category: catBusiness,",
        "\t\treturn nil, &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamRateLimited, category: catRateLimited,")],
        "其余业务码不重试。")

    _add("S4-J17", MAIN_AGENT, "S4 JSON 与行", "业务消息不净化", [(
        PAGE, "strconv.Quote(domain.CleanText(msg, domain.MaxFragmentBytes))", "strconv.Quote(msg)")],
        "业务 msg 是对手方文本，净化并截到 256 字节。")

    _add("S4-J18", MAIN_AGENT, "S4 JSON 与行", "未确认的行参与合并", [(
        MERGE, "\t\tif !r.Confirmed {\n\t\t\tstats.UnconfirmedSkipped++\n\t\t\tunconfirmed[r.OpenMS] = true\n\t\t\tcontinue\n\t\t}\n",
        "\t\tif !r.Confirmed {\n\t\t\tstats.UnconfirmedSkipped++\n\t\t\tunconfirmed[r.OpenMS] = true\n\t\t}\n")],
        "未确认的行丢弃并计数，不进数据集。")

    _add("S4-J19", MAIN_AGENT, "S4 JSON 与行", "同键不同值不报冲突", [(
        MERGE, "\t\tcase conflict == nil:\n\t\t\tconflict = &Conflict{", "\t\tcase false:\n\t\t\tconflict = &Conflict{")],
        "同键不同值是 data_conflict。")

    _add("S4-J20", MAIN_AGENT, "S4 JSON 与行", "重复的行不计数", [(
        MERGE, "\t\tcase sameValues(*prev, r):\n\t\t\tstats.DuplicatesIgnored++\n", "\t\tcase sameValues(*prev, r):\n\t\t\t_ = prev\n")],
        "duplicates_ignored 如实计数。")

    _add("S4-J21", MAIN_AGENT, "S4 JSON 与行", "窗口外的行不丢弃", [(
        MERGE, "\t\tif r.OpenMS < fromMS || r.OpenMS >= toMS {\n\t\t\tcontinue\n\t\t}\n", "\t\tif false {\n\t\t\tcontinue\n\t\t}\n")],
        "窗口外的行不进数据集，也不计数。")

    _add("S4-J22", MAIN_AGENT, "S4 JSON 与行", "行号从 0 起", [
        (PAGE, "bad.location = fmt.Sprintf(\"request %d row %d\", attempt, k+1)", "bad.location = fmt.Sprintf(\"request %d row %d\", attempt, k)"),
        (PAGE, "bad.detail = fmt.Sprintf(\"data 数组第 %d 项%s\", k+1, bad.detail)", "bad.detail = fmt.Sprintf(\"data 数组第 %d 项%s\", k, bad.detail)")],
        "row k 的 k 从 1 起，与说明一致。")

    _add("S4-J23", MAIN_AGENT, "S4 JSON 与行", "深度上限被去掉", [(
        JSONX, "const MaxJSONDepth = 32", "const MaxJSONDepth = 64")],
        "把拒绝边界推到 64，固定的 33 层夹具即可检出，无须放大输入。")

    _add("S4-J24", MAIN_AGENT, "S4 JSON 与行", "深度上限差一", [(
        JSONX, "const MaxJSONDepth = 32", "const MaxJSONDepth = 33")],
        "进入第 33 个容器就拒。")

    _add("S4-J25", MAIN_AGENT, "S4 JSON 与行", "只有数组计入深度（对象不计）", [(
        JSONX, "\t\tcase '{':\n\t\t\tif depth+1 > MaxJSONDepth {\n\t\t\t\treturn tooDeep(path)\n\t\t\t}\n\t\t\treturn walkObject(dec, path, depth+1, accept)",
        "\t\tcase '{':\n\t\t\tif false {\n\t\t\t\treturn tooDeep(path)\n\t\t\t}\n\t\t\treturn walkObject(dec, path, depth+1, accept)")],
        "按容器的层数计，数组与对象都算。")

    _add("S4-J26", MAIN_AGENT, "S4 JSON 与行", "只有对象计入深度（数组不计）", [(
        JSONX, "\t\tcase '[':\n\t\t\tif depth+1 > MaxJSONDepth {\n\t\t\t\treturn tooDeep(path)\n\t\t\t}\n\t\t\tfor dec.More() {",
        "\t\tcase '[':\n\t\t\tif false {\n\t\t\t\treturn tooDeep(path)\n\t\t\t}\n\t\t\tfor dec.More() {")],
        "同上；8 MiB 的括号输入的耗时上界也会失败。")

    _add("S4-J27", MAIN_AGENT, "S4 JSON 与行", "净化不替换控制字符", [(
        TEXT, "\t\tcase r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r):\n\t\t\tb.WriteRune(utf8.RuneError)\n",
        "\t\tcase r == utf8.RuneError, unicode.Is(unicode.Cf, r):\n\t\t\tb.WriteRune(utf8.RuneError)\n")],
        "Cc 换成 U+FFFD，否则业务消息里的换行与 ESC 进 stderr。")

    _add("S4-J28", MAIN_AGENT, "S4 JSON 与行", "净化不替换格式字符", [(
        TEXT, "\t\tcase r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r):\n\t\t\tb.WriteRune(utf8.RuneError)\n",
        "\t\tcase r == utf8.RuneError, unicode.IsControl(r):\n\t\t\tb.WriteRune(utf8.RuneError)\n")],
        "Cf（含 U+202E、U+200B）换成 U+FFFD。")

    _add("S4-J29", MAIN_AGENT, "S4 JSON 与行", "片段的字节上限被去掉", [(
        TEXT, "\tif len(s) <= max {\n\t\treturn s\n\t}\n\tcut := max - len(ellipsis)\n\tif cut < 0 {\n\t\treturn \"\"\n\t}\n",
        "\tif len(s) <= max || max > 100 {\n\t\treturn s\n\t}\n\tcut := max - len(ellipsis)\n\tif cut < 0 {\n\t\treturn \"\"\n\t}\n")],
        "进入 message 的单个片段不超过 256 字节，整条不超过 1024 字节（上限都是三位数，这个写法让截断永不发生）。")

    _add("S4-J30", MAIN_AGENT, "S4 JSON 与行", "Content-Encoding 的比较区分大小写", [(
        JUDGE, "\t\t\tif !strings.EqualFold(strings.TrimSpace(coding), \"identity\") {\n", "\t\t\tif strings.TrimSpace(coding) != \"identity\" {\n")],
        "逐行、按逗号拆开、去空白、不分大小写。")

    _add("S4-J31", MAIN_AGENT, "S4 JSON 与行", "Content-Encoding 只看第一行", [(
        JUDGE, "\tfor _, line := range values {\n\t\tfor _, coding := range strings.Split(line, \",\") {\n",
        "\tfor _, line := range values[:min(1, len(values))] {\n\t\tfor _, coding := range strings.Split(line, \",\") {\n")],
        "v4.1 C19：同名头的第二行里的非 identity 编码也要拒。")

    _add("S4-J32", TEST, "S4 JSON 与行", "ts 不走 domain.ParseMS", [(
        PAGE, "\tms, err := domain.ParseMS(\"ts\", s[0])\n", "\tms, err := strconv.ParseInt(s[0], 10, 64)\n")],
        "N4：适配器的 ts 与 TestParseMSErrors 守的是同一份实现（前导零、加号、空白等形态）。")

    _add("S4-J33", TEST, "S4 JSON 与行", "成功清单只用 CSV 表头计算 bars_sha256", [(
        BUILD, "SHA256Hex(barsCSV)", "SHA256Hex([]byte(barsHeaderLine))")],
        "指纹必须覆盖已发布 CSV 的全部字节，可由 validate 和独立 CSV 字节预期核对。")

    # ============================ T 组：传输、状态与 Retry-After ============================

    TIMEOUT_RETRY = (L("\t\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,",
                      "\t\t\t\tlocation: a.loc(), detail: \"在 \" + budgetText(lim.RequestTimeout) + \"内未收到完整响应\"}, wire.RetryAfter{})"),
                     L("\t\t\treturn failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamTimeout, category: catTimeout,",
                       "\t\t\t\tlocation: a.loc(), detail: \"在 \" + budgetText(lim.RequestTimeout) + \"内未收到完整响应\"})"))
    _add("S4-T1", MAIN_AGENT, "S4 传输与状态", "超时不重试", [((JUDGE,) + TIMEOUT_RETRY)], "超时重试，耗尽退 3。")

    _add("S4-T2", MAIN_AGENT, "S4 传输与状态", "429 不重试", [(
        JUDGE, "\tif !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {\n",
        "\tif a.status == http.StatusTooManyRequests || !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {\n")],
        "429 重试。")

    _add("S4-T3", MAIN_AGENT, "S4 传输与状态", "5xx 不重试", [(
        JUDGE, "\tif !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {\n",
        "\tif a.status >= 500 || !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {\n")],
        "5xx 重试。")

    _add("S4-T4", MAIN_AGENT, "S4 传输与状态", "3xx 也重试", [(
        JUDGE, "\treturn status == http.StatusTooManyRequests || (status >= 500 && status <= 599)\n",
        "\treturn status == http.StatusTooManyRequests || (status >= 300 && status <= 599)\n")],
        "3xx 不重试。")

    _add("S4-T5", MAIN_AGENT, "S4 传输与状态", "其余 4xx 也重试", [(
        JUDGE, "\treturn status == http.StatusTooManyRequests || (status >= 500 && status <= 599)\n", "\treturn true\n")],
        "400、403、404 不重试。")

    _add("S4-T6", MAIN_AGENT, "S4 传输与状态", "证书错误即使此前握手成功过也不重试", [(
        JUDGE, "\t\t\tif a.verified {\n\t\t\t\td.detail = \"的 TLS 证书校验失败（本次运行里此前已成功握手过）\"",
        "\t\t\tif false {\n\t\t\t\td.detail = \"的 TLS 证书校验失败（本次运行里此前已成功握手过）\"")],
        "此前握手成功过之后，证书错误按普通网络错误重试。")

    _add("S4-T7", MAIN_AGENT, "S4 传输与状态", "「此前成功握手过」恒为真", [(
        CLIENT, "verified: d.handshaked.Load()}", "verified: true}")],
        "首次请求的证书错误不重试。")

    _add("S4-T8", MAIN_AGENT, "S4 传输与状态", "「此前成功握手过」恒为假", [(
        CLIENT, "verified: d.handshaked.Load()}", "verified: false}")],
        "成功一页之后的证书错误重试。")

    NET_RETRY = (L("\t\treturn retrying(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,",
                  "\t\t\tlocation: a.loc(), detail: where, fragment: systemErrText(a.transportErr)}, wire.RetryAfter{})"),
                 L("\t\treturn failing(&faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamNetwork, category: catNetwork,",
                   "\t\t\tlocation: a.loc(), detail: where, fragment: systemErrText(a.transportErr)})"))
    _add("S4-T9", MAIN_AGENT, "S4 传输与状态", "断连不重试", [((JUDGE,) + NET_RETRY)], "没有拿到响应头的普通网络错误重试。")

    _add("S4-T10", MAIN_AGENT, "S4 传输与状态", "系统错误原文不净化、不截断", [(
        JUDGE, "func systemErrText(err error) string {\n\treturn domain.CleanText(wire.ErrText(err), domain.MaxFragmentBytes)\n}\n",
        "func systemErrText(err error) string {\n\treturn wire.ErrText(err)\n}\n")],
        "证书与代理的理由行是对手方文本：净化并截到 256 字节。")

    _add("S4-T11", MAIN_AGENT, "S4 传输与状态", "连不上代理时不点名代理", [(
        JUDGE, "\t\tif wire.ViaProxy(a.transportErr) {\n\t\t\twhere = \"连接代理失败\"\n\t\t}\n", "\t\tif false {\n\t\t\twhere = \"连接代理失败\"\n\t\t}\n")],
        "只写「连接被拒」分不清是代理环境变量、基址还是上游。")

    _add("S4-T12", MAIN_AGENT, "S4 传输与状态", "Retry-After 取最后一条头值", [(
        WIRE, "\traw := trimSpaceTab(values[0])\n", "\traw := trimSpaceTab(values[len(values)-1])\n")],
        "只看第一条头值。")

    _add("S4-T13", MAIN_AGENT, "S4 传输与状态", "Retry-After 不去首尾空白", [(
        WIRE, "\treturn strings.Trim(s, \" \\t\")\n", "\treturn s\n")],
        "HTTP/2 不替客户端修剪头值。")

    _add("S4-T14", MAIN_AGENT, "S4 传输与状态", "前导零的整数秒（007）被当成无法识别", [(
        WIRE, "\tif isDigits(raw) {\n", "\tif isDigits(raw) && !(len(raw) > 1 && raw[0] == '0') {\n")],
        "007 当 7 秒。")

    _add("S4-T15", MAIN_AGENT, "S4 传输与状态", "溢出的整数秒被当成无法识别（按退避等待）", [(
        WIRE, "\t\tif err != nil {\n\t\t\tout.Kind, out.Asked = RetryAfterTooLong, -1\n\t\t\treturn out\n\t\t}\n",
        "\t\tif err != nil {\n\t\t\treturn out\n\t\t}\n")],
        "溢出值按超过 60 秒处理，不重试。")

    _add("S4-T16", MAIN_AGENT, "S4 传输与状态", "日期形态不认", [
        (WIRE, "\t\tcase \"GMT\", \"UTC\":\n\t\t\treturn true\n", "\t\tcase \"GMT\", \"UTC\":\n\t\t\treturn false\n"),
        (WIRE, "\t_, err := time.Parse(time.ANSIC, raw)\n\treturn err == nil\n}\n", "\t_, err := time.Parse(time.ANSIC, raw)\n\treturn false && err == nil\n}\n")],
        "整数秒与 HTTP 日期两种形态都认。")

    _add("S4-T17", MAIN_AGENT, "S4 传输与状态", "证书错误识别恒假", [(
        JUDGE, "\tvar cve *tls.CertificateVerificationError\n\treturn errors.As(err, &cve)\n",
        "\tvar cve *tls.CertificateVerificationError\n\treturn errors.As(err, &cve) && false\n")],
        "裁 5：必须用指针类型。原替换串按值类型传给 errors.As，go vet 拒绝（记为 invalid）；"
        "现在先做正确的断言再恒假，故障仍是「证书错误认不出来」。")

    _add("S4-T18", MAIN_AGENT, "S4 传输与状态", "日期的时区偏移不为零也采纳", [(
        WIRE, "\tif _, off := t.Zone(); err != nil || off != 0 {\n\t\treturn out\n\t}\n", "\tif err != nil {\n\t\treturn out\n\t}\n")],
        "解析后再要求偏移为零。")

    _add("S4-T19", MAIN_AGENT, "S4 传输与状态", "过去的日期不按 0", [(
        WIRE, "\tif d <= 0 {\n\t\tout.Kind = RetryAfterDate\n\t\treturn out\n\t}\n", "\tif d == 0 {\n\t\tout.Kind = RetryAfterDate\n\t\treturn out\n\t}\n")],
        "过去的日期按 0（退避）。")

    _add("S4-T20", MAIN_AGENT, "S4 传输与状态", "Retry-After 的头值按逗号切分", [(
        WIRE, "\traw := trimSpaceTab(values[0])\n", "\traw := trimSpaceTab(strings.Split(values[0], \",\")[0])\n")],
        "不按逗号切分：日期形态自带逗号。")

    _add("S4-T21", MAIN_AGENT, "S4 传输与状态", "Retry-After 的采用上限差一（恰 60 秒被拒）", [(
        WIRE, "\tif asked > max {\n", "\tif asked >= max {\n")],
        "恰 60 采用、61 失败。")

    _add("S4-T22", MAIN_AGENT, "S4 传输与状态", "重试前的等待不看剩余节流间隔", [(
        WIRE, "\tif throttleRemaining > w {\n\t\tw = throttleRemaining\n\t}\n", "\tif false {\n\t\tw = throttleRemaining\n\t}\n")],
        "三者取最大值。")

    _add("S4-T23", MAIN_AGENT, "S4 传输与状态", "重试前的等待不看退避", [(
        WIRE, "\tw := backoff\n\tif retryAfter > w {\n\t\tw = retryAfter\n\t}\n", "\tw := time.Duration(0)\n\tif retryAfter > w {\n\t\tw = retryAfter\n\t}\n")],
        "退避、Retry-After、剩余节流取最大值。")

    _add("S4-T24", MAIN_AGENT, "S4 传输与状态", "重试前的等待取相加而不是最大值", [(
        WIRE, "\tif retryAfter > w {\n\t\tw = retryAfter\n\t}\n", "\tw += retryAfter\n\tif false {\n\t\tw = retryAfter\n\t}\n")],
        "过长的等待同样不对：429 加 Retry-After: 5 应睡 5 秒，不是 6 秒。")

    _add("S4-T25", MAIN_AGENT, "S4 传输与状态", "Retry-After 超过 60 秒仍重试", [(
        JUDGE, "\tif !retryableStatus(a.status) || a.retryAfter(lim).Kind == wire.RetryAfterTooLong {\n", "\tif !retryableStatus(a.status) {\n")],
        "超过上限时不重试，恰 1 次尝试。")

    _add("S4-T26", MAIN_AGENT, "S4 传输与状态", "5xx 上不看 Retry-After", [(
        JUDGE, "\t\treturn retrying(d, a.retryAfter(lim))\n\t}\n\tif a.readErr != nil {\n", "\t\treturn retrying(d, wire.RetryAfter{})\n\t}\n\tif a.readErr != nil {\n")],
        "v4.1 C1：会被重试的响应都看 Retry-After。")

    _add("S4-T27", MAIN_AGENT, "S4 传输与状态", "业务码 50011 上不看 Retry-After", [(
        JUDGE, "\t\treturn retrying(draft, ra)\n", "\t\treturn retrying(draft, wire.RetryAfter{})\n")],
        "同上。")

    _add("S4-T28", MAIN_AGENT, "S4 传输与状态", "业务码 50011 上过长的 Retry-After 仍重试", [(
        JUDGE, "\t\tif ra.Kind == wire.RetryAfterTooLong {\n\t\t\tdraft.detail += \"，\" + tooLongNote(ra, lim)\n", "\t\tif false {\n\t\t\tdraft.detail += \"，\" + tooLongNote(ra, lim)\n")],
        "超过上限时不重试。")

    _add("S4-T29", MAIN_AGENT, "S4 传输与状态", "429 与 5xx 的原因码对调", [
        (JUDGE, "\t\td.reason, d.category, d.detail = domain.ReasonUpstreamRateLimited, catRateLimited, \"收到 HTTP 429\"\n",
         "\t\td.reason, d.category, d.detail = domain.ReasonUpstreamHTTP, \"上游返回 HTTP 429\", \"收到 HTTP 429\"\n"),
        (JUDGE, "\td := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamHTTP,\n\t\tcategory: fmt.Sprintf(\"上游返回 HTTP %d\", a.status), location: a.loc()}",
         "\td := &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamRateLimited,\n\t\tcategory: fmt.Sprintf(\"上游返回 HTTP %d\", a.status), location: a.loc()}")],
        "429 是 upstream_rate_limited，5xx 是 upstream_http。")

    _add("S4-T30", MAIN_AGENT, "S4 传输与状态", "跟随重定向", [(
        WCLIENT, "\t\tCheckRedirect: func(*http.Request, []*http.Request) error {\n\t\t\treturn http.ErrUseLastResponse\n\t\t},\n", "")],
        "3xx 原样交给调用方；金丝雀 0 次。")

    _add("S4-T31", MAIN_AGENT, "S4 传输与状态", "证书校验错误被重试（即使还没成功握手过）", [(
        JUDGE, "\t\t\treturn failing(d)\n\t\t}\n\t\t// 连不上代理时点名是代理", "\t\t\treturn retrying(d, wire.RetryAfter{})\n\t\t}\n\t\t// 连不上代理时点名是代理")],
        "裁 5 细化：还没成功握手过的证书错误不重试。")

    _add("S4-T32", MAIN_AGENT, "S4 传输与状态", "日期形态的等待向下取整", [(
        WIRE, "\tsecs := uint64(d / time.Second)\n\tif d%time.Second != 0 {\n\t\tsecs++\n\t}\n", "\tsecs := uint64(d / time.Second)\n\tif false {\n\t\tsecs++\n\t}\n")],
        "向上取整到秒（C2：30.25 睡 31）。经桩的差值恒为整秒，线上接口下是等价变异，只有纯函数用例能杀死。")

    _add("S4-T33", MAIN_AGENT, "S4 传输与状态", "连接复用（去掉 DisableKeepAlives）", [(
        WCLIENT, "\tt.DisableKeepAlives = true\n", "")],
        "标准库会在复用连接上悄悄重发，不经过节流、计数与存证；HTTP/1.1 与 HTTP/2 都有「新建连接数等于尝试数」的断言。")

    _add("S4-T34", MAIN_AGENT, "S4 传输与状态", "透明解压（去掉 DisableCompression）", [(
        WCLIENT, "\tt.DisableCompression = true\n", "")],
        "证据里保存的就是线上的字节；桩核对 Accept-Encoding: identity。")

    _add("S4-T35", MAIN_AGENT, "S4 传输与状态", "响应头块的上限被去掉", [(
        WCLIENT, "\tt.MaxResponseHeaderBytes = MaxHeaderBytes\n", "")],
        "70 KiB 的响应头应被拒收。")

    _add("S4-T36", MAIN_AGENT, "S4 传输与状态", "注入的根证书不生效", [(
        WCLIENT, "\t\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\n", "\t\tt.TLSClientConfig = &tls.Config{}\n")],
        "测试经根证书池信任桩的证书；不生效时所有下载都是证书错误。"
        "原替换串 `_ = roots` 让 crypto/tls 不再被使用而编译失败（记为 invalid）；空的 tls.Config 用系统根证书，同样不认注入的根。")

    _add("S4-T37", MAIN_AGENT, "S4 传输与状态", "非 GMT 的时区被采纳", [(
        WIRE, "\t\tcase \"GMT\", \"UTC\":\n\t\t\treturn true\n", "\t\tdefault:\n\t\t\treturn true\n")],
        "C19：RFC850 带别的缩写时标准库按机器时区给出不同的偏移。")

    _add("S4-T38", MAIN_AGENT, "S4 传输与状态", "日期没有 Date 头时按 0 秒采用", [(
        WIRE, "\tif !hasDate || date.IsZero() {\n\t\tout.Kind = RetryAfterDateNoHeader\n\t\treturn out\n\t}\n",
        "\tif !hasDate || date.IsZero() {\n\t\tout.Kind = RetryAfterDate\n\t\treturn out\n\t}\n")],
        "C3：没有可比的 Date 头时按退避等待，消息写「缺少可比的 Date 头」。（RECORD 里 T38 的原名是「日期退回按注入时钟折算」，"
        "实现里没有那条路径——折算只用同一响应的 Date 头——所以换成这条相邻的变异。）")

    _add("S4-T39", TEST, "S4 传输与状态", "读正文没报错而自己的预算已耗尽时不按超时处理", [(
        CLIENT, "\t// v4.2 冻结的顺序是上限在前：读到了「上限加一字节」就由上限判定，不看预算。\n\tif rerr == nil && ctx.Err() != nil && int64(len(body)) <= a.limit {\n\t\trerr = ctx.Err()\n\t}\n", "")],
        "标准库在超时后先发 TLS 关闭通知再关连接；对端若在这之间送来了结尾，只看读的错误值会把一次超时当成「正文已收齐」。")

    # ============================ O 组：证据、位置与消息 ============================

    _add("S4-O1", MAIN_AGENT, "S4 证据与消息", "证据先写 meta 再写正文", [
        (EVID, "\tif len(body) > 0 {\n\t\tif err := r.write(BodyName(seq), body); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\traw, err := encodeMeta(meta)\n",
         "\traw, err := encodeMeta(meta)\n"),
        (EVID, "\tif err := r.write(MetaName(seq), raw); err != nil {\n\t\treturn err\n\t}\n\tr.next = seq + 1\n",
         "\tif err := r.write(MetaName(seq), raw); err != nil {\n\t\treturn err\n\t}\n\tif len(body) > 0 {\n\t\tif err := r.write(BodyName(seq), body); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\tr.next = seq + 1\n")],
        "meta 是这次记录的收尾标记，必须最后写；写正文失败时目录里不该有 meta。")

    _add("S4-O2", MAIN_AGENT, "S4 证据与消息", "没有响应头也点名 .body", [(
        MSGS, "\tif !a.gotHeaders || len(a.body) == 0 {\n\t\treturn \"记录见 \" + dir + wire.MetaName(a.seq)\n\t}\n",
        "\tif false {\n\t\treturn \"记录见 \" + dir + wire.MetaName(a.seq)\n\t}\n")],
        "E6：没有响应时点名 .meta.json。")

    _add("S4-O3", MAIN_AGENT, "S4 证据与消息", "meta 的序号写成页序号", [(
        CLIENT, "Sequence: a.seq, Page: a.page, Attempt: inPage,", "Sequence: a.page, Page: a.page, Attempt: inPage,")],
        "文件序号等于尝试序号，从 1 起、连续。")

    _add("S4-O4", MAIN_AGENT, "S4 证据与消息", "不完整的正文也写「原文见」", [(
        MSGS, "\treturn \"已收到的部分见 \" + dir + wire.BodyName(a.seq)\n", "\treturn \"原文见 \" + dir + wire.BodyName(a.seq)\n")],
        "C13：不完整写「已收到的部分见」。")

    _add("S4-O5", MAIN_AGENT, "S4 证据与消息", "完整的正文也写「已收到的部分见」", [(
        MSGS, "\tif a.readErr == nil && !a.readTimeout && int64(len(a.body)) <= a.limit {\n\t\treturn \"原文见 \" + dir + wire.BodyName(a.seq)\n\t}\n",
        "\tif a.readErr == nil && !a.readTimeout && int64(len(a.body)) <= a.limit {\n\t\treturn \"已收到的部分见 \" + dir + wire.BodyName(a.seq)\n\t}\n")],
        "完整写「原文见」。")

    _add("S4-O6", MAIN_AGENT, "S4 证据与消息", "有正文也只点名 meta", [(
        MSGS, "\tif !a.gotHeaders || len(a.body) == 0 {\n\t\treturn \"记录见 \" + dir + wire.MetaName(a.seq)\n\t}\n",
        "\tif true {\n\t\treturn \"记录见 \" + dir + wire.MetaName(a.seq)\n\t}\n")],
        "读到过字节点名 .body。")

    _add("S4-O7", MAIN_AGENT, "S4 证据与消息", "stderr 的第 1 行与 failure.json 的 message 不同", [(
        FETCH, "\te.lines = []string{\"quay fetch: \" + line1, line2, line3}\n",
        "\te.lines = []string{\"quay fetch: \" + domain.ClipText(line1, 120), line2, line3}\n")],
        "两者逐字相同。")

    _add("S4-O8", MAIN_AGENT, "S4 证据与消息", "failure.json 的 exit_code 写错", [(
        FETCH, "domain.FailureJSON(fault, \"fetch\", source, domain.ExitCodeOf(err))",
        "domain.FailureJSON(fault, \"fetch\", source, 3)")],
        "exit_code 等于进程退出码：数据类是 2、本地类是 4。")

    _add("S4-O9", MAIN_AGENT, "S4 证据与消息", "failure.json 的 command 写错", [(
        FETCH, "domain.FailureJSON(fault, \"fetch\", source, domain.ExitCodeOf(err))",
        "domain.FailureJSON(fault, \"quay\", source, domain.ExitCodeOf(err))")],
        "command 是 fetch。")

    STATS = "stats := fmt.Sprintf(\"raw/ 共 %d 次请求、%d 字节，已取得 %d 根\", f.progress.attempts, f.rec.Bytes(), f.progress.bars)"
    EVIDENCE_STATS = "stats := fmt.Sprintf(\"已发出 %d 次请求，已取得 %d 根；raw/ 的证据不完整，共 %d 字节\", f.progress.attempts, f.progress.bars, f.rec.Bytes())"
    _add("S4-O10", MAIN_AGENT, "S4 证据与消息", "存证中断时第 2 行的请求数写成 meta 的份数", [(
        FETCH, EVIDENCE_STATS, EVIDENCE_STATS.replace("f.progress.attempts, f.progress.bars", "f.rec.Next()-1, f.progress.bars"))],
        "N 是已发出的尝试次数；存证中断那次没有 meta，但有请求。"
        "原定义改完整存证分支的标准句（raw/ 共 N 次请求），那里请求数与 meta 份数恒相等，首轮存活；迁到存证中断的那一句。")

    _add("S4-O11", MAIN_AGENT, "S4 证据与消息", "第 2 行的字节数不含 meta", [(
        FETCH, "type fetchProgress struct {", "type fetchProgress struct {\n\tbodyBytes int64"), (
        FETCH, "f.progress = fetchProgress{attempts: res.Attempts", "f.progress = fetchProgress{bodyBytes: res.BodyBytes, attempts: res.Attempts"), (
        FETCH, STATS, "\t\tbodyBytes := f.rec.Bytes()\n\t\tif f.source == \"\" || f.source == dataset.SourceOKXRest {\n"
        "\t\t\tbodyBytes = f.progress.bodyBytes\n\t\t}\n\t\t" + STATS.replace("f.rec.Bytes()", "bodyBytes"))],
        "X 是 raw/ 的合计大小（含 meta）。")

    _add("S4-O12", MAIN_AGENT, "S4 证据与消息", "第 2 行的根数写成请求数", [(
        FETCH, STATS, STATS.replace("f.progress.bars)", "f.progress.attempts)"))],
        "M 是已取得的根数。")

    _add("S4-O13", MAIN_AGENT, "S4 证据与消息", "存证中断时第 2 行仍用标准句", [(
        FETCH, "\tcase evidenceFailed:\n\t\t// 存证中断：raw/ 里只有已经写完的证据，不能说「原始证据已保留」。\n",
        "\tcase evidenceFailed && false:\n\t\t// 存证中断：raw/ 里只有已经写完的证据，不能说「原始证据已保留」。\n")],
        "与第 1 行「保存原始证据 … 失败」矛盾（产品席）。")

    _add("S4-O14", MAIN_AGENT, "S4 证据与消息", "发布阶段失败后不删 bars.csv", [(
        FETCH, "\tif f.publishing {\n\t\tswitch rmErr := f.in.fs.Remove(filepath.Join(f.in.out, \"bars.csv\")); {\n",
        "\tif false {\n\t\tswitch rmErr := f.in.fs.Remove(filepath.Join(f.in.out, \"bars.csv\")); {\n")],
        "没有成功清单的目录不该留着看似可用的数据。")

    _add("S4-O15", MAIN_AGENT, "S4 证据与消息", "删除 bars.csv 失败时仍写「已删除」", [(
        FETCH, "\t\t\tnotes = append(notes, \"删除 bars.csv 失败: \"+errText(rmErr)+\"，该目录没有可用的数据集\")\n",
        "\t\t\tnotes = append(notes, \"已删除 bars.csv\")\n")],
        "C12：删除失败如实说明。")

    _add("S4-O16", MAIN_AGENT, "S4 证据与消息", "raw/ 建不出来时第 2 行不说「只有 failure.json」", [(
        FETCH, "\t\t\tline2 = \"已保留输出目录 \" + f.in.out + \"（只有 failure.json；尚未发出请求）\"\n",
        "\t\t\tline2 = \"已保留输出目录 \" + f.in.out\n")],
        "C10 的字面。")

    _add("S4-O17", MAIN_AGENT, "S4 证据与消息", "用法类的退出码写成 4", [(
        FAULT, "\tcase FaultUsage, FaultInput:\n\t\treturn 2\n", "\tcase FaultInput:\n\t\treturn 2\n")],
        "用法错误退 2。")

    _add("S4-O18", MAIN_AGENT, "S4 证据与消息", "上游类的退出码写成 2", [(
        FAULT, "\tcase FaultUpstream:\n\t\treturn 3\n", "\tcase FaultUpstream:\n\t\treturn 2\n")],
        "上游错误退 3。")

    _add("S4-O19", MAIN_AGENT, "S4 证据与消息", "内部错误也写 failure.json", [(
        FETCH, "\tif fault.Kind != domain.FaultInternal && domain.IsFailureReason(fault.Reason) {\n",
        "\tif domain.IsFailureReason(fault.Reason) {\n")],
        "E7：内部错误没有 failure.json。")

    _add("S4-O20", MAIN_AGENT, "S4 证据与消息", "清单外的原因码也写 failure.json【等价，存活】", [(
        FETCH, "\tif fault.Kind != domain.FaultInternal && domain.IsFailureReason(fault.Reason) {\n",
        "\tif fault.Kind != domain.FaultInternal {\n")],
        "清单外的码在收尾时已换成内部错误；入口等价：收尾函数 fail 的第一句 internalized 已把「非内部错误且原因码不在封闭清单」的 Fault 换成内部错误，其后各分支保留原因码，所以判定处「非内部错误」必含「原因码在清单内」；FailureJSON 另有同样的校验。前提与守着它的用例见 README「S4 最终结论」。")

    _add("S4-O21", MAIN_AGENT, "S4 证据与消息", "收尾不把非 Fault 的错误规范成 Fault（类型断言崩溃的回归）", [(
        FETCH, "\tcase !errors.As(err, &fault):\n\t\terr = domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, \"\", \"%s%s\", internalPrefix,",
        "\tcase false:\n\t\terr = domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, \"\", \"%s%s\", internalPrefix,")],
        "开发席：非 Fault 的错误到了收尾会空指针崩溃。")

    _add("S4-O22", MAIN_AGENT, "S4 证据与消息", "类别之后不写请求区间", [(
        MSGS, "\thead := dr.category + \"（区间 \" + utcSecond(d.in.FromMS) + \" 至 \" + utcSecond(d.in.ToMS) + \"）: \"\n",
        "\thead := dr.category + \": \"\n")],
        "C11：区间统一写在第 1 行的类别之后。")

    _add("S4-O23", MAIN_AGENT, "S4 证据与消息", "explained 按列表顺序取第一个找到的标记", [(
        FETCH, "\t\tif i := strings.Index(message, mark); i >= 0 && i < cut {\n\t\t\tcut = i\n\t\t}\n",
        "\t\tif i := strings.Index(message, mark); i >= 0 {\n\t\t\treturn message[:i]\n\t\t}\n")],
        "开发席：要取最靠前的位置，否则对手方在理由行里伪造标记能把第 3 行带偏。")

    _add("S4-O24", MAIN_AGENT, "S4 证据与消息", "位置一律写成最后一次尝试（丢掉行级与毫秒位置）", [(
        MSGS, "\tlocation := dr.location\n\tif location == \"\" && d.last != nil {\n\t\tlocation = d.last.loc()\n\t}\n",
        "\tlocation := d.last.loc()\n")],
        "行级是 request n row k，数据级是开盘毫秒。")

    _add("S4-O25", MAIN_AGENT, "S4 证据与消息", "位置写成页序号", [
        (MSGS, "\twhere := fmt.Sprintf(\"第 %d 次请求\", d.last.seq)\n", "\twhere := fmt.Sprintf(\"第 %d 次请求\", d.last.page)\n"),
        (JUDGE, "func (a *attempt) loc() string { return fmt.Sprintf(\"request %d\", a.seq) }", "func (a *attempt) loc() string { return fmt.Sprintf(\"request %d\", a.page) }")],
        "测试席裁 1：同一页重试后返回空页时，请求序号大于页序号。")

    _add("S4-O26", MAIN_AGENT, "S4 证据与消息", "重试说明不写等待时长", [(
        MSGS, "\ts := fmt.Sprintf(\"此前已重试 %d 次（等待 %s）\", t.retries, strings.Join(waits, \"、\"))\n",
        "\ts := fmt.Sprintf(\"此前已重试 %d 次\", t.retries)\n\t_ = waits\n")],
        "E3：等待写注入时钟记录的实际睡眠。")

    _add("S4-O27", MAIN_AGENT, "S4 证据与消息", "重试说明的次数少一", [(
        MSGS, "fmt.Sprintf(\"此前已重试 %d 次（等待 %s）\", t.retries, strings.Join(waits, \"、\"))",
        "fmt.Sprintf(\"此前已重试 %d 次（等待 %s）\", t.retries-1, strings.Join(waits, \"、\"))")],
        "已重试 <a-1> 次。")

    _add("S4-O28", MAIN_AGENT, "S4 证据与消息", "最后一次属于不重试的类时不写「这一次不再重试」", [(
        MSGS, "\tif t.finalNoRetry {\n\t\ts += \"，这一次不再重试\"\n\t}\n", "\tif false {\n\t\ts += \"，这一次不再重试\"\n\t}\n")],
        "产品席第 8 条的裁定。")

    _add("S4-O29", MAIN_AGENT, "S4 证据与消息", "「仍是」的条件不看整页是否同一个 5xx", [(
        CLIENT, "\t\t\t\tif len(trail.statuses) == trail.retries+1 && trail.sameStatus() {\n\t\t\t\t\tdec.draft.detail = fmt.Sprintf(\"仍是 HTTP %d\", a.status) + rest",
        "\t\t\t\tif trail.sameStatus() {\n\t\t\t\t\tdec.draft.detail = fmt.Sprintf(\"仍是 HTTP %d\", a.status) + rest")],
        "超时、502、截断、502 应写「最后一次为 502」（v4 第二节点名的序列）。")

    _add("S4-O30", MAIN_AGENT, "S4 证据与消息", "sameStatus 恒为真", [(
        MSGS, "\t\tif s != t.statuses[0] {\n\t\t\treturn false\n\t\t}\n", "\t\tif false && s != t.statuses[0] {\n\t\t\treturn false\n\t\t}\n")],
        "500、502、503、504 应写「最后一次为 504」。")

    _add("S4-O31", MAIN_AGENT, "S4 证据与消息", "按次数触发的预算消息不说上限与「第 N+1 次没有发出」", [(
        CLIENT, "detail: fmt.Sprintf(\"已发出 %d 次尝试，达到单次下载的尝试次数上限，第 %d 次没有发出\", d.attempts, d.attempts+1)}",
        "detail: fmt.Sprintf(\"已发出 %d 次尝试\", d.attempts)}")],
        "v4.2 C5 与产品席第二轮的阻塞 2。")

    _add("S4-O32", MAIN_AGENT, "S4 证据与消息", "上游片段排在证据指向之前", [(
        MSGS, "\tparts = append(parts, d.evidencePointer(dr))\n\tif dr.fragment != \"\" {\n\t\tparts = append(parts, dr.fragment)\n\t}\n",
        "\tif dr.fragment != \"\" {\n\t\tparts = append(parts, dr.fragment)\n\t}\n\tparts = append(parts, d.evidencePointer(dr))\n")],
        "C13：证据指向排在说明之后、上游片段之前；兜底截断只截尾部。")

    _add("S4-O33", MAIN_AGENT, "S4 证据与消息", "证据里的错误说明不净化", [(
        CLIENT, "\t\tmeta.Error = domain.CleanText(wire.TransportText(err), domain.MaxFragmentBytes)\n",
        "\t\tmeta.Error = wire.TransportText(err)\n")],
        "meta 是证据文件，对手方文本同样要净化。")

    _add("S4-O34", MAIN_AGENT, "S4 证据与消息", "耗尽时取了第一次尝试的位置", [(
        CLIENT, "\td.last = a\n\treq, err := http.NewRequest(http.MethodGet, meta.URL, nil)\n",
        "\tif d.last == nil {\n\t\td.last = a\n\t}\n\treq, err := http.NewRequest(http.MethodGet, meta.URL, nil)\n")],
        "C19：重试耗尽时取最后一次尝试的类别与位置。")

    # ============================ U 组：用法校验与基址 ============================

    _add("S4-U1", MAIN_AGENT, "S4 用法与基址", "31 天的范围上限改成严格小于", [(
        LIMITS, "\treturn toMS-fromMS <= l.MaxRange.Milliseconds()\n", "\treturn toMS-fromMS < l.MaxRange.Milliseconds()\n")],
        "恰 31 天允许；命令层用「恰 31 天加空首页」钉住（校验通过并发出请求）。")

    _add("S4-U2", MAIN_AGENT, "S4 用法与基址", "--to 等于当前时刻被拒", [(
        FETCH, "\tif now := in.clock.Now(); in.toMS > now.UnixMilli() {\n", "\tif now := in.clock.Now(); in.toMS >= now.UnixMilli() {\n")],
        "等于允许。")

    _add("S4-U3", MAIN_AGENT, "S4 用法与基址", "--from 等于 1970 被拒", [(
        FETCH, "\tif in.fromMS < 0 {\n", "\tif in.fromMS <= 0 {\n")],
        "不早于 1970-01-01T00:00:00Z（含）。")

    _add("S4-U4", MAIN_AGENT, "S4 用法与基址", "时长不写小时", [(
        FETCH, "\tif hours > 0 {\n\t\tparts = append(parts, fmt.Sprintf(\"%d 小时\", hours))\n", "\tif false && hours > 0 {\n\t\tparts = append(parts, fmt.Sprintf(\"%d 小时\", hours))\n")],
        "「31 天 1 小时」「1 小时 30 分钟」。")

    _add("S4-U5", MAIN_AGENT, "S4 用法与基址", "okx 用 http 被接受", [(
        URL, "\tif scheme == \"http\" {\n\t\treturn nil, rejectURL(echoOther, n, \"--source okx 要求 https，请改为 %s\", correctedHostport(name+\":\"+port))\n\t}\n\tif scheme != \"https\" {",
        "\tif scheme != \"https\" && scheme != \"http\" {")],
        "裁 8：okx 只收 HTTPS。")

    _add("S4-U6", MAIN_AGENT, "S4 用法与基址", "用户信息被接受", [(
        URL, "\tif hostpart, has := userinfoPart(raw); has {\n", "\tif hostpart, has := userinfoPart(raw); false && has {\n")],
        "E16：不得带用户名或密码。")

    _add("S4-U7", MAIN_AGENT, "S4 用法与基址", "端口越界被接受", [(
        URL, "\tif hasPort && (port == \"\" || !plainPort(port)) {\n\t\t// 空端口、端口 0、越界的端口、带前导零或加号的端口：修正值与回显都去掉端口。\n",
        "\tif false {\n\t\t// 空端口、端口 0、越界的端口、带前导零或加号的端口：修正值与回显都去掉端口。\n")],
        "端口须在 1 至 65535 之间（C20：0、65535、65536 等）。")

    _add("S4-U8", MAIN_AGENT, "S4 用法与基址", "带路径被接受", [(
        URL, "\tcase \"路径\":\n\t\treturn nil, baseURLFault(\"--base-url 无效：只能有协议与主机（可带端口），不得带路径；路径由 quay 追加，请改为 %s\", corrected)\n",
        "\tcase \"路径\":\n\t\t_ = corrected\n")],
        "路径由 quay 追加。")

    _add("S4-U9", MAIN_AGENT, "S4 用法与基址", "带查询被接受", [(
        URL, "\tcase \"查询\":\n\t\treturn nil, baseURLFault(\"--base-url 无效：只能有协议与主机（可带端口），不得带查询；请改为 %s\", corrected)\n",
        "\tcase \"查询\":\n\t\t_ = corrected\n")],
        "查询里常带令牌。")

    _add("S4-U10", MAIN_AGENT, "S4 用法与基址", "带片段被接受", [(
        URL, "\tcase \"片段\":\n\t\treturn nil, baseURLFault(\"--base-url 无效：只能有协议与主机（可带端口），不得带片段；请改为 %s\", corrected)\n",
        "\tcase \"片段\":\n\t\t_ = corrected\n")],
        "末尾单独的问号、片段都拒。")

    _add("S4-U11", MAIN_AGENT, "S4 用法与基址", "漏了双斜杠的写法（https:host）被接受", [
        (URL, "\ti := strings.Index(raw, \"://\")\n\tif i < 0 || !plainScheme(raw[:i]) {\n", "\ti := strings.Index(raw, \":\")\n\tif i < 0 || !plainScheme(raw[:i]) {\n"),
        (URL, "\tscheme, authority = strings.ToLower(raw[:i]), raw[i+3:]\n", "\tscheme, authority = strings.ToLower(raw[:i]), raw[i+1:]\n")],
        "不得是 opaque 形式。")

    _add("S4-U12", MAIN_AGENT, "S4 用法与基址", "空端口被接受", [(
        URL, "\tif hasPort && (port == \"\" || !plainPort(port)) {\n", "\tif hasPort && port != \"\" && !plainPort(port) {\n")],
        "C20：https://host: 拒（url.Parse 会放过）。")

    _add("S4-U13", MAIN_AGENT, "S4 用法与基址", "端口带前导零被接受", [(
        URL, "\tif !isDigits(p) || (len(p) > 1 && p[0] == '0') {\n\t\treturn false\n\t}\n", "\tif !isDigits(p) {\n\t\treturn false\n\t}\n")],
        "C20：:0443 拒。")

    _add("S4-U14", MAIN_AGENT, "S4 用法与基址", "默认基址写错", [(
        URL, "\tDefaultBaseURL = \"https://openapi.okx.com\"\n", "\tDefaultBaseURL = \"https://www.okx.com\"\n")],
        "P01：省略 --base-url 时的默认值用字面值钉住。")

    _add("S4-U15", MAIN_AGENT, "S4 用法与基址", "主机字符集门被去掉", [(
        URL, "\t\tcase c == '.' || c == '-' || c == '_' || c == ':' || c == '[' || c == ']':\n\t\tdefault:\n\t\t\treturn false\n",
        "\t\tcase c >= 0x20:\n\t\tdefault:\n\t\t\treturn false\n")],
        "安全席：含 U+202E 的主机、带控制字符的主机都拒，且不回显。")

    _add("S4-U16", MAIN_AGENT, "S4 用法与基址", "回显不看主机字符集", [(
        URL, "\tif _, host, ok := strings.Cut(echo, \"://\"); ok && plainHostText(host) {", "\tif _, _, ok := strings.Cut(echo, \"://\"); ok {")],
        "回显只留校验过的协议、主机与端口。原替换串留着未使用的 host 而编译失败（记为 invalid）；"
        "可达的输入是空主机而端口不合法（https://:0）：回显只剩协议，主机为空，不回显。")

    _add("S4-U17", MAIN_AGENT, "S4 用法与基址", "协议段的合法性检查被去掉", [(
        URL, "\tfor i := 0; i < len(s); i++ {\n\t\tc := s[i]\n\t\tswitch {\n\t\tcase c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':\n\t\tcase i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):\n",
        "\tfor i := 0; i < 0; i++ {\n\t\tc := s[i]\n\t\tswitch {\n\t\tcase c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':\n\t\tcase i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):\n")],
        "安全席：user:s3cret@https://host 把凭据写在协议的位置，不得回显。")

    _add("S4-U18", MAIN_AGENT, "S4 用法与基址", "主机段的长度上限被去掉", [(
        URL, "\tcase len(authority) > 300:\n", "\tcase len(authority) > 300000:\n")],
        "7 万字符的主机名：拒，且 stderr 不超过 1 KiB。")

    _add("S4-U19", MAIN_AGENT, "S4 用法与基址", "用户信息里有斜杠的写法不被识别", [(
        URL, "\tif slashyUserinfo(raw) {\n\t\treturn \"\", true\n\t}\n", "\tif false {\n\t\treturn \"\", true\n\t}\n")],
        "https://user:pa//ss@host：@ 之前是用户信息，只拒、不回显、不给主机段。")

    _add("S4-U20", MAIN_AGENT, "S4 用法与基址", "端口不合法时仍整段回显（端口位置可能是口令）", [(
        URL, "\tif portOK && hasPort && port != \"\" && plainPort(port) {\n\t\techoOther = echoHost\n\t}\n",
        "\tif true {\n\t\techoOther = echoHost\n\t}\n")],
        "安全席：https://user:s3cret//host 的口令落在端口位置，只回显主机。")

    _add("S4-U21", MAIN_AGENT, "S4 用法与基址", "修正值的出口自检被去掉", [(
        URL, "\tif host != \"\" && len(host) <= 253 && plainHostText(host) {\n", "\tif host != \"\" {\n")],
        "开发席：方括号不成对、超长主机的修正值自己都不被接受；性质用例「请改为 X 的 X 必须被接受」。")

    _add("S4-U22", MAIN_AGENT, "S4 用法与基址", "okx 接受 --instrument", [(
        MAIN, "\t\tif wasSet(fs, \"instrument\") {\n\t\t\treturn fail(\"okx 源固定拉取 BTC-USDT，不接受 --instrument\")\n\t\t}\n", "")],
        "v4 第十节。")

    _add("S4-U23", MAIN_AGENT, "S4 用法与基址", "--from 等于 --to 被接受", [(
        MAIN, "\t\tif !fromT.Before(toT) {\n\t\t\treturn fail(\"--from 须早于 --to\")\n\t\t}\n", "")],
        "--from 须早于 --to。")

    # ============================ G 组：守卫与依赖方向 ============================

    _add("S4-G1", MAIN_AGENT, "S4 守卫与依赖", "非测试代码经别名导入调用 time.Now", [
        (EVID, "\t\"net\"\n\t\"path/filepath\"\n\t\"time\"\n", "\t\"net\"\n\t\"path/filepath\"\n\t\"time\"\n\ttm \"time\"\n"),
        (EVID, "func ErrText(err error) string {\n\tif err == nil {\n\t\treturn \"\"\n\t}\n",
         "func ErrText(err error) string {\n\tif tm.Now().IsZero() {\n\t\treturn \"\"\n\t}\n")],
        "AST 守卫：真实时钟只许在 internal/clock/real.go；别名导入同样拦下。")

    _add("S4-G2", MAIN_AGENT, "S4 守卫与依赖", "非测试代码点导入", [
        (FAULT, "import (\n\t\"errors\"\n\t\"fmt\"\n)\n", "import (\n\t\"errors\"\n\t. \"fmt\"\n)\n"),
        (FAULT, "\treturn &Fault{Kind: kind, Reason: reason, Location: location, Message: fmt.Sprintf(format, a...)}\n",
         "\treturn &Fault{Kind: kind, Reason: reason, Location: location, Message: Sprintf(format, a...)}\n")],
        "AST 守卫：点导入后直接写 Now() 就拦不住。")

    _add("S4-G3", MAIN_AGENT, "S4 守卫与依赖", "非测试代码出现浮点字面量", [(
        LIMITS, "\t\tRequestTimeout: 10 * time.Second,\n", "\t\tRequestTimeout: 10.0 * time.Second,\n")],
        "AST 守卫：全模块零浮点。")

    _add("S4-G4", MAIN_AGENT, "S4 守卫与依赖", "InsecureSkipVerify 以选择子出现", [(
        WCLIENT, "\t\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\n",
        "\t\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\n\t\tt.TLSClientConfig.InsecureSkipVerify = true //nolint:staticcheck\n")],
        "AST 守卫：非测试代码禁这个标识符。")

    _add("S4-G5", MAIN_AGENT, "S4 守卫与依赖", "非测试代码调用 os.Getenv", [
        (FETCH, "\t\"io/fs\"\n\t\"net/url\"\n", "\t\"io/fs\"\n\t\"net/url\"\n\t\"os\"\n"),
        (FETCH, "func utcSecond(ms int64) string { return time.UnixMilli(ms).UTC().Format(\"2006-01-02T15:04:05Z\") }\n",
         "func utcSecond(ms int64) string { _ = os.Getenv(\"QUAY_X\"); return time.UnixMilli(ms).UTC().Format(\"2006-01-02T15:04:05Z\") }\n")],
        "AST 守卫：不出现读环境变量的调用。")

    _add("S4-G6", MAIN_AGENT, "S4 守卫与依赖", "协议桩里调用 time.Now（白名单只放行 time.After）", [(
        STUB, "\t\t\tcase <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死\n",
        "\t\t\tcase <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死\n\t\t\t\t_ = time.Now()\n")],
        "AST 守卫：internal/teststub/okx/okx.go 只豁免 After。")

    _add("S4-G7", MAIN_AGENT, "S4 守卫与依赖", "低层包导入高层包（适配器导入 report）", [(
        PAGE, "\t\"example.com/quay/internal/domain\"\n", "\t\"example.com/quay/internal/domain\"\n\t_ \"example.com/quay/internal/report\"\n")],
        "依赖方向守卫：第 3 层不得导入第 5 层。")

    _add("S4-G8", MAIN_AGENT, "S4 守卫与依赖", "协议桩里调用 time.Sleep（白名单只放行 time.After）", [(
        STUB, "\t\t\tcase <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死\n",
        "\t\t\tcase <-time.After(3 * time.Second): // 兜底：超时失效时用例在 3 秒内失败，不会挂死\n\t\t\t\ttime.Sleep(0)\n")],
        "AST 守卫：Sleep 只许在 internal/clock/real.go。")

    _add("S4-G9", MAIN_AGENT, "S4 守卫与依赖", "真实时钟在 cmd/quay/ 之外被引用", [(
        CLIENT, "func Download(in Input) (*Result, *domain.Fault) {\n\tif in.Base == nil",
        "func Download(in Input) (*Result, *domain.Fault) {\n\t_ = clock.NewReal()\n\tif in.Base == nil")],
        "C19：真实时钟的构造函数只许在 cmd/quay/ 引用。")

    _add("S4-G10", MAIN_AGENT, "S4 守卫与依赖", "InsecureSkipVerify 以复合字面量的键出现", [(
        WCLIENT, "\t\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\n",
        "\t\tt.TLSClientConfig = &tls.Config{RootCAs: roots, InsecureSkipVerify: true} //nolint:staticcheck\n")],
        "C7：这时它是 Ident，不是选择子。")

    # ============================ 13 个 S3 定义的修订（原串因 S4 的搬迁而失效） ============================

    REVISIONS["S3"] = [
        (REPORT_JSON, "import (\n\t\"encoding/json\"\n\t\"fmt\"\n\n\t\"example.com/quay/internal/dataset\"\n",
         "import (\n\t\"bytes\"\n\t\"encoding/json\"\n\t\"fmt\"\n\n\t\"example.com/quay/internal/dataset\"\n"),
        (REPORT_JSON, "func SummaryJSON(doc SummaryDoc) ([]byte, error) { return domain.EncodeJSON(doc) }\n",
         L("func SummaryJSON(doc SummaryDoc) ([]byte, error) {",
           "\traw, err := domain.EncodeJSON(doc)",
           "\tif err != nil {",
           "\t\treturn nil, err",
           "\t}",
           "\treturn bytes.Replace(raw, []byte(`\"initial_cash\": \"`+doc.InitialCash+`\"`), []byte(`\"initial_cash\": `+doc.InitialCash), 1), nil",
           "}",
           "")),
    ]
    REVISIONS["T10"] = [(FAIL, "\tif !IsFailureReason(f.Reason) {\n\t\treturn nil, fmt.Errorf(\"原因码 %q 不在 failure.json 的封闭清单内\", f.Reason)\n\t}\n", "")]
    REVISIONS["TS-G1"] = [(OUTDIR, "func (OSFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(name) }\n",
                            "func (OSFS) Stat(name string) (fs.FileInfo, error) {\n\t_, _ = os.LookupEnv(\"PATH\")\n\treturn os.Stat(name)\n}")]
    REVISIONS["TS-G2"] = [
        (OUTDIR, "\t\"os\"\n\t\"path/filepath\"\n\n\t\"example.com/quay/internal/domain\"\n)", "\t\"os\"\n\t\"path/filepath\"\n\ttm \"time\"\n\n\t\"example.com/quay/internal/domain\"\n)"),
        (OUTDIR, "func (OSFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(name) }\n",
         "func (OSFS) Stat(name string) (fs.FileInfo, error) {\n\t_ = tm.Now()\n\treturn os.Stat(name)\n}"),
    ]
    REVISIONS["TS-O1"] = [
        (NAMES, "\tSuccessFiles = []string{\"run.json\", \"signals.csv\", \"orders.csv\", \"fills.csv\", \"equity.csv\", \"report.html\", \"summary.json\"}\n",
         "\tSuccessFiles = []string{\"run.json\", \"signals.csv\", \"fills.csv\", \"orders.csv\", \"equity.csv\", \"report.html\", \"summary.json\"}\n"),
        (NAMES, "\tFailureFiles = []string{\"run.json\", \"signals.csv\", \"orders.csv\", \"fills.csv\", \"equity.csv\", \"failure.json\", \"summary.json\"}\n",
         "\tFailureFiles = []string{\"run.json\", \"signals.csv\", \"fills.csv\", \"orders.csv\", \"equity.csv\", \"failure.json\", \"summary.json\"}\n"),
        ("internal/report/view.go", "\t\t{Name: \"orders.csv\", Data: OrdersCSV(in.Result.Orders)},\n\t\t{Name: \"fills.csv\", Data: FillsCSV(in.Result.Fills)},\n",
         "\t\t{Name: \"fills.csv\", Data: OrdersCSV(in.Result.Orders)},\n\t\t{Name: \"orders.csv\", Data: FillsCSV(in.Result.Fills)},\n"),
    ]
    REVISIONS["W1"] = [
        (OUTDIR, "func Publish(fs FS, dir string, files []File, last File) error {\n\tfor _, f := range files {\n",
         "func Publish(fs FS, dir string, files []File, last File) error {\n\tif err := writeOne(fs, dir, last); err != nil {\n\t\treturn err\n\t}\n\tfor _, f := range files {\n"),
        (OUTDIR, "\treturn writeOne(fs, dir, last)\n}\n", "\treturn nil\n}\n"),
    ]
    REVISIONS["W2"] = [(BACKTEST, "&plain{fmt.Errorf(\"%w\\n%s\", err, outdir.CleanupOnFailure(in.fs, in.out))}",
                         "&plain{fmt.Errorf(\"%w\\n输出目录 %s 未清理\", err, in.out)}")]
    REVISIONS["W3"] = [(OUTDIR, "\tif err := fs.RemoveAll(dir); err != nil {\n\t\treturn fmt.Sprintf(\"清理输出目录 %s 失败: %v，请手动删除\", dir, err)\n\t}\n",
                         "\t_ = fs.RemoveAll(dir)\n")]
    REVISIONS["W4"] = [(OUTDIR, "\tif err := fs.Mkdir(dir); err != nil {\n", "\tif err := fs.Mkdir(dir); err != nil && !errors.Is(err, os.ErrExist) {\n")]
    REVISIONS["W5"] = [(BACKTEST, "\tif mkdirErr := outdir.CreateDir(in.fs, in.out); mkdirErr != nil {\n",
                         "\tif mkdirErr := outdir.CreateDir(in.fs, in.out); mkdirErr != nil && mkdirErr.(*domain.Fault).Reason != \"out_exists\" {\n")]
    REVISIONS["W6"] = [
        (BACKTEST, "\tif err := outdir.CreateDir(in.fs, in.out); err != nil {\n\t\treturn \"\", &plain{err}\n\t}\n\tif err := outdir.Publish(in.fs, in.out, files, last); err != nil {\n",
         "\tif err := outdir.Publish(in.fs, in.out, files, last); err != nil {\n"),
        (BACKTEST, "\t// 全部计算成功后、建目录之前，把七个文件都在内存里渲染好：渲染错误不会留下半成品目录。\n",
         "\tif err := outdir.CreateDir(in.fs, in.out); err != nil {\n\t\treturn \"\", &plain{err}\n\t}\n\t// 全部计算成功后、建目录之前，把七个文件都在内存里渲染好：渲染错误不会留下半成品目录。\n"),
        (BACKTEST, "\t\t// 重放后的账本渲染不出失败输出：退回只有 stderr。\n\t\treturn err\n\t}\n\tif mkdirErr := outdir.CreateDir(in.fs, in.out); mkdirErr != nil {\n\t\t// 目录已被占用、父目录不存在或建目录失败：不写任何文件，预存目录不动。\n\t\treturn finish(\"失败详情未写出：\" + strings.ReplaceAll(mkdirErr.Error(), \"\\n\", \"；\"))\n\t}\n\tif perr := outdir.Publish(in.fs, in.out, files, last); perr != nil {\n",
         "\t\t// 重放后的账本渲染不出失败输出：退回只有 stderr。\n\t\treturn err\n\t}\n\tif perr := outdir.Publish(in.fs, in.out, files, last); perr != nil {\n"),
        (BACKTEST, "\tfiles, last, rerr := (report.Input{\n\t\tCommand: \"backtest\", RunMode: report.RunModeReplay,\n",
         "\tif mkdirErr := outdir.CreateDir(in.fs, in.out); mkdirErr != nil {\n\t\t// 目录已被占用、父目录不存在或建目录失败：不写任何文件，预存目录不动。\n\t\treturn finish(\"失败详情未写出：\" + strings.ReplaceAll(mkdirErr.Error(), \"\\n\", \"；\"))\n\t}\n\tfiles, last, rerr := (report.Input{\n\t\tCommand: \"backtest\", RunMode: report.RunModeReplay,\n"),
    ]
    REVISIONS["X-rename-no-cleanup"] = [(OUTDIR, "\t\tos.Remove(tmp)\n\t\treturn err\n\t}\n\treturn nil\n}\n", "\t\treturn err\n\t}\n\treturn nil\n}\n")]
    REVISIONS["X-tmpfail-no-cleanup"] = [(OUTDIR, "\t\tif fi, statErr := os.Lstat(tmp); statErr == nil && fi.Mode().IsRegular() {\n\t\t\tos.Remove(tmp)\n\t\t}\n", "")]

    for mutation in MUTATIONS:
        if mutation["id"] in REVISIONS:
            mutation["edits"] = REVISIONS[mutation["id"]]


_add_s4_mutations()
GROUP_ORDER += [
    "S4 下载循环",
    "S4 正文与上限",
    "S4 JSON 与行",
    "S4 传输与状态",
    "S4 证据与消息",
    "S4 用法与基址",
    "S4 守卫与依赖",
]


# ---- 输出顺序：先按 RECORD 的分组顺序，组内按编号里的数字自然排序 ----
import re  # noqa: E402  （只用于下面的排序）


def _natural_key(mid: str):
    parts = re.split(r"(\d+)", mid)
    return tuple((1, int(p)) if p.isdigit() else (0, p) for p in parts if p != "")


# ---- S7 新增（S7 遗留清单第 20 条，原 S4-5 第 2 条）----
_add("S7-internalized", TEST, "后续新增", "internalized 不把清单外原因码换成内部错误", [(
    "cmd/quay/fetch.go",
    "fault.Kind == domain.FaultUsage || !domain.IsFailureReason(fault.Reason)",
    "fault.Kind == domain.FaultUsage")],
    "S7 遗留清单第 20 条（原 S4-5 第 2 条）：去掉「原因码不在封闭清单内」这一半判定，清单外的 Fault 原样返回。"
    "S4-O20 之所以等价，正是因为本函数在入口已把清单外原因码换成内部错误。")

MUTATIONS.sort(key=lambda m: (GROUP_ORDER.index(m["group"]), _natural_key(m["id"])))

