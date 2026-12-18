// Package gates holds CI checks that keep fantasy small: no third-party
// dependencies in the core module, no patterns that defeat dead-code
// elimination, and binary size budgets.
package gates

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const root = "../.."

func goCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, stderr.String())
	}
	return string(out)
}

func TestStdlibOnly(t *testing.T) {
	out := goCmd(t, root, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./...")
	for _, p := range strings.Fields(out) {
		if !strings.HasPrefix(p, "charm.land/fantasy/v2") {
			t.Errorf("core module depends on %s", p)
		}
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(mod, []byte("require")) {
		t.Errorf("core go.mod has requirements:\n%s", mod)
	}
}

// forbidden lists calls and imports that defeat the linker's dead-code
// elimination or run code at startup.
var forbidden = [...]string{"reflect.Value.Method", "MethodByName", "text/template", "html/template"}

func TestNoDeadCodeKillers(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") || hasGoMod(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.Name == "init" && d.Recv == nil {
					t.Errorf("%s: func init", fset.Position(d.Pos()))
				}
			case *ast.GenDecl:
				if d.Tok == token.VAR {
					checkVar(t, fset, d)
				}
			}
		}
		for _, imp := range f.Imports {
			for _, bad := range forbidden {
				if strings.Trim(imp.Path.Value, `"`) == bad {
					t.Errorf("%s: imports %s", fset.Position(imp.Pos()), bad)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "MethodByName" {
				t.Errorf("%s: MethodByName", fset.Position(sel.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// checkVar allows package-level vars initialized by errors.New, constant
// composite literals, type assertions to interfaces, and nothing else that
// calls a function.
func checkVar(t *testing.T, fset *token.FileSet, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		for _, v := range spec.(*ast.ValueSpec).Values {
			ast.Inspect(v, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "errors" && sel.Sel.Name == "New" {
						return false
					}
				}
				if _, ok := call.Fun.(*ast.ParenExpr); ok {
					return true // conversion like (*T)(nil)
				}
				t.Errorf("%s: package-level var calls a function", fset.Position(call.Pos()))
				return false
			})
		}
	}
}

func hasGoMod(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// budgets are bytes allowed above the bare net/http baseline. Stripped
// darwin/arm64 binaries grow in 16 KiB page steps, so each budget is the
// measured size rounded up to the next step.
var budgets = map[string]int64{
	"core":            32 << 10,  // measured 16 KiB
	"chatcompletions": 304 << 10, // measured 298 KiB
	"messages":        304 << 10, // measured 297 KiB
	"bedrock":         336 << 10, // messages + eventstream + adapter; measured 330 KiB
	"bedrock-chat":    320 << 10, // chatcompletions + NewChat (pulls the bedrock package); measured 314 KiB
}

func TestBinarySize(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	dir := t.TempDir()
	size := func(name string) int64 {
		out := filepath.Join(dir, name)
		goCmd(t, ".", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./testdata/size/"+name)
		fi, err := os.Stat(out)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	base := size("baseline")
	for name, budget := range budgets {
		got := size(name) - base
		t.Logf("%s: baseline + %d KiB (budget %d KiB)", name, got>>10, budget>>10)
		if got > budget {
			t.Errorf("%s is %d KiB over budget", name, (got-budget)>>10)
		}
	}
}
