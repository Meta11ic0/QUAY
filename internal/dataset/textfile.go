package dataset

import "fmt"

// strictLines 按严格文本规则把 CSV 的原始字节切成行：拒 BOM、CR 与空文件。
// 手动按 LF 切分而不用 encoding/csv：后者会吞 CRLF、剥离引号字段的引号，
// 与严格文本契约不符。出错时返回输入错误，Message 不含文件名，
// 由调用方按各自的模板加上文件名与行号。
func strictLines(raw []byte) ([]string, error) {
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return nil, inputErrorf("含 UTF-8 BOM")
	}
	for i, b := range raw {
		if b == '\r' {
			return nil, inputErrorf("第 %d 字节含 CR（须为 LF 行尾）", i+1)
		}
	}
	text := string(raw)
	// 去掉恰好一个末尾换行；其余空行由字段数检查拒绝。
	if text != "" && text[len(text)-1] == '\n' {
		text = text[:len(text)-1]
	}
	lines := splitLines(text)
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return nil, inputErrorf("文件为空")
	}
	return lines, nil
}

// headerMismatch 比较表头行与期望的字段名，返回不符的原因；相符时返回空串。
func headerMismatch(line string, want []string) string {
	got := splitFields(line)
	if len(got) != len(want) {
		return fmt.Sprintf("表头须为 %d 个字段，得到 %d", len(want), len(got))
	}
	for i, name := range want {
		if got[i] != name {
			return fmt.Sprintf("表头第 %d 列须为 %q，得到 %q", i+1, name, got[i])
		}
	}
	return ""
}
