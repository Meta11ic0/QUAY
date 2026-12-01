package report

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 守卫一：非测试源码的全模块不变量。它们都会让输出不可重复、依赖机器，或者绕过注入：
//   - 不出现浮点字面量与浮点类型（本实现用大整数与有理数换算坐标，全模块为零浮点）；
//   - 不出现取机器时间、本地时区、工作目录、主机名、环境变量的调用，也不出现睡眠与定时器；
//     例外按「文件加选择子」豁免，只有两处：internal/clock/real.go 里的 time.Now、time.Sleep 与 time.NewTimer；
//     测试用的协议桩 internal/teststub/okx/okx.go 里的 time.After（给挂起的请求兜底，桩不是测试文件）；
//   - 不出现点导入（点导入后直接写 Now()，按导入路径匹配就拦不住）；
//   - 不出现 InsecureSkipVerify（选择子或复合字面量的键都算）；
//   - clock.NewReal 只允许在 cmd/quay/ 下的文件里引用。
//
// main.go 的 os.Args 不在禁止之列。
func TestASTGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "bin", "out", ".git", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 15 {
		t.Fatalf("只找到 %d 个非测试源文件，扫描范围不对", len(files))
	}
	sort.Strings(files)
	// 白名单文件必须存在，否则豁免就成了空话，而真实时钟也无处安放。
	seenWhitelist := false
	for _, f := range files {
		rel := relPath(root, f)
		_, whitelisted := timeWhitelist[rel]
		seenWhitelist = seenWhitelist || whitelisted
		pf := parseGo(t, f)
		for _, v := range checkFile(pf.fset, rel, pf.file) {
			t.Errorf("%s: %s", v.pos, v.msg)
		}
	}
	if !seenWhitelist {
		t.Errorf("白名单文件 %v 不存在", whitelistPaths(timeWhitelist))
	}
}

// 守卫二：依赖方向。内部导入只能从高层的包指向低层的包，不能向上，也不能同层。
// 这决定了谁能用谁：domain 与 clock 谁都不依赖；outdir 只依赖它们；dataset 与来源无关的小包在其上；
// 各行情源与策略只用下面三层；engine、report、cmd/quay 依次在上。
func TestDependencyDirection(t *testing.T) {
	root := filepath.Join("..", "..")
	edges := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "bin", "out", ".git", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := relPath(root, path)
		from := filepath.ToSlash(filepath.Dir(rel))
		for _, spec := range parseGo(t, path).file.Imports {
			ip, err := strconv.Unquote(spec.Path.Value)
			if err != nil || !strings.HasPrefix(ip, modulePath+"/") {
				continue
			}
			edges++
			if reason := checkEdge(from, strings.TrimPrefix(ip, modulePath+"/")); reason != "" {
				t.Errorf("%s: %s", rel, reason)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if edges < 16 {
		t.Errorf("内部导入边应不少于 16 条，只扫到 %d 条：扫描范围或依赖出了问题", edges)
	}
}

const modulePath = "example.com/quay"

// bannedSelectors 按导入路径列出全禁的选择子（按导入路径匹配，别名导入同样拦下）。
var bannedSelectors = map[string]map[string]bool{
	"time": setOf("Now", "Since", "Until", "Local", "LoadLocation", "Sleep", "After", "AfterFunc", "NewTimer", "NewTicker", "Tick"),
	"os":   setOf("Getwd", "Hostname", "Getenv", "LookupEnv", "ExpandEnv", "Environ", "UserHomeDir", "Executable"),
}

// timeWhitelist 是「文件加选择子」的豁免：只有这些文件里可以出现 time 包的这些选择子。
// 协议桩是测试设施，但它的文件名不是 _test.go，所以给挂起的请求兜底用的 time.After 要在这里放行；
// 它仍然不许读机器时间（time.Now、time.Since）。
var timeWhitelist = map[string]map[string]bool{
	"internal/clock/real.go":       setOf("Now", "Sleep", "NewTimer"),
	"internal/teststub/okx/okx.go": setOf("After"),
}

const (
	clockPkg       = modulePath + "/internal/clock"
	realClockCtor  = "NewReal"
	cmdQuayDir     = "cmd/quay/"
	insecureVerify = "InsecureSkipVerify"
)

// layers 是包的层级，数字越小越底层。
var layers = map[string]int{
	"internal/domain":        0,
	"internal/clock":         0,
	"internal/outdir":        1,
	"internal/dataset":       2,
	"internal/wire":          2,
	"internal/teststub/okx":  2,
	"internal/source/okx":    3,
	"internal/source/voyage": 3,
	"internal/strategy":      3,
	"internal/engine":        4,
	"internal/report":        5,
	"cmd/quay":               6,
}

type violation struct {
	pos token.Position
	msg string
}

// checkFile 对一个非测试源文件跑全部规则。它只看内存里的 AST，所以自检用例可以用源码片段调用同一个函数。
// path 是相对项目根的路径（斜杠分隔）。
func checkFile(fset *token.FileSet, path string, pf *ast.File) []violation {
	var out []violation
	add := func(n ast.Node, format string, a ...any) {
		out = append(out, violation{fset.Position(n.Pos()), fmt.Sprintf(format, a...)})
	}
	allowed, whitelisted := timeWhitelist[path]
	if !whitelisted {
		allowed = map[string]bool{}
	}
	imports := importPaths(pf)
	for _, spec := range pf.Imports {
		if spec.Name != nil && spec.Name.Name == "." {
			add(spec, "非测试代码禁止点导入")
		}
	}
	inCmdQuay := strings.HasPrefix(path, cmdQuayDir)
	ast.Inspect(pf, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.FLOAT {
				add(x, "非测试代码出现浮点字面量 %s", x.Value)
			}
		case *ast.Ident:
			if x.Name == "float32" || x.Name == "float64" {
				add(x, "非测试代码出现浮点类型 %s", x.Name)
			}
			if x.Name == insecureVerify {
				add(x, "非测试代码出现 %s", insecureVerify)
			}
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			if !ok {
				return true
			}
			ip, imported := imports[id.Name]
			if !imported {
				return true
			}
			switch {
			case ip == "time" && allowed[x.Sel.Name]:
			case bannedSelectors[ip][x.Sel.Name]:
				add(x, "非测试代码出现 %s.%s（导入路径 %s）", id.Name, x.Sel.Name, ip)
			case ip == clockPkg && x.Sel.Name == realClockCtor && !inCmdQuay:
				add(x, "真实时钟的构造函数只允许在 cmd/quay/ 的装配点引用（出现在 %s）", path)
			}
		}
		return true
	})
	return out
}

// checkEdge 判定一条内部导入边（from、to 都是相对模块根的包路径），合规时返回空串。
func checkEdge(from, to string) string {
	fl, fok := layers[from]
	tl, tok := layers[to]
	switch {
	case !fok:
		return "包 " + from + " 没有登记层级"
	case !tok:
		return "导入了没有登记层级的内部包 " + to
	case from == to:
		return ""
	case fl <= tl:
		return fmt.Sprintf("依赖方向不对：%s（第 %d 层）不得导入 %s（第 %d 层）", from, fl, to, tl)
	}
	return ""
}

type parsed struct {
	fset *token.FileSet
	file *ast.File
}

func parseGo(t *testing.T, path string) parsed {
	t.Helper()
	fset := token.NewFileSet()
	pf, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("解析 %s: %v", path, err)
	}
	return parsed{fset: fset, file: pf}
}

// relPath 把扫描到的路径化成相对项目根、斜杠分隔的形式。
func relPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

// importPaths 给出一个文件里「包的本地名字 → 导入路径」；匿名与点导入不列入（点导入另有规则）。
func importPaths(pf *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range pf.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if spec.Name != nil {
			if spec.Name.Name == "_" || spec.Name.Name == "." {
				continue
			}
			name = spec.Name.Name
		}
		out[name] = path
	}
	return out
}

func setOf(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// whitelistPaths 按字母序列出白名单的文件路径。
func whitelistPaths(m map[string]map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
