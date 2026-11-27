package report

import (
	"fmt"
	"strconv"
	"strings"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/engine"
)

// dash 是表格里「没有这一项」的占位：未成交的订单没有成交明细，成交的订单没有拒单原因。
const dash = "—"

// orderStatuses 是订单终态的固定顺序。
var orderStatuses = []string{domain.OrderFilled, domain.OrderRejected, domain.OrderCancelled, domain.OrderExpired}

// orderTable 把订单与成交明细并成一张表：既回答「成交了什么」，也回答「为什么没成交」。
// 每张订单至多有一笔成交，按来源与信号 id 对应。
func orderTable(res engine.Result, base, unit string) Table {
	t := Table{
		ID:      "orders",
		Caption: "订单",
		Headers: []string{
			"来源", "信号 ID", "方向", "目标仓位（" + base + "）", "数量（" + base + "）", "状态", "原因", "零量跳过",
			"成交价（" + unit + "）", "名义额（" + unit + "）", "手续费（" + unit + "）",
			"模拟成交时刻（UTC）", "记录时刻（UTC）", "成交后现金（" + unit + "）", "成交后持仓（" + base + "）",
		},
		Empty: "本次运行没有进入待执行席位的信号。",
	}
	fills := make(map[string]int, len(res.Fills))
	for i, f := range res.Fills {
		fills[f.Source+"/"+f.SignalID] = i
	}
	for _, o := range res.Orders {
		row := []string{
			o.Source, o.SignalID, cell(sideText, o.Side), o.Target.String(), o.Qty.String(),
			cell(orderStatusText, o.Status), cell(orderReasonText, o.Reason), strconv.FormatInt(o.ZeroVolumeSkips, 10),
		}
		if i, ok := fills[o.Source+"/"+o.SignalID]; ok {
			f := res.Fills[i]
			row = append(row, f.Price.String(), f.Notional.String(), f.Fee.String(),
				utcSecond(f.ModeledFillTimeMS), utcSecond(f.RecordedAtMS), f.CashAfter.String(), f.PositionAfter.String())
		} else {
			row = append(row, dash, dash, dash, dash, dash, dash, dash)
		}
		t.Rows = append(t.Rows, row)
	}
	t.Count, t.Long = len(t.Rows), len(t.Rows) > collapseRows
	return t
}

// signalTable 列出没有订单的信号：被拒、被忽略、未变化、缺口跳过、区间外与重复。
// 进入订单的信号已在订单表里。
func signalTable(res engine.Result, base string) Table {
	t := Table{
		ID:      "signals",
		Caption: "未进入订单的信号",
		Headers: []string{
			"来源", "信号 ID", "事件时刻（UTC）", "可用时刻（UTC）", "目标仓位（" + base + "）", "结果", "原因",
		},
	}
	ordered := make(map[string]bool, len(res.Orders))
	for _, o := range res.Orders {
		ordered[o.Source+"/"+o.SignalID] = true
	}
	for _, s := range res.Signals {
		if s.Result == domain.ResultAccepted && ordered[s.Source+"/"+s.ID] {
			continue
		}
		t.Rows = append(t.Rows, []string{
			s.Source, s.ID, utcSecond(s.EventTimeMS), utcSecond(s.AvailableAtMS), s.Target.String(),
			cell(signalResultText, s.Result), cell(signalReasonText, s.Reason),
		})
	}
	t.Count, t.Long = len(t.Rows), len(t.Rows) > collapseRows
	t.Empty = "每条信号都进入了订单。"
	if len(res.Signals) == 0 {
		t.Empty = "本次运行没有信号。"
	}
	return t
}

// cell 把枚举码写成「中文释义（原始码）」；留空的码显示占位符。
func cell(texts map[string]string, code string) string {
	if code == "" {
		return dash
	}
	return Explain(texts, code)
}

// qualityOf 汇集数据质量块：来源与口径、区间与根数、缺口、上游计数、输入指纹、
// 策略参数与交易成本、信号与订单的计数、抽样说明。
func qualityOf(in Input, sampled bool, kept int) Quality {
	meta, cfg, res := in.Meta, in.Config, in.Result
	n := len(in.Bars)
	base, unit := displayUnits(meta)
	q := Quality{GapCount: len(in.Gaps)}
	row := func(label, value string) { q.Rows = append(q.Rows, KV{Label: label, Value: value}) }
	var zeroVol int64
	for _, b := range in.Bars {
		if b.Volume == 0 {
			zeroVol++
		}
	}
	for _, g := range in.Gaps {
		q.GapTotal += g.Minutes()
		q.GapRows = append(q.GapRows, GapRow{
			Start: utcSecond(g.StartMS), End: utcSecond(g.EndMS), Minutes: strconv.FormatInt(g.Minutes(), 10),
		})
	}
	q.GapsLong = len(q.GapRows) > collapseRows

	row("来源", Explain(sourceText, meta.Source)+"；成交全部为模拟账户成交")
	row("市场", meta.Market)
	row("标的", meta.Instrument)
	row("单位", "数量 "+base+"，金额 "+unit)
	row("周期", periodText(meta.BarMS)+"（bar_ms "+strconv.FormatInt(meta.BarMS, 10)+"）")
	row("可用时刻口径", Explain(timeModeText, meta.TimeMode))
	row("缺口策略", Explain(gapPolicyText, meta.GapPolicy))
	row("区间（UTC）", utcSecond(meta.FromMS)+" 至 "+utcSecond(meta.ToMS)+"（左闭右开）")
	row("槽位数", strconv.FormatInt((meta.ToMS-meta.FromMS)/domain.BarMs, 10))
	row("数据集根数", strconv.FormatInt(meta.RowCount, 10))
	row("已处理根数", strconv.FormatInt(int64(n), 10))
	if len(in.Gaps) == 0 {
		row("缺口", "无")
	} else {
		row("缺口", fmt.Sprintf("%d 段，共 %d 根", len(in.Gaps), q.GapTotal))
	}
	row("上游重复（已忽略）", strconv.FormatInt(meta.DuplicatesIgnored, 10))
	row("上游未确认（已跳过）", strconv.FormatInt(meta.UnconfirmedSkipped, 10))
	row("零成交量的根数", strconv.FormatInt(zeroVol, 10))
	row("bars_sha256", meta.BarsSHA256)
	if in.SignalsSHA == "" {
		row("signals_sha256", "无外部信号文件")
	} else {
		row("signals_sha256", in.SignalsSHA)
	}
	if in.ConfigSHA == "" {
		row("config_sha256", "无配置文件（默认配置）")
	} else {
		row("config_sha256", in.ConfigSHA)
	}
	row("策略或信号", strategyText(cfg))
	row("初始现金", cfg.InitialCash.String()+" "+unit)
	row("手续费", fmt.Sprintf("%d bp（%s）", cfg.FeeBPS, BasisPointsPercent(cfg.FeeBPS)))
	row("滑点", fmt.Sprintf("%d bp（%s）", cfg.SlippageBPS, BasisPointsPercent(cfg.SlippageBPS)))
	row("价格步进", cfg.PriceStep.String()+" "+unit)
	row("数量步进", cfg.QtyStep.String()+" "+base)
	row("最小下单量", cfg.MinOrder.String()+" "+base)
	row("最大仓位", cfg.MaxPosition.String()+" "+base)
	row("延迟", strconv.FormatInt(cfg.LatencyMS, 10)+" 毫秒")

	var sigCount [7]int64
	for _, s := range res.Signals {
		for i, r := range signalResults {
			if s.Result == r {
				sigCount[i]++
			}
		}
	}
	parts := make([]string, 0, len(signalResults))
	for i, r := range signalResults {
		parts = append(parts, fmt.Sprintf("%s %d", Explain(signalResultText, r), sigCount[i]))
	}
	row("信号结果计数", strings.Join(parts, "、"))

	var ordCount [4]int64
	for _, o := range res.Orders {
		for i, st := range orderStatuses {
			if o.Status == st {
				ordCount[i]++
			}
		}
	}
	parts = parts[:0]
	for i, st := range orderStatuses {
		parts = append(parts, fmt.Sprintf("%s %d", Explain(orderStatusText, st), ordCount[i]))
	}
	row("订单终态计数", strings.Join(parts, "、"))

	if sampled {
		row("图表", fmt.Sprintf("已抽样：显示 %d / 共 %d 根，桶宽 %d 根，明细见 CSV；价格图画收盘价折线。",
			kept, n, BucketWidth(n)))
	} else {
		row("图表", fmt.Sprintf("未抽样，全部 %d 根都画出；价格图画蜡烛。", n))
	}
	return q
}

// methodNotes 是固定的口径说明：成交价、手续费、成交与记账时刻、估值。
func methodNotes(cfg *engine.Config, base, unit string) []string {
	return []string{
		fmt.Sprintf("成交价：买入价＝开盘价上浮滑点 %s 后按价格步进 %s %s 向上取整，卖出价＝开盘价下调滑点后按价格步进向下取整；手续费＝名义成交额乘以手续费率 %s 后向上取到 8 位小数。",
			BasisPointsPercent(cfg.SlippageBPS), cfg.PriceStep, unit, BasisPointsPercent(cfg.FeeBPS)),
		fmt.Sprintf("时刻：信号在可用时刻进入待执行席位，在开盘时刻严格晚于「可用时刻加延迟 %d 毫秒」的第一根有正成交量的 K 线上以开盘价模拟成交；轮到某根而它的成交量为零时顺延，并计一次零量跳过。账本统计以确认时刻处理，图上的成交按模拟时刻落到对应开盘，悬浮信息同时给出记录时刻。",
			cfg.LatencyMS),
		"估值：净值＝现金加持仓乘以收盘价，不含平仓费用；回撤＝（峰值减净值）除以峰值，四舍五入到 8 位小数；峰值取净值与初始现金的滚动最大值，跨缺口不重置。",
		"数值：金额与比例都是 8 位定点数的账本值，图中显示的数值直接取账本字符串，不经浮点数；数量的单位是 " + base + "，金额的单位是 " + unit + "。",
		"席位：同一时间只有一个待执行的意向。新信号的目标与待执行意向相同记为未变化，不同记为已忽略（席位已被占用）。",
		"零量跳过：意向本该在某根开盘成交而那根成交量为零时顺延到之后第一根有成交量的 K 线，顺延的次数记为「零量跳过」。",
		"根数：槽位数是区间内的分钟数；数据集根数是 bars.csv 的行数；已处理根数是本次运行实际估值的 K 线根数，失败运行的账本截到出错之前时会少于数据集根数。",
	}
}
