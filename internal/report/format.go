package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

// 本文件是显示用的文本换算与枚举释义。全部由整数与字符串运算得到，不经浮点数。

func utcSecond(ms int64) string {
	t := time.UnixMilli(ms).UTC()
	if ms%1000 != 0 {
		return t.Format("2006-01-02T15:04:05.000Z")
	}
	return t.Format("2006-01-02T15:04:05Z")
}

func displayUnits(meta dataset.Metadata) (base, quote string) {
	if meta.Source == dataset.SourceVoyageREST {
		return "股", "模拟币"
	}
	return meta.BaseUnit, meta.QuoteUnit
}

// axisLabel 是横轴刻度的短标签：窗口不超过一天时只写时分，否则带月日。
func axisLabel(ms int64, withDate bool) string {
	t := time.UnixMilli(ms).UTC()
	if withDate {
		return t.Format("01-02 15:04")
	}
	return t.Format("15:04")
}

// Decimals 把定点值写成 d 位小数（1 至 8 位）：整数部分按 10 的 8 次方取，小数部分截到 d 位。
func Decimals(v domain.Fixed, d int) string {
	units := int64(v)
	sign := ""
	if units < 0 {
		sign, units = "-", -units
	}
	return fmt.Sprintf("%s%d.%0*d", sign, units/100_000_000, d, units%100_000_000/pow10[8-d])
}

// Percent 把比例写成百分比：小数点右移两位，6 位小数恰好无误差。0.00540100 得 0.540100%。
func Percent(r domain.Fixed) string {
	units := int64(r)
	sign := ""
	if units < 0 {
		sign, units = "-", -units
	}
	return fmt.Sprintf("%s%d.%06d%%", sign, units/1_000_000, units%1_000_000)
}

// BasisPointsPercent 把基点写成百分比：100 bp 得 1%，5 bp 得 0.05%。
func BasisPointsPercent(bps int64) string {
	whole, frac := bps/100, bps%100
	switch {
	case frac == 0:
		return fmt.Sprintf("%d%%", whole)
	case frac%10 == 0:
		return fmt.Sprintf("%d.%d%%", whole, frac/10)
	}
	return fmt.Sprintf("%d.%02d%%", whole, frac)
}

// 枚举的中文释义。原始码附在括号里，报告的读者不必去查设计书。
// internal/domain 每加一个枚举值，TestEveryEnumIsExplained 都会要求这里补上释义。
var (
	signalResultText = map[string]string{
		domain.ResultAccepted:      "已接受",
		domain.ResultUnchanged:     "未变化",
		domain.ResultDuplicate:     "重复",
		domain.ResultRejected:      "已拒绝",
		domain.ResultIgnored:       "已忽略",
		domain.ResultOutsideWindow: "区间外",
		domain.ResultGapSkipped:    "缺口跳过",
	}
	signalReasonText = map[string]string{
		domain.ReasonTargetEqualsPending:  "与待执行意向相同",
		domain.ReasonTargetEqualsPosition: "与当前仓位相同",
		domain.ReasonPendingLocked:        "席位已被占用",
		domain.ReasonTargetNegative:       "目标为负",
		domain.ReasonTargetLimit:          "超过仓位上限",
		domain.ReasonQtyStep:              "不合数量步进",
	}
	orderStatusText = map[string]string{
		domain.OrderFilled:    "已成交",
		domain.OrderRejected:  "已拒绝",
		domain.OrderCancelled: "已取消",
		domain.OrderExpired:   "已过期",
	}
	orderReasonText = map[string]string{
		domain.ReasonBelowMinOrder:        "低于最小下单量",
		domain.ReasonInsufficientPosition: "持仓不足",
		domain.ReasonPriceZero:            "成交价为零",
		domain.ReasonNotionalZero:         "名义额为零",
		domain.ReasonInsufficientCash:     "现金不足",
		domain.ReasonNegativeNetProceeds:  "净收入为负",
		domain.ReasonGapCancelled:         "因缺口取消",
		domain.ReasonSessionInterrupted:   "因会话中断取消",
		domain.ReasonExpiredEnd:           "期末未成交",
	}
	sideText = map[string]string{
		domain.SideBuy:  "买入",
		domain.SideSell: "卖出",
	}
	// 来源、可用时刻口径与缺口策略是 dataset 包的枚举，报告里同样配释义。
	sourceText = map[string]string{
		dataset.SourceFixture:    "内置黄金样本",
		dataset.SourceOKXRest:    "OKX 历史 K 线",
		dataset.SourceOKXPaper:   "OKX 在线模拟盘行情",
		dataset.SourceVoyageREST: "VoyageFeed 模拟标的行情",
	}
	timeModeText = map[string]string{
		dataset.TimeModeHistorical: "收盘即可用",
		dataset.TimeModeRecorded:   "按收到时刻",
	}
	gapPolicyText = map[string]string{
		"dense":  "不允许缺根",
		"sparse": "允许缺根",
	}
	statusText = map[string]string{
		StatusCompleted:   "正常结束",
		StatusFailed:      "失败",
		StatusInterrupted: "中断",
	}
)

// Explain 返回「中文释义（原始码）」；没有释义时只返回原始码，不让报告出现空白。
func Explain(texts map[string]string, code string) string {
	if code == "" {
		return ""
	}
	if text, ok := texts[code]; ok {
		return text + "（" + code + "）"
	}
	return code
}

// describeParams 把策略的规范化参数写成「键=值，键=值」，键序保持参数对象里的顺序。
// 参数对象是扁平的，值只有字符串与数字两种。
func describeParams(raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parts []string
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return string(raw)
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			break
		}
		key, _ := keyTok.(string)
		valTok, err := dec.Token()
		if err != nil {
			break
		}
		switch v := valTok.(type) {
		case string:
			parts = append(parts, key+"="+v)
		case json.Number:
			parts = append(parts, key+"="+v.String())
		default:
			parts = append(parts, key+"=?")
		}
	}
	return strings.Join(parts, "，")
}
