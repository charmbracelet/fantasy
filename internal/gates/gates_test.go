// Package gates holds CI checks that keep fantasy small: no third-party
// dependencies outside the optional integration packages, no patterns that
// defeat dead-code elimination, and binary size budgets.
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
	"slices"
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

// optional are the root module's optional integration packages: the only
// packages allowed to import third-party code. The value lists the module
// prefixes each may import directly. Every other package in the root
// module, tests included, is stdlib-only besides the module itself, and
// each optional package is linked only by a program that imports it, so
// the size gates and TestNoDeadCodeKillers see the core as stdlib-only
// still.
var optional = map[string][]string{
	"charm.land/fantasy/v2/adapters/bedrock/awsauth":   {"github.com/aws/aws-sdk-go-v2", "github.com/aws/smithy-go"},
	"charm.land/fantasy/v2/adapters/vertex/googleauth": {"golang.org/x/oauth2", "cloud.google.com/go/compute/metadata"},
	"charm.land/fantasy/v2/modelcatalog":               {"charm.land/catwalk/v3", "github.com/charmbracelet/x/etag"},
	"charm.land/fantasy/v2/transport/brotli":           {"github.com/molecule-man/go-brrr"},
}

// owner names the package a go list entry belongs to: an entry may be the
// plain package, its test variant ("pkg [pkg.test]"), its external test
// package ("pkg_test [pkg.test]") or the test binary ("pkg.test").
func owner(entry string) string {
	name, test, ok := strings.Cut(entry, " ")
	if ok {
		name = strings.TrimSuffix(strings.TrimPrefix(test, "["), "]") // "pkg.test"
	}
	name = strings.TrimSuffix(name, ".test")
	return strings.TrimSuffix(name, "_test") // an external test package
}

func TestStdlibOnly(t *testing.T) {
	var opts []string
	for p := range optional {
		opts = append(opts, p)
	}
	slices.Sort(opts)

	stdlib := map[string]bool{}
	for _, p := range strings.Fields(goCmd(t, root, "list", "std")) {
		stdlib[p] = true
	}
	const self = "charm.land/fantasy/v2"
	inModule := func(p string) bool {
		p = strings.TrimSuffix(p, "_test") // an external test package
		return p == self || strings.HasPrefix(p, self+"/")
	}

	// linked is every third-party package the optional packages and their
	// tests reach, with the modules that provide them.
	allowed, providers := map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(goCmd(t, root, append([]string{"list", "-deps", "-test", "-f", "{{if not .Standard}}{{.ImportPath}} {{.Module.Path}}{{end}}"}, opts...)...)) {
		f := strings.Fields(line)
		if len(f) == 2 && !strings.HasPrefix(f[0], "[") && !inModule(f[0]) {
			allowed[f[0]], providers[f[1]] = true, true
		}
	}

	// Direct imports are pinned to each optional package's listed module
	// prefixes; other packages may not import third-party code at all.
	direct := goCmd(t, root, append([]string{"list", "-test", "-f", "{{.ImportPath}} {{join .Imports \" \"}}"}, opts...)...)
	for line := range strings.Lines(direct) {
		entry, imports, _ := strings.Cut(strings.TrimSpace(line), " ")
		o := owner(entry)
		prefixes, ok := optional[o]
		if !ok {
			t.Errorf("%s: not an optional package", entry)
			continue
		}
		for _, imp := range strings.Fields(imports) {
			if strings.HasPrefix(imp, "[") { // the package's own test binary
				continue
			}
			if stdlib[imp] || inModule(imp) {
				continue
			}
			if !slices.ContainsFunc(prefixes, func(p string) bool { return imp == p || strings.HasPrefix(imp, p+"/") }) {
				t.Errorf("%s imports %s, not under %v", entry, imp, prefixes)
			}
		}
	}

	// Nothing else in the module may depend on a third-party package, even
	// through a test, and the optional packages may reach only the ones
	// their listed modules bring.
	out := goCmd(t, root, "list", "-test", "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...")
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		_, opt := optional[owner(f[0])]
		for _, dep := range f[1:] {
			if strings.HasPrefix(dep, "[") {
				continue // the package's own test binary, listed with -test
			}
			if stdlib[dep] || inModule(dep) {
				continue
			}
			if !opt {
				t.Errorf("%s depends on %s", f[0], dep)
			} else if !allowed[dep] {
				t.Errorf("%s depends on %s, which no optional package may import", f[0], dep)
			}
		}
	}

	// go.mod requires only those modules and what they reach in the module
	// graph, which includes platform-specific ones go list does not load here.
	graph := map[string][]string{}
	for line := range strings.Lines(goCmd(t, root, "mod", "graph")) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		a, _, _ := strings.Cut(f[0], "@")
		b, _, _ := strings.Cut(f[1], "@")
		graph[a] = append(graph[a], b)
	}
	linked := map[string]bool{}
	var visit func(string)
	visit = func(m string) {
		if linked[m] {
			return
		}
		linked[m] = true
		for _, dep := range graph[m] {
			visit(dep)
		}
	}
	for m := range providers {
		visit(m)
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(mod)) {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasPrefix(line, "\t") {
			continue // not a requirement
		}
		if !linked[f[0]] {
			t.Errorf("go.mod requires %s, which no optional package links", f[0])
		}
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
