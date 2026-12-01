package domain

import (
	"errors"
	"fmt"
)

// FaultKind 区分错误来源，决定 CLI 退出码与是否带 help 尾注。
type FaultKind int

const (
	// FaultUsage 是命令行用法错误，退出 2，输出时带 help 尾注。
	FaultUsage FaultKind = iota
	// FaultInput 是配置、本地输入或数据契约错误，退出 2。
	FaultInput
	// FaultUpstream 是上游没有给出合规的响应（网络、HTTP 状态、响应信封、分页协议），退出 3。
	FaultUpstream
	// FaultIO 是本地读写故障，退出 4。
	FaultIO
	// FaultInternal 是内部执行错误（如定点溢出），退出 4。
	FaultInternal
)

// Fault 是结构化错误，字段与 failure.json 对齐。
type Fault struct {
	Kind     FaultKind
	Reason   string // 简短机器可读码
	Location string // 出错时刻、文件名、行号或 JSON 路径
	Message  string // 人类可读说明
}

func (f *Fault) Error() string { return f.Message }

// ExitCode 按 Kind 给出退出码：用法与输入错误 2，上游错误 3，其余 4。
func (f *Fault) ExitCode() int {
	switch f.Kind {
	case FaultUsage, FaultInput:
		return 2
	case FaultUpstream:
		return 3
	}
	return 4
}

// NewFault 构造 Fault，message 可带格式参数。
func NewFault(kind FaultKind, reason, location, format string, a ...any) *Fault {
	return &Fault{Kind: kind, Reason: reason, Location: location, Message: fmt.Sprintf(format, a...)}
}

// 对外原因码：写入 failure.json 的 reason 只能取这里的值。
// 清单即原因码常量本身，stderr 与 failure.json 出自同一个错误值，不会漂移。
// 中文释义在 FailureReasonText，由用例守住「每个常量都有释义」。
const (
	// ReasonFixedPointOverflow 是账本金额超出 8 位定点范围。
	ReasonFixedPointOverflow = "fixed_point_overflow"
	// ReasonEngineInvariant 是其余引擎内部错误（不变量被破坏），调用点细节写在工作消息里。
	ReasonEngineInvariant = "engine_invariant"

	// 上游类，退出 3：没拿到合规的响应，或分页协议走不下去。
	// ReasonUpstreamNetwork 是没有拿到响应头就失败：DNS、连接、TLS 握手失败，连接被拒或复位，
	// 响应头被客户端拒绝或超过上限；证书校验失败也归此，但不重试。
	ReasonUpstreamNetwork = "upstream_network"
	// ReasonUpstreamTimeout 是每次尝试 10 秒的预算耗尽。
	ReasonUpstreamTimeout = "upstream_timeout"
	// ReasonUpstreamBodyTruncated 是正文不完整：传输层截断，或正文收齐但 JSON 在值的中途结束。
	ReasonUpstreamBodyTruncated = "upstream_body_truncated"
	// ReasonUpstreamRateLimited 是 HTTP 429 或业务码 50011 重试耗尽，或 Retry-After 超过 60 秒。
	ReasonUpstreamRateLimited = "upstream_rate_limited"
	// ReasonUpstreamHTTP 是其余 HTTP 状态：5xx 重试耗尽、3xx、其余 4xx、非 200 的 2xx。
	ReasonUpstreamHTTP = "upstream_http"
	// ReasonUpstreamBusiness 是 HTTP 200 而业务码不是 "0"。
	ReasonUpstreamBusiness = "upstream_business"
	// ReasonUpstreamBadResponse 是响应无法解析：不是 JSON、信封缺字段或类型不对、编码不是 identity、嵌套过深。
	ReasonUpstreamBadResponse = "upstream_bad_response"
	// ReasonUpstreamRowsOverLimit 是单页行数超过请求的 limit。
	ReasonUpstreamRowsOverLimit = "upstream_rows_over_limit"
	// ReasonUpstreamPageStalled 是分页游标不前进。
	ReasonUpstreamPageStalled = "upstream_page_stalled"
	// ReasonUpstreamEmptyPage 是上游返回空页，未能到达起始时刻。
	ReasonUpstreamEmptyPage = "upstream_empty_page"
	// ReasonUpstreamBodyTooLarge 是单个响应超过 8 MiB。
	ReasonUpstreamBodyTooLarge = "upstream_body_too_large"
	// ReasonUpstreamBudgetExceeded 是单次下载的预算用尽：正文累计超过 100 MiB，或已发出 200 次尝试。
	ReasonUpstreamBudgetExceeded = "upstream_budget_exceeded"

	// 数据类，退出 2：拿到了合规的响应，但内容不满足数据契约。
	// ReasonDataBadRow 是一行不符合契约：形状、时间戳、价格、成交量、确认标记的取值不合法。
	ReasonDataBadRow = "data_bad_row"
	// ReasonDataConflict 是同一根 K 线有两个不同的版本。
	ReasonDataConflict = "data_conflict"
	// ReasonDataGap 是区间内有缺根。
	ReasonDataGap = "data_gap"
	// ReasonDataWindow 是请求区间超过上游模拟时钟的范围。
	ReasonDataWindow = "data_window"

	// 本地类，退出 4。
	// ReasonOutWrite 是建输出目录之后的写入失败：建不了 raw/、写文件、存证、删文件。
	ReasonOutWrite        = "out_write"
	ReasonUserInterrupted = "user_interrupted"
)

// FailureReasonText 是封闭清单里每个原因码的中文释义；IsFailureReason 以它的键为准。
var FailureReasonText = map[string]string{
	ReasonUserInterrupted:        "用户中断",
	ReasonFixedPointOverflow:     "账本金额超出 8 位定点范围",
	ReasonEngineInvariant:        "引擎内部的不变量被破坏",
	ReasonUpstreamNetwork:        "上游网络错误（没有拿到响应头）",
	ReasonUpstreamTimeout:        "上游超时（每次尝试 10 秒的预算耗尽）",
	ReasonUpstreamBodyTruncated:  "上游正文不完整",
	ReasonUpstreamRateLimited:    "上游限流",
	ReasonUpstreamHTTP:           "上游返回了不可用的 HTTP 状态",
	ReasonUpstreamBusiness:       "上游返回业务错误",
	ReasonUpstreamBadResponse:    "上游响应无法解析",
	ReasonUpstreamRowsOverLimit:  "上游返回的条数超过请求的 limit",
	ReasonUpstreamPageStalled:    "上游分页游标不前进",
	ReasonUpstreamEmptyPage:      "上游返回空页，未能到达起始时刻",
	ReasonUpstreamBodyTooLarge:   "单个上游响应超过 8 MiB",
	ReasonUpstreamBudgetExceeded: "单次下载的预算用尽（累计字节数或请求次数）",
	ReasonDataBadRow:             "上游数据的一行不符合契约",
	ReasonDataConflict:           "同一根 K 线有两个不同的版本",
	ReasonDataGap:                "上游数据缺分钟",
	ReasonDataWindow:             "窗口超出模拟时钟",
	ReasonOutWrite:               "本地写入失败",
}

// IsFailureReason 报告 code 是否在 failure.json 可用的封闭清单内。
func IsFailureReason(code string) bool {
	_, ok := FailureReasonText[code]
	return ok
}

// ExitCoder 由可判定退出码的错误实现。
type ExitCoder interface{ ExitCode() int }

// ExitCodeOf 收敛退出码判定：实现了 ExitCoder 的错误用它的退出码，其余一律为 4。
func ExitCodeOf(err error) int {
	var c ExitCoder
	if errors.As(err, &c) {
		return c.ExitCode()
	}
	return 4
}

// IsUsage 报告 err 是否为用法错误。
func IsUsage(err error) bool {
	var f *Fault
	return errors.As(err, &f) && f.Kind == FaultUsage
}
