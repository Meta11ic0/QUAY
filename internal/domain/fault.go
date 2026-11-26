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

// ExitCode 按 Kind 给出退出码。
func (f *Fault) ExitCode() int {
	if f.Kind == FaultUsage || f.Kind == FaultInput {
		return 2
	}
	return 4
}

// NewFault 构造 Fault，message 可带格式参数。
func NewFault(kind FaultKind, reason, location, format string, a ...any) *Fault {
	return &Fault{Kind: kind, Reason: reason, Location: location, Message: fmt.Sprintf(format, a...)}
}

// 对外原因码：写入 failure.json 的 reason 只能取这里的值。
// 清单即内部原因码常量本身，stderr 与 failure.json 出自同一个错误值，不会漂移。
const (
	// ReasonFixedPointOverflow 是账本金额超出 8 位定点范围。
	ReasonFixedPointOverflow = "fixed_point_overflow"
	// ReasonEngineInvariant 是其余引擎内部错误（不变量被破坏），调用点细节写在工作消息里。
	ReasonEngineInvariant = "engine_invariant"
)

var failureReasons = map[string]bool{
	ReasonFixedPointOverflow: true,
	ReasonEngineInvariant:    true,
}

// IsFailureReason 报告 code 是否在 failure.json 可用的封闭清单内。
func IsFailureReason(code string) bool { return failureReasons[code] }

// ExitCoder 由可判定退出码的错误实现。
type ExitCoder interface{ ExitCode() int }

// ExitCodeOf 收敛退出码判定：输入与用法错误为 2，其余一律为 4。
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
