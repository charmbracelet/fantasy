// Package gates holds CI checks that keep fantasy small: no third-party
// dependencies in the core module, no patterns that defeat dead-code
// elimination, and binary size budgets.
package gates

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
var forbidden = [...]string{"MethodByName", "text/template", "html/template"}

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

// budgets are loaded section bytes allowed above the bare net/http
// baseline, measured on darwin/arm64 with go test ./internal/gates -run
// Size -v: each entry's measurement plus headroom for the CI runner. Raise
// one only for growth that buys measured speed or a fix, and re-measure.
var budgets = map[string]int64{
	"core":                  36 << 10,  // 35.30 KiB
	"chatcompletions":       356 << 10, // 349 KiB
	"messages":              340 << 10, // 333.13 KiB
	"bedrock":               376 << 10, // 370 KiB
	"bedrock-chat":          356 << 10, // 346.08 KiB
	"converse":              370 << 10, // 363 KiB
	"generatecontent":       372 << 10, // 362.93 KiB
	"responses":             390 << 10, // 383 KiB
	"vertex-gemini":         380 << 10, // 370.77 KiB
	"vertex-anthropic":      356 << 10, // 348 KiB
	"azure":                 360 << 10, // 353 KiB
	"openrouter":            386 << 10, // 377.42 KiB
	"vercel":                388 << 10, // 382 KiB
	"hyper":                 358 << 10, // 352 KiB
	"server":                462 << 10, // 455 KiB
	"servermessages":        480 << 10, // 472 KiB
	"serverresponses":       536 << 10, // 534 KiB, re-measured after servercodec.NewFlusher's Unwrap probing
	"servergeneratecontent": 528 << 10, // 516.64 KiB
	"serverconverse":        536 << 10, // 530 KiB
}

// skipUnlessMeasured guards the size gates. Their budgets are loaded
// section bytes measured on darwin/arm64; other platforms build bigger or
// smaller binaries (linux/amd64 about 20 KiB bigger), so the gates run only
// where the numbers were taken. CI has a darwin/arm64 runner for them.
func skipUnlessMeasured(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skipf("size budgets are measured on darwin/arm64, not %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

// newSizer builds the testdata/size programs one at a time and returns
// their loaded section bytes.
func newSizer(t *testing.T) func(name string) int64 {
	t.Helper()
	dir := t.TempDir()
	return func(name string) int64 {
		out := filepath.Join(dir, name)
		goCmd(t, ".", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./testdata/size/"+name)
		return sectionBytes(t, out)
	}
}

func TestBinarySize(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	skipUnlessMeasured(t)
	size := newSizer(t)
	base := size("baseline")
	for name, budget := range budgets {
		got := size(name) - base
		t.Logf("%s: baseline + %d KiB (budget %d KiB)", name, got>>10, budget>>10)
		if got > budget+sizeSlack {
			t.Errorf("%s is %d KiB over budget", name, (got-budget)>>10)
		}
	}
}

// sizeSlack is the build-to-build variation in section bytes between
// machines and Go patch releases (one to two KiB). A budget is a bound on
// growth, not a byte count, so the gate trips only past it.
const sizeSlack = 2 << 10

// TestObjectOverChatcompletions bounds what package object adds to a
// program that already talks to a model: the same chat-completions
// client, plus Call and Generate[T] for a two-field struct, ModeAuto.
// Most of it is not object's own: decoding a reply into T with
// encoding/json/v2 links its reflective arshal machinery, about 540 KiB
// for any program that unmarshals into a struct (the agent's typed tools
// pay it too). Object itself, with the schema generator, jsonrepair, the
// partial-JSON closer and the validator, adds about 150 KiB on top.
// valueBudget bounds GenerateValue alone: no Go type is decoded, so
// neither encoding/json/v2's reflective arshal nor the schema generator
// is linked.
const (
	objectBudget   = 1060 << 10 // object over the bare net/http baseline
	objectOverChat = 720 << 10  // object over chatcompletions
	valueBudget    = 176 << 10  // GenerateValue alone over chatcompletions; measured 168 KiB
)

func TestObjectOverChatcompletions(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	skipUnlessMeasured(t)
	size := newSizer(t)
	base, obj, cc := size("baseline"), size("object"), size("chatcompletions")
	over := obj - cc
	val := size("objectvalue") - cc
	t.Logf("object: baseline + %d KiB (budget %d), %d KiB over chatcompletions (budget %d); GenerateValue only: %d KiB over (budget %d)", (obj-base)>>10, objectBudget>>10, over>>10, objectOverChat>>10, val>>10, valueBudget>>10)
	if val > valueBudget {
		t.Errorf("GenerateValue adds %d KiB to chatcompletions, over the %d KiB budget: it must not link encoding/json/v2's reflection", val>>10, valueBudget>>10)
	}
	if obj-base > objectBudget {
		t.Errorf("object is %d KiB over the baseline, budget %d KiB", (obj-base)>>10, objectBudget>>10)
	}
	if over > objectOverChat {
		t.Errorf("object adds %d KiB to chatcompletions, over the %d KiB budget", over>>10, objectOverChat>>10)
	}
}

// sectionBytes sums the loaded sections of a binary. File size moves in
// whole pages, which hides small changes and turns tiny ones into jumps.
func sectionBytes(t *testing.T, path string) int64 {
	t.Helper()
	if f, err := macho.Open(path); err == nil {
		defer f.Close()
		var n int64
		for _, s := range f.Sections {
			if s.Flags&0xff != 0x1 { // skip S_ZEROFILL (bss)
				n += int64(s.Size)
			}
		}
		return n
	}
	f, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var n int64
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC != 0 && s.Type != elf.SHT_NOBITS {
			n += int64(s.Size)
		}
	}
	return n
}
