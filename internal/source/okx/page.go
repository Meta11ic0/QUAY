package okx

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

// Page 是一页通过了全部校验的响应。
type Page struct {
	// Rows 是页内全部行（含窗口外与未确认的），顺序与响应一致；每行的 Attempt 是这次尝试的序号。
	Rows []dataset.Row
	// MinTS 是页内全部行的最小开盘毫秒；空页为 0。
	MinTS int64
}

// rowColumns 是每行必须恰有的字段数，columnNames 是各列的名字，与设计书 7.1 的九个字段一一对应。
const rowColumns = 9

var columnNames = [rowColumns]string{"ts", "o", "h", "l", "c", "vol", "volCcy", "volCcyQuote", "confirm"}

// 类别标签，写在消息的最前面。fmt verb 之外的文字都是固定的，不取自上游。
const (
	catNetwork       = "上游网络错误"
	catTimeout       = "上游超时"
	catTruncated     = "上游正文不完整"
	catRateLimited   = "上游限流"
	catBusiness      = "OKX 返回业务错误"
	catBadResponse   = "上游响应无法解析"
	catRowsOverLimit = "上游返回条数超限"
	catStalled       = "上游分页停滞"
	catEmptyPage     = "上游返回空页"
	catTooLarge      = "上游单响应超限"
	catBudget        = "上游分页超出上限"
	catBadRow        = "上游数据不符合契约"
	catConflict      = "上游数据冲突"
)

// parsePage 解析并校验一页 HTTP 200 的正文：JSON 完整解码 → 信封 → 行数 → 非空 → 逐行校验。
// 信封的问题归上游（退出 3），行的问题归数据（退出 2，data_bad_row，位置是 request n row k，k 从 1 起）。
// 返回的草稿只填了类别、原因码、位置与「出了什么错」；请求区间、重试说明与证据指向由下载循环补上。
// 空页与游标停滞不在这里判：它们要看进度，由下载循环判。
func parsePage(body []byte, attempt, pageLimit int) (*Page, *faultDraft) {
	if err := domain.WalkStrict(body, nil); err != nil {
		je, ok := err.(*domain.JSONError)
		if !ok {
			return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（内部错误: %v）", err)
		}
		if je.Kind == domain.JSONTruncated {
			return nil, draftUpstream(domain.ReasonUpstreamBodyTruncated,
				"的正文已收齐（%d 字节），但 JSON 在值的中途结束", len(body))
		}
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（%s）", envelopeReason(je, body))
	}
	fields, err := domain.Fields(body)
	if err != nil {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（顶层不是对象）")
	}
	codeRaw, ok := fields["code"]
	if !ok {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（缺少 code）")
	}
	code, err := domain.DecodeString(codeRaw)
	if err != nil {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（code 不是字符串）")
	}
	// code 先于 data 判断：错误响应里 data 的任意形态不该把业务错误掩盖成解析错误。
	if code != "0" {
		msg := ""
		if raw, ok := fields["msg"]; ok {
			msg, _ = domain.DecodeString(raw)
		}
		// 业务码与消息是要回显的上游片段，放在 fragment 里，定案时排在最后。
		fragment := "code=" + echoShort(code)
		if msg != "" || fields["msg"] != nil {
			fragment += " msg=" + strconv.Quote(domain.CleanText(msg, domain.MaxFragmentBytes))
		}
		if code == "50011" {
			return nil, &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamRateLimited, category: catRateLimited,
				detail: "返回限流业务码", fragment: fragment}
		}
		return nil, &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamBusiness, category: catBusiness,
			detail: `返回的业务码不是 "0"`, fragment: fragment}
	}
	dataRaw, ok := fields["data"]
	if !ok {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（缺少 data）")
	}
	if len(dataRaw) == 0 || dataRaw[0] != '[' {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（data 不是数组）")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(dataRaw, &rows); err != nil {
		return nil, draftUpstream(domain.ReasonUpstreamBadResponse, "的正文不是合法的响应信封（data 不是数组）")
	}
	if len(rows) > pageLimit {
		return nil, &faultDraft{kind: domain.FaultUpstream, reason: domain.ReasonUpstreamRowsOverLimit, category: catRowsOverLimit,
			detail: fmt.Sprintf("返回 %d 行，超过请求的 limit=%d", len(rows), pageLimit)}
	}
	page := &Page{Rows: make([]dataset.Row, 0, len(rows))}
	for k, raw := range rows {
		row, bad := parseRow(raw, attempt)
		if bad != nil {
			bad.location = fmt.Sprintf("request %d row %d", attempt, k+1)
			bad.detail = fmt.Sprintf("data 数组第 %d 项%s", k+1, bad.detail)
			return nil, bad
		}
		page.Rows = append(page.Rows, row)
		if k == 0 || row.OpenMS < page.MinTS {
			page.MinTS = row.OpenMS
		}
	}
	return page, nil
}

// parseRow 解析并校验一行九个字符串。不合法时返回数据契约错误的草稿（位置与「第几项」由调用方补）。
func parseRow(raw json.RawMessage, attempt int) (dataset.Row, *faultDraft) {
	// bad 生成行错误的草稿：detail 以「的」或「不合法」开头，接在「data 数组第 k 项」之后；fragment 是要回显的原值。
	bad := func(format string, a ...any) *faultDraft {
		return &faultDraft{kind: domain.FaultInput, reason: domain.ReasonDataBadRow, category: catBadRow, detail: fmt.Sprintf(format, a...)}
	}
	withValue := func(d *faultDraft, name, value string) *faultDraft {
		d.fragment = name + " 原值 " + echoShort(value)
		return d
	}
	var cols []json.RawMessage
	if err := json.Unmarshal(raw, &cols); err != nil {
		return dataset.Row{}, bad("不是数组")
	}
	if len(cols) != rowColumns {
		return dataset.Row{}, bad("应为 9 个字符串，实际是 %d 个元素", len(cols))
	}
	s := make([]string, rowColumns)
	for i, c := range cols {
		if len(c) == 0 || c[0] != '"' {
			return dataset.Row{}, bad("的第 %d 列不是字符串", i+1)
		}
		var err error
		if s[i], err = domain.DecodeString(c); err != nil {
			return dataset.Row{}, bad("的第 %d 列不是字符串", i+1)
		}
	}
	ms, err := domain.ParseMS("ts", s[0])
	if err != nil || ms%domain.BarMs != 0 {
		return dataset.Row{}, withValue(bad("的 ts 不是对齐分钟的毫秒时间戳"), "ts", s[0])
	}
	row := dataset.Row{OpenMS: ms, Confirmed: s[8] == "1", Attempt: attempt}
	if s[8] != "0" && s[8] != "1" {
		return dataset.Row{}, withValue(bad(`的 confirm 不是 "0" 或 "1"`), "confirm", s[8])
	}
	num := func(i int) (domain.Fixed, *faultDraft) {
		v, err := domain.ParseFixed(s[i])
		if err != nil {
			return 0, withValue(bad("的第 %d 列 %s 不是有效的十进制数（最多 8 位小数）", i+1, columnNames[i]), columnNames[i], s[i])
		}
		return v, nil
	}
	// 开高低收与成交量：先保证都是合法的定点数，再用 K 线的校验查正负与高低关系。
	for i := 1; i <= 5; i++ {
		v, d := num(i)
		if d != nil {
			return dataset.Row{}, d
		}
		switch i {
		case 1:
			row.Open = v
		case 2:
			row.High = v
		case 3:
			row.Low = v
		case 4:
			row.Close = v
		case 5:
			row.Volume = v
		}
	}
	c := domain.Candle{OpenTimeMS: ms, CloseTimeMS: ms + domain.BarMs, AvailableAtMS: ms + domain.BarMs,
		Open: row.Open, High: row.High, Low: row.Low, Close: row.Close, Volume: row.Volume}
	if err := c.Validate(); err != nil {
		return dataset.Row{}, bad("不合法: %s", err.Error())
	}
	return row, nil
}

// envelopeReason 把严格 JSON 校验的类别写成消息里的「具体原因」。
func envelopeReason(je *domain.JSONError, body []byte) string {
	switch je.Kind {
	case domain.JSONEmpty:
		return "正文为空或只有空白，不是 JSON"
	case domain.JSONInvalid:
		if len(body) >= 3 && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
			return "带 BOM"
		}
		return "不是 JSON"
	case domain.JSONTrailing:
		return "JSON 之后还有内容"
	case domain.JSONNotObject:
		return "顶层不是对象"
	case domain.JSONNull:
		return "出现 null"
	case domain.JSONDuplicateKey:
		return "重复的键 " + echoShort(lastKey(je.Path))
	case domain.JSONTooDeep:
		return "嵌套超过 32 层"
	}
	return "不是合法的 JSON"
}

// lastKey 取点路径的最后一段：重复的键所在的字段名。
func lastKey(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// echoShort 回显一小段上游文本：已知的键名写固定字面量，其余净化后截到 32 字节并用 %q 引用。
func echoShort(s string) string {
	switch s {
	case "code", "data", "msg":
		return strconv.Quote(s)
	}
	return strconv.Quote(domain.CleanText(s, domain.MaxShortEchoBytes))
}

// draftUpstream 造一个信封层的草稿。类别随原因码：JSON 在值的中途结束与传输层截断同一个原因码，也同一个类别。
func draftUpstream(reason, detail string, a ...any) *faultDraft {
	category := catBadResponse
	if reason == domain.ReasonUpstreamBodyTruncated {
		category = catTruncated
	}
	return &faultDraft{kind: domain.FaultUpstream, reason: reason, category: category, detail: fmt.Sprintf(detail, a...)}
}
