# -*- coding: utf-8 -*-
"""quay S3 变异清单（重建版，基准 git 提交 c494efd）。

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
    'return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")',
    'return time.UnixMilli(ms).Format("2006-01-02T15:04:05Z")')],
    "去掉 .UTC()，按进程的本地时区格式化。")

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
    'func utcSecond(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }',
    L('func utcSecond(ms int64) string {',
      "\t_ = time.Now()",
      '\treturn time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")',
      "}"))],
    "调用后丢弃结果，行为不变，只有 AST 守卫能拦下。")

_add("O5", MAIN, "其他", "非测试代码引用本地时区", [(
    FORMAT,
    'func utcSecond(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }',
    L("func utcSecond(ms int64) string {",
      '\treturn time.UnixMilli(ms).In(time.Local).Format("2006-01-02T15:04:05Z")',
      "}"))],
    "utcSecond 按本地时区格式化。行变长后 gofmt 会把单行函数展开成三行，替换串直接写成展开后的样子。")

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


# ---- 输出顺序：先按 RECORD 的分组顺序，组内按编号里的数字自然排序 ----
import re  # noqa: E402  （只用于下面的排序）


def _natural_key(mid: str):
    parts = re.split(r"(\d+)", mid)
    return tuple((1, int(p)) if p.isdigit() else (0, p) for p in parts if p != "")


MUTATIONS.sort(key=lambda m: (GROUP_ORDER.index(m["group"]), _natural_key(m["id"])))

