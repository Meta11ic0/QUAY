package report

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// AST 守卫：非测试代码里不出现浮点（共识允许浮点只出现在坐标换算所在的文件，
// 本实现用大整数与有理数换算坐标，全模块为零浮点），也不出现取机器时间、
// 本地时区、工作目录、主机名与环境变量的调用。它们都会让输出不可重复或依赖机器。
// main.go 的 os.Args 不在禁止之列。
func TestASTGuard(t *testing.T) {
	var files []string
	root := filepath.Join("..", "..")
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
	// time.Local 是变量而不是调用，所以按选择器表达式整体匹配。
	// 按导入路径匹配，而不是按包的本地名字：别名导入（如 import t "time" 后调用 t.Now）同样拦下。
	banned := regexp.MustCompile(`^(time\.(Now|Since|Until|Local|LoadLocation)|os\.(Getwd|Hostname|Getenv|LookupEnv|ExpandEnv|Environ|UserHomeDir|Executable))$`)
	importsOf := map[*ast.File]map[string]string{}
	for _, f := range files {
		fset := token.NewFileSet()
		pf, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("解析 %s: %v", f, err)
		}
		importsOf[pf] = importPaths(pf)
		ast.Inspect(pf, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.FLOAT {
					t.Errorf("%s: 非测试代码出现浮点字面量 %s", fset.Position(x.Pos()), x.Value)
				}
			case *ast.Ident:
				if x.Name == "float32" || x.Name == "float64" {
					t.Errorf("%s: 非测试代码出现浮点类型 %s", fset.Position(x.Pos()), x.Name)
				}
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok {
					if path, ok := importsOf[pf][id.Name]; ok && banned.MatchString(path+"."+x.Sel.Name) {
						t.Errorf("%s: 非测试代码出现 %s.%s（导入路径 %s）", fset.Position(x.Pos()), id.Name, x.Sel.Name, path)
					}
				}
			}
			return true
		})
	}
}

// importPaths 给出一个文件里「包的本地名字 → 导入路径」；匿名与点导入不列入。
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
