package report

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
)

// reportTmpl 是嵌入二进制的模板文本。嵌入的是模板而不是渲染结果：报告在每次运行时由视图模型现算。
//
//go:embed report.tmpl
var reportTmpl string

// reportTemplate 在包初始化时解析一次。不用 FuncMap，模板里不做任何运算。
var reportTemplate = template.Must(template.New("report").Parse(reportTmpl))

// Render 用 html/template 渲染 report.html。视图模型里的字符串一律按所在上下文转义，
// 数据里的尖括号与引号不会变成标记；输出是 XHTML 良构的单文件，不含脚本与外部资源。
func Render(v View) ([]byte, error) {
	var buf bytes.Buffer
	if err := reportTemplate.Execute(&buf, v); err != nil {
		return nil, fmt.Errorf("渲染报告失败: %w", err)
	}
	return buf.Bytes(), nil
}
