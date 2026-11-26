package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JSONErrorKind 是严格 JSON 校验失败类别的封闭枚举。调用方按类别分支（例如把「值的中途结束」
// 与「不是 JSON」区分开），不去匹配消息文本。零值不是合法类别，每个构造点都必须赋值。
type JSONErrorKind int

const (
	// JSONInvalid 是语法错误：不是合法的 JSON。
	JSONInvalid JSONErrorKind = iota + 1
	// JSONEmpty 是内容为空。
	JSONEmpty
	// JSONTruncated 是输入在值的中途结束（文件被截断）。
	JSONTruncated
	// JSONTrailing 是值之后还有别的内容。
	JSONTrailing
	// JSONNotObject 是须为 JSON 对象而不是。
	JSONNotObject
	// JSONNull 是不允许的 null。
	JSONNull
	// JSONDuplicateKey 是同一对象里有重复的键。
	JSONDuplicateKey
	// JSONUnknownField 是不在接受范围内的字段。
	JSONUnknownField
	// JSONTooDeep 是嵌套超过 MaxJSONDepth 层。
	JSONTooDeep
)

// MaxJSONDepth 是允许的嵌套上限，按容器的层数计：顶层值的深度为 1，进入第 33 个容器就拒绝，
// 不等它里面的值。没有上限时，WalkStrict 的开销随深度的平方增长（每下一层都重新拼接路径）：
// 10 万层的数组（输入 100 KB）要 5.7 秒、累计分配约 9.9 GB，而超时预算管不到解析阶段。
const MaxJSONDepth = 32

// JSONError 是严格 JSON 校验的错误，Kind 是失败的类别，Path 为出错位置的点路径。
type JSONError struct {
	Kind    JSONErrorKind
	Path    string
	Message string
}

func (e *JSONError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// WalkStrict 校验 raw 恰为一个 JSON 值，且满足：
//   - 同一对象内无重复键（按解码后的键名比较，转义写法不同也算重复）；
//   - 任意位置不出现 null；
//   - 对象的每个键都被 accept 接受（按键名精确匹配，大小写不同即拒绝）；
//   - 值之后除空白外没有其他内容。
//
// accept 为 nil 时不检查键名。数组元素所在路径以 [] 结尾。
func WalkStrict(raw []byte, accept func(path, key string) bool) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return &JSONError{Kind: JSONEmpty, Message: "内容为空，不是合法的 JSON"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkValue(dec, "", 0, accept); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return &JSONError{Kind: JSONTrailing, Message: "尾随多余的 JSON 内容"}
	}
	return nil
}

// walkValue 校验一个值。depth 是它所在容器的层数：顶层值的 depth 为 0。
func walkValue(dec *json.Decoder, path string, depth int, accept func(path, key string) bool) error {
	tok, err := dec.Token()
	if err != nil {
		return syntaxErr(dec, path, err)
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			if depth+1 > MaxJSONDepth {
				return tooDeep(path)
			}
			return walkObject(dec, path, depth+1, accept)
		case '[':
			if depth+1 > MaxJSONDepth {
				return tooDeep(path)
			}
			for dec.More() {
				if err := walkValue(dec, path+"[]", depth+1, accept); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return syntaxErr(dec, path, err)
			}
			return nil
		}
		return &JSONError{Kind: JSONInvalid, Path: path, Message: "不是合法的 JSON"}
	case nil:
		return &JSONError{Kind: JSONNull, Path: path, Message: "不允许 null"}
	}
	return nil
}

func walkObject(dec *json.Decoder, path string, depth int, accept func(path, key string) bool) error {
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return syntaxErr(dec, path, err)
		}
		key, ok := tok.(string)
		if !ok {
			return &JSONError{Kind: JSONInvalid, Path: path, Message: "不是合法的 JSON"}
		}
		full := key
		if path != "" {
			full = path + "." + key
		}
		if seen[key] {
			return &JSONError{Kind: JSONDuplicateKey, Path: pathKey(path, key), Message: "重复的键"}
		}
		seen[key] = true
		if accept != nil && !accept(path, key) {
			return &JSONError{Kind: JSONUnknownField, Path: pathKey(path, key), Message: "未知字段 " + key}
		}
		if err := walkValue(dec, full, depth, accept); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return syntaxErr(dec, path, err)
	}
	return nil
}

// pathKey 拼出字段的点路径。键名截到 MaxFragmentBytes：键可以很长，而路径会原样写进 Location
// 与错误的 Path；判定重复键与未知字段仍用完整的键。
func pathKey(path, key string) string {
	if len(key) > MaxFragmentBytes {
		key = clipRunes(key, MaxFragmentBytes)
	}
	if path != "" {
		return path + "." + key
	}
	return key
}

func tooDeep(path string) error {
	return &JSONError{Kind: JSONTooDeep, Path: path, Message: fmt.Sprintf("嵌套超过 %d 层", MaxJSONDepth)}
}

// syntaxErr 报告 JSON 语法错误，并给出出错处的字节位置（从 1 计）。
func syntaxErr(dec *json.Decoder, path string, err error) error {
	var se *json.SyntaxError
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		// 输入在值的中途结束。完全没有内容的输入已在 WalkStrict 入口单独报出。
		return &JSONError{Kind: JSONTruncated, Path: path, Message: fmt.Sprintf("JSON 在第 %d 字节处意外结束（文件被截断）", dec.InputOffset())}
	case errors.As(err, &se):
		return &JSONError{Kind: JSONInvalid, Path: path, Message: fmt.Sprintf("第 %d 字节处不是合法的 JSON（%v）", se.Offset, err)}
	}
	return &JSONError{Kind: JSONInvalid, Path: path, Message: fmt.Sprintf("第 %d 字节处不是合法的 JSON（%v）", dec.InputOffset(), err)}
}

// Schema 按对象所在的点路径给出允许的键名（顶层路径为空串）。
// 未列出的路径不检查键名。
type Schema map[string][]string

// Accept 返回按路径分层检查键名的 accept 函数。
func (s Schema) Accept(path, key string) bool {
	keys, known := s[path]
	if !known {
		return true
	}
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// Fields 在 WalkStrict 之后把 JSON 对象拆成逐字段的原始字节。
func Fields(raw []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, &JSONError{Kind: JSONNotObject, Message: "须为 JSON 对象"}
	}
	if m == nil {
		return nil, &JSONError{Kind: JSONNotObject, Message: "须为 JSON 对象"}
	}
	return m, nil
}

// DecodeInt 解析必为 JSON 整数的字段；带小数或指数的数字、带引号的数字字符串、
// 其他类型均拒绝。
func DecodeInt(raw json.RawMessage) (int64, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text[0] == '"' {
		return 0, errors.New("须为整数")
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, errors.New("须为整数")
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, errors.New("须为整数")
	}
	return v, nil
}

// DecodeString 解析必为 JSON 字符串的字段。
func DecodeString(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", errors.New("须为字符串")
	}
	return s, nil
}

// Missing 返回 fields 中缺失的键，按 keys 的顺序。
func Missing(fields map[string]json.RawMessage, keys ...string) []string {
	var out []string
	for _, k := range keys {
		if _, ok := fields[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}
