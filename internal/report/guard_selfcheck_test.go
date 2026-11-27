package report

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// 守卫的自检：每条禁令各有一条故意违反的源码片段。守卫只看内存里的 AST，
// 所以片段与真实文件走的是同一个检查函数——规则写错或被绕过时，这里会报出来，而不是静默放行。
func TestASTGuardSelfCheck(t *testing.T) {
	const clockImport = `import "example.com/quay/internal/clock"`
	cases := []struct {
		name string
		path string
		src  string
		want int // 期望的违规条数
	}{
		{"点导入后直接调用 Now", "internal/x/a.go", "package x\nimport . \"time\"\nfunc f() { _ = Now() }", 1},
		{"别名导入后调用 Sleep", "internal/x/a.go", "package x\nimport t \"time\"\nfunc f() { t.Sleep(1) }", 1},
		{"定时器族各算一条", "internal/x/a.go", "package x\nimport \"time\"\nfunc f() { time.After(1); time.AfterFunc(1, nil); time.NewTimer(1); time.NewTicker(1); time.Tick(1) }", 5},
		{"time.Local 是变量，按选择子整体匹配", "internal/x/a.go", "package x\nimport \"time\"\nfunc f() { _ = time.Local }", 1},
		{"time.Since 与 time.Until", "internal/x/a.go", "package x\nimport \"time\"\nfunc f(x time.Time) { _ = time.Since(x); _ = time.Until(x) }", 2},
		{"time.LoadLocation", "internal/x/a.go", "package x\nimport \"time\"\nfunc f() { _, _ = time.LoadLocation(\"UTC\") }", 1},
		{"os 的环境、目录与主机", "internal/x/a.go", "package x\nimport \"os\"\nfunc f() { _, _ = os.Getenv(\"A\"), os.LookupEnv(\"B\"); _ = os.Environ(); _ = os.Getwd(); _ = os.Hostname(); _ = os.UserHomeDir(); _ = os.Executable(); _ = os.ExpandEnv(\"$A\") }", 8},
		{"InsecureSkipVerify 作为复合字面量的键", "internal/x/a.go", "package x\nimport \"crypto/tls\"\nfunc f() { _ = tls.Config{InsecureSkipVerify: true} }", 1},
		{"InsecureSkipVerify 作为选择子", "internal/x/a.go", "package x\nfunc f(c *config) bool { return c.InsecureSkipVerify }", 1},
		{"clock.NewReal 在 cmd/quay 之外", "internal/x/a.go", "package x\n" + clockImport + "\nvar _ = clock.NewReal()", 1},
		{"别名导入 clock 后调用 NewReal", "internal/x/a.go", "package x\nimport k \"example.com/quay/internal/clock\"\nvar _ = k.NewReal()", 1},
		{"clock.NewReal 在 cmd/quay 之内", "cmd/quay/main.go", "package main\n" + clockImport + "\nvar _ = clock.NewReal()", 0},
		{"白名单文件里的 time.Now 与 time.Sleep", "internal/clock/real.go", "package clock\nimport \"time\"\nfunc f() { _ = time.Now(); time.Sleep(1) }", 0},
		{"白名单文件里的 time.Since 仍被禁", "internal/clock/real.go", "package clock\nimport \"time\"\nfunc f(x time.Time) { _ = time.Since(x) }", 1},
		{"白名单文件里的定时器仍被禁", "internal/clock/real.go", "package clock\nimport \"time\"\nfunc f() { time.After(1) }", 1},
		{"白名单文件里的 os.Getenv 仍被禁", "internal/clock/real.go", "package clock\nimport \"os\"\nfunc f() { _ = os.Getenv(\"A\") }", 1},
		{"白名单文件改名后不再豁免", "internal/clock/other.go", "package clock\nimport \"time\"\nfunc f() { _ = time.Now() }", 1},
		{"协议桩里的 time.After 放行（给挂起的请求兜底）", "internal/teststub/okx/okx.go", "package okx\nimport \"time\"\nfunc f(c <-chan struct{}) { select { case <-c: case <-time.After(3 * time.Second): } }", 0},
		{"协议桩里仍然不许读机器时间", "internal/teststub/okx/okx.go", "package okx\nimport \"time\"\nfunc f() { _ = time.Now() }", 1},
		{"协议桩里仍然不许 Sleep", "internal/teststub/okx/okx.go", "package okx\nimport \"time\"\nfunc f() { time.Sleep(1) }", 1},
		{"白名单文件里的浮点字面量仍被禁", "internal/clock/real.go", "package clock\nvar x = 1.5", 1},
		{"浮点字面量", "internal/x/a.go", "package x\nvar x = 1.5", 1},
		{"浮点类型各算一条", "internal/x/a.go", "package x\nfunc f() { var y float64; _ = y; var z float32; _ = z }", 2},
		{"合法文件：注入的时钟、time 的常量与解析、os.Args", "internal/x/a.go", "package x\nimport (\n\t\"os\"\n\t\"time\"\n\n\t\"example.com/quay/internal/clock\"\n)\nfunc f(c clock.Clock) { _ = c.Now(); _ = time.Second; _ = time.RFC3339; _ = os.Args; _, _ = time.Parse(time.RFC3339, \"x\") }", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			pf, err := parser.ParseFile(fset, c.path, c.src, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := checkFile(fset, c.path, pf)
			if len(got) != c.want {
				var msgs []string
				for _, v := range got {
					msgs = append(msgs, v.msg)
				}
				t.Errorf("应报 %d 条违规，得到 %d:\n%s", c.want, len(got), strings.Join(msgs, "\n"))
			}
		})
	}
}

// 依赖方向的自检：向下放行，向上、同层、未登记的包都拦下。
func TestDependencyDirectionSelfCheck(t *testing.T) {
	cases := []struct {
		from, to string
		ok       bool
	}{
		{"cmd/quay", "internal/report", true},
		{"cmd/quay", "internal/domain", true},
		{"internal/report", "internal/outdir", true},
		{"internal/report", "internal/engine", true},
		{"internal/dataset", "internal/outdir", true},
		{"internal/outdir", "internal/domain", true},
		{"internal/outdir", "internal/clock", true},
		{"internal/source/okx", "internal/dataset", true},
		{"internal/engine", "internal/engine", true},
		{"internal/clock", "internal/domain", false},
		{"internal/outdir", "internal/dataset", false},
		{"internal/dataset", "internal/strategy", false},
		{"internal/dataset", "internal/source/okx", false},
		{"internal/source/okx", "internal/report", false},
		{"internal/source/okx", "internal/engine", false},
		{"internal/engine", "internal/report", false},
		{"internal/domain", "internal/outdir", false},
		{"internal/report", "internal/anything", false},
		{"internal/nowhere", "internal/domain", false},
	}
	for _, c := range cases {
		reason := checkEdge(c.from, c.to)
		if (reason == "") != c.ok {
			t.Errorf("%s → %s：合规应为 %v，得到 %q", c.from, c.to, c.ok, reason)
		}
	}
}
