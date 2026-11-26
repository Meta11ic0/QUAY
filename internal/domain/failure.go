package domain

import (
	"encoding/json"
	"fmt"
)

// FailureSchemaVersion 是 failure.json 的结构版本。
const FailureSchemaVersion = 1

// FailureDoc 是 failure.json，最小字段见设计书第 6 节。
type FailureDoc struct {
	SchemaVersion int    `json:"schema_version"`
	Command       string `json:"command"`
	Source        string `json:"source"`
	ExitCode      int    `json:"exit_code"`
	Location      string `json:"location"`
	Reason        string `json:"reason"`
	Message       string `json:"message"`
}

// FailureJSON 由结构化错误生成 failure.json。它只接受 *domain.Fault，
// 并校验原因码在封闭清单内：不在清单内时报错，不替换成别的码。
// stderr 与 failure.json 出自同一个错误值，不会漂移。
func FailureJSON(f *Fault, command, source string, exitCode int) ([]byte, error) {
	if f == nil {
		return nil, fmt.Errorf("没有可记录的错误")
	}
	if !IsFailureReason(f.Reason) {
		return nil, fmt.Errorf("原因码 %q 不在 failure.json 的封闭清单内", f.Reason)
	}
	// 出口级的兜底：只截断、不替换字符（既有消息都很短，截断不会触发）。
	return EncodeJSON(FailureDoc{
		SchemaVersion: FailureSchemaVersion,
		Command:       command,
		Source:        source,
		ExitCode:      exitCode,
		Location:      ClipText(f.Location, MaxFragmentBytes),
		Reason:        f.Reason,
		Message:       ClipText(f.Message, MaxMessageBytes),
	})
}

// EncodeJSON 用两空格缩进、LF 与末尾换行写出，与 dataset.json 的风格一致。
func EncodeJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
