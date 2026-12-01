package report

import (
	"fmt"
	"strconv"
	"strings"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// Input 是生成一次运行的全部输出所需的输入。
type Input struct {
	Command         string // 写入 failure.json 的命令名
	RunMode         string // run.json 的 run_mode：RunModeReplay 或 RunModeLive
	Meta            dataset.Metadata
	Bars            []domain.Candle // 已处理的 K 线，升序
	Gaps            []dataset.Gap   // 由 dataset.Gaps 按同一区间算出，图与数据质量共用
	Config          *engine.Config
	Result          engine.Result
	SignalsSHA      string // 外部信号文件原始字节的指纹，没有文件时为空串
	ConfigSHA       string // 配置文件原始字节的指纹
	AppVersion      string
	StopReason      string
	Failure         *domain.Fault
	FailureExitCode int
	CaptureStatus   string
	CaptureStop     string
	Stream          *StreamDoc
}

// Files 渲染一次运行的全部输出：前六个文件按发布顺序返回，收尾标记 summary.json 单独返回。
// 全部字节都在内存里生成，渲染错误发生在建目录之前。成功与失败运行的目录都是 7 个条目：
// 成功有 report.html、没有 failure.json，失败相反。
func (in Input) Files() (files []File, last File, err error) {
	if in.Config == nil {
		return nil, File{}, fmt.Errorf("生成输出缺少配置")
	}
	sum, err := SummaryFrom(in.Result.Summary, in.StopReason)
	if err != nil {
		return nil, File{}, err
	}
	// 失败运行的账本截到出错之前：游标没走到的信号行还没有判定结果，不写；
	// 加载期已判定的 outside_window、duplicate 行照常写出。signals_count 等于写出的行数。
	rows := in.Result.Signals
	if in.Failure != nil {
		rows = nil
		for _, r := range in.Result.Signals {
			if r.Result != "" {
				rows = append(rows, r)
			}
		}
		sum.SignalsCount = int64(len(rows))
	}
	cfgJSON, err := ConfigJSON(in.Config)
	if err != nil {
		return nil, File{}, err
	}
	runJSON, err := RunJSON(RunDoc{
		SchemaVersion: SchemaVersion,
		AppVersion:    in.AppVersion,
		RunMode:       in.RunMode,
		Source:        in.Meta.Source,
		Market:        in.Meta.Market,
		Instrument:    in.Meta.Instrument,
		BaseUnit:      in.Meta.BaseUnit,
		QuoteUnit:     in.Meta.QuoteUnit,
		BarsSHA256:    in.Meta.BarsSHA256,
		SignalsSHA256: in.SignalsSHA,
		ConfigSHA256:  in.ConfigSHA,
		Dataset:       DatasetDocOf(in.Meta),
		Config:        cfgJSON,
		CaptureStatus: in.CaptureStatus, CaptureStop: in.CaptureStop, Stream: in.Stream,
	})
	if err != nil {
		return nil, File{}, err
	}
	files = []File{
		{Name: "run.json", Data: runJSON},
		{Name: "signals.csv", Data: SignalsCSV(rows)},
		{Name: "orders.csv", Data: OrdersCSV(in.Result.Orders)},
		{Name: "fills.csv", Data: FillsCSV(in.Result.Fills)},
		{Name: "equity.csv", Data: EquityCSV(in.Result.Equity)},
	}
	if in.Failure != nil {
		exitCode := in.FailureExitCode
		if exitCode == 0 {
			exitCode = in.Failure.ExitCode()
		}
		fj, err := domain.FailureJSON(in.Failure, in.Command, in.Meta.Source, exitCode)
		if err != nil {
			return nil, File{}, err
		}
		files = append(files, File{Name: "failure.json", Data: fj})
	}
	if in.Failure == nil || (in.RunMode == RunModeLive && len(in.Bars) > 0) {
		html, err := in.HTML()
		if err != nil {
			return nil, File{}, err
		}
		files = append(files, File{Name: "report.html", Data: html})
	}
	sumJSON, err := SummaryJSON(sum)
	if err != nil {
		return nil, File{}, err
	}
	return files, File{Name: SummaryName, Data: sumJSON}, nil
}

// HTML 渲染 report.html。
func (in Input) HTML() ([]byte, error) {
	v, err := BuildView(in)
	if err != nil {
		return nil, err
	}
	return Render(v)
}

// View 是 report.html 的视图模型。只有字符串、整数、布尔、数组与切片，没有 map 与浮点数；
// 坐标都是整数像素，模板不做运算，只按固定顺序输出。
type View struct {
	Title      string
	Parts      []string // 一行身份：来源、市场、标的、周期、策略或外部信号、UTC 区间、模拟成交声明、状态
	Numbers    []Number
	Anomalies  []string // 有非零项才出现
	Charts     []Chart  // 价格、净值、回撤，自上而下
	Hint       string   // 图表上方的提示行，按本次运行实际提供的悬浮来写
	ChartNotes []string
	Orders     Table
	Signals    Table
	Quality    Quality
	Method     []string // 固定的口径说明
}

// Number 是摘要表的一行：名称、账本字符串与单位。
type Number struct {
	Label string
	Value string
	Unit  string
}

// Table 是一张报告表格，表头与单元格都是字符串。
type Table struct {
	ID      string // 钩子 id
	Caption string
	Headers []string
	Rows    [][]string
	Count   int
	Long    bool   // 行数超过阈值：折叠起来，由读者展开
	Empty   string // 没有行时的说明
}

// Quality 是数据质量块：逐项键值、缺口明细与抽样说明。
type Quality struct {
	Rows     []KV
	GapRows  []GapRow
	GapCount int
	GapTotal int64 // 各段缺失根数之和
	GapsLong bool
}

// KV 是一户键值。
type KV struct {
	Label string
	Value string
}

// GapRow 是一段缺口：起止的 UTC 时刻与缺失根数。
type GapRow struct {
	Start   string
	End     string
	Minutes string
}

// BuildView 由一次成功运行的输入算出报告的视图模型。
func BuildView(in Input) (View, error) {
	meta, cfg, res := in.Meta, in.Config, in.Result
	if cfg == nil {
		return View{}, fmt.Errorf("生成报告缺少配置")
	}
	status, err := StatusForStop(in.StopReason)
	if err != nil {
		return View{}, err
	}
	bars := in.Bars
	n := len(bars)
	if n == 0 {
		return View{}, fmt.Errorf("没有可画出的 K 线")
	}
	// 净值行与 K 线逐根对齐：图上的点、悬浮信息与数据质量都按这个对应关系取值。
	if len(res.Equity) != n {
		return View{}, fmt.Errorf("净值行数 %d 与 K 线根数 %d 不一致", len(res.Equity), n)
	}
	for i := range bars {
		if res.Equity[i].BarOpenTimeMS != bars[i].OpenTimeMS {
			return View{}, fmt.Errorf("第 %d 行净值的 K 线时刻 %d 与 K 线不一致",
				i+1, res.Equity[i].BarOpenTimeMS)
		}
	}
	base, unit := displayUnits(meta)
	window := utcSecond(meta.FromMS) + " 至 " + utcSecond(meta.ToMS)

	v := View{Title: fmt.Sprintf("quay %s · %s · %s", reportTitle(in.Command), meta.Instrument, window)}
	v.Parts = []string{
		"来源 " + Explain(sourceText, meta.Source),
		"市场 " + meta.Market,
		"标的 " + meta.Instrument,
		"周期 " + periodText(meta.BarMS),
		strategyText(cfg),
		"UTC 区间 " + window + "（左闭右开）",
		"成交 全部为模拟账户成交，不是实盘下单",
		"状态 " + Explain(statusText, status),
	}
	if in.CaptureStatus != "" {
		v.Parts = append(v.Parts, "录制回放 "+Explain(captureStatusText, in.CaptureStatus))
		if in.CaptureStop != "" {
			v.Parts = append(v.Parts, "录制终止原因 "+in.CaptureStop)
		}
	}
	s := res.Summary
	v.Numbers = []Number{
		{Label: "期末净值", Value: s.FinalEquity.String(), Unit: unit},
		{Label: "收益率", Value: s.ReturnRatio.String(), Unit: "比例（" + Percent(s.ReturnRatio) + "）"},
		{Label: "最大回撤", Value: s.MaxDrawdownRatio.String(), Unit: "比例（" + Percent(s.MaxDrawdownRatio) + "）"},
		{Label: "手续费合计", Value: s.TotalFees.String(), Unit: unit},
		{Label: "成交笔数", Value: strconv.FormatInt(s.FillsCount, 10), Unit: "笔"},
	}
	v.Anomalies = anomalies(res, in.Gaps)
	v.Charts, v.ChartNotes = buildCharts(in)
	v.Hint = chartHint(v.Charts[0], v.Charts[1])
	v.Orders = orderTable(res, base, unit)
	v.Signals = signalTable(res, base)
	v.Quality = qualityOf(in, v.Charts[0].Sampled, v.Charts[1].Kept)
	v.Method = methodNotes(cfg, base, unit)
	return v, nil
}

var captureStatusText = map[string]string{
	dataset.CaptureCompleted:   "已完成",
	dataset.CaptureInterrupted: "已中断并保存",
	dataset.CaptureRecovered:   "已恢复连续前缀",
}

// chartHint 是图表上方的提示行，按本次运行实际提供的悬浮来写：价格图能不能悬浮 K 线、
// 是逐个标记悬浮还是逐列汇总，净值图与回撤图有没有逐列悬浮。写死的提示会与抽样等状态不符。
func chartHint(price, equity Chart) string {
	var parts []string
	switch {
	case len(price.Columns) > 0:
		parts = append(parts, "价格图：带标记的根太多，悬浮改为每一列的汇总")
	case price.Sampled:
		parts = append(parts, "价格图：抽样后的收盘价折线不悬浮，信号点与成交点可悬浮")
	default:
		parts = append(parts, "价格图：悬浮 K 线、信号点与成交点可看到明细")
	}
	if len(equity.Columns) > 0 {
		parts = append(parts, "净值图与回撤图：逐列悬浮，给出该分钟的数值")
	} else {
		parts = append(parts, "净值图与回撤图：不提供悬浮，明细见 CSV")
	}
	return strings.Join(parts, "；") + "。颜色含义见下方图例。"
}

// reportTitle 给出报告的名称。
func reportTitle(command string) string {
	switch command {
	case "backtest":
		return "回测报告"
	case "paper":
		return "实时模拟报告"
	}
	return command + " 报告"
}

// strategyText 描述策略模式或外部信号。
func strategyText(cfg *engine.Config) string {
	if cfg.Mode == engine.ModeStrategy {
		return "策略 " + cfg.StrategyID + "（" + describeParams(cfg.Strategy.Params()) + "）"
	}
	return "信号 外部目标仓位文件"
}

// periodText 把周期毫秒数写成分钟数加 m。
func periodText(barMS int64) string {
	return strconv.FormatInt(barMS/domain.BarMs, 10) + "m"
}

// anomalies 列出值得注意的非零计数：被拒、被忽略、缺口跳过、区间外与重复的信号，
// 被拒、被取消、过期与零量跳过的订单，以及缺口。没有异常时为空。
func anomalies(res engine.Result, gaps []dataset.Gap) []string {
	var sig, ord tally
	var sRejected, sIgnored, sSkipped, sOutside, sDup int64
	var oRejected, oCancelled, oExpired, oSkips int64
	for _, s := range res.Signals {
		switch s.Result {
		case domain.ResultRejected:
			sRejected++
		case domain.ResultIgnored:
			sIgnored++
		case domain.ResultGapSkipped:
			sSkipped++
		case domain.ResultOutsideWindow:
			sOutside++
		case domain.ResultDuplicate:
			sDup++
		}
	}
	for _, o := range res.Orders {
		switch o.Status {
		case domain.OrderRejected:
			oRejected++
		case domain.OrderCancelled:
			oCancelled++
		case domain.OrderExpired:
			oExpired++
		}
		oSkips += o.ZeroVolumeSkips
	}
	sig.add("被拒（rejected）", sRejected, "条")
	sig.add("被忽略（ignored）", sIgnored, "条")
	sig.add("缺口跳过（gap_skipped）", sSkipped, "条")
	sig.add("区间外（outside_window）", sOutside, "条")
	sig.add("重复（duplicate）", sDup, "条")
	ord.add("被拒（rejected）", oRejected, "张")
	ord.add("被取消（cancelled）", oCancelled, "张")
	ord.add("过期（expired）", oExpired, "张")
	ord.add("零量跳过", oSkips, "次")
	var out []string
	if t := sig.text("信号："); t != "" {
		out = append(out, t)
	}
	if t := ord.text("订单："); t != "" {
		out = append(out, t)
	}
	if len(gaps) > 0 {
		var total int64
		for _, g := range gaps {
			total += g.Minutes()
		}
		out = append(out, fmt.Sprintf("缺口 %d 段、共 %d 根：图中以色带表示，净值与回撤曲线在中段缺口处断开",
			len(gaps), total))
	}
	return out
}

// tally 收集非零计数，写成「说明 数量 单位」并用顿号连接。
type tally struct{ items []string }

func (t *tally) add(what string, count int64, unit string) {
	if count > 0 {
		t.items = append(t.items, fmt.Sprintf("%s %d %s", what, count, unit))
	}
}

// text 返回带前缀的汇总；没有任何非零项时返回空串。
func (t tally) text(prefix string) string {
	if len(t.items) == 0 {
		return ""
	}
	return prefix + strings.Join(t.items, "、")
}
