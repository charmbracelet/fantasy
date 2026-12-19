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

// budgets are loaded section bytes allowed above the bare net/http
// baseline: measured size plus a few percent of headroom. Phase B gave
// all five api packages one client and adapter shape (Call.Header,
// Adapter.Error, stream-error request ids, keepalives, typed-nil-safe
// options), which grew every binary by 1-5 KiB: chatcompletions and the
// gateways most (+5), core and responses least (+1). Measured with
// go test ./internal/gates -run Size -v.
//
// Raised deliberately, for measured speed: the chatcompletions scanner's
// fully inlined peek (+3 KiB; Parse -12%, DecodeChunk -20%), the gateway
// reasoning-detail lexer (+1 KiB; hooked reasoning delta -24%), and the
// responses event scanner, fast.go (+25 KiB; stream decode 2x, TTFE
// -8 µs).
//
// fantasy.EncodeCache added 0.9-1.3 KiB to every api binary although none
// links the caching code itself: about 0.45 KiB of type data for the
// Request.EncodeCache field and its methods' names, and each encoder's
// hook (the acquire, a func-type compare, two branches).
//
// The SSE/JSON framing fixes (an own line reader in sse for CR endings,
// BOM and non-EOF errors, which core links, +2 KiB; content-type framing
// with a sniffed missing type, a quoting reply decoder and error-body
// detection in each client, +5-9 KiB; measured per binary below, parent
// to now, in KiB: messages 305 to 314, responses 342 to 349,
// generatecontent 341 to 349, converse 334 to 338, chatcompletions 328 to
// 334) raised every budget that no longer held, by the smallest 4 or 8
// KiB step over the new measurement.
//
// KindOf walks error chains itself, so a malformed chain cannot
// hang it; that costs core a little under 1 KiB, which every client
// links.
// ToolCall.ItemID and ResponseInfo.Extra added a string field and a
// map[string]jsontext.Value field to the core types every binary links,
// plus the bounded response-level capture in each api decoder. Measured
// after that change (darwin/arm64, section bytes): converse 349.96 KiB,
// generatecontent 360.81 KiB, responses 375.42 KiB, vertex-gemini
// 368.65 KiB, azure 347.01 KiB, openrouter 376.36 KiB, vercel 375.35 KiB,
// hyper 346.40 KiB; budgets for those that no longer held were raised to
// the next whole KiB over the measurement (sizeSlack is still 2 KiB).
var budgets = map[string]int64{
	"core":                  36 << 10,  // measured 35.17 KiB after ItemID/Extra
	"chatcompletions":       348 << 10, // measured 343 KiB with the server codec's repeated-member check; 5 KiB headroom
	"messages":              340 << 10, // measured 333 KiB with the reasoning hold, source union checks and repeated-member check
	"bedrock":               364 << 10, // messages + eventstream + adapter; measured 364.25 KiB with the OperationCanceledException classifier
	"bedrock-chat":          356 << 10, // chatcompletions + NewChatCompletions; measured 346 KiB on the CI macOS runner, with headroom
	"converse":              360 << 10, // converse + eventstream + bedrock.NewConverse; measured 350 KiB with the server codec helpers linked, with headroom
	"generatecontent":       372 << 10, // measured 362 KiB with the server codec helpers; 10 KiB of headroom
	"responses":             384 << 10, // measured 377 KiB with ItemID/Extra and the server codec helpers; headroom
	"vertex-gemini":         380 << 10, // generatecontent + adapter; measured 370 KiB with the server codec helpers, with headroom for the CI runner
	"vertex-anthropic":      348 << 10, // messages + adapter; measured 342 KiB, with headroom
	"azure":                 348 << 10, // chatcompletions + URL parsing; measured 347.01 KiB with Extra, raised from 344
	"openrouter":            386 << 10, // chatcompletions + gateway codec + options; measured 377 KiB, with headroom for the CI runner
	"vercel":                376 << 10, // as openrouter; measured 375.35 KiB with Extra, raised from 372
	"hyper":                 347 << 10, // chatcompletions + adapter + Prism; measured 346.40 KiB with Extra, raised from 344
	"server":                452 << 10, // chatcompletions + server codec; measured 444 KiB with the repeated-member check
	"serverresponses":       532 << 10, // responses + DecodeRequest + NewStreamEncoder + EncodeResponse/EncodeError; measured 522 KiB (145 over responses), with headroom
	"servergeneratecontent": 528 << 10, // generatecontent + DecodeRequest + NewStreamEncoder + EncodeResponse/EncodeError; measured 507 KiB on the CI runner (146 over generatecontent), with headroom
	"serverconverse":        528 << 10, // converse + eventstream writer + DecodeRequest + NewStreamEncoder + EncodeResponse/EncodeError; measured 518.43 KiB (168 over converse) with labelled StreamEvents and the part-lifecycle checks, with headroom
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

func TestBinarySize(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	skipUnlessMeasured(t)
	dir := t.TempDir()
	size := func(name string) int64 {
		out := filepath.Join(dir, name)
		goCmd(t, ".", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./testdata/size/"+name)
		return sectionBytes(t, out)
	}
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
// Measured 689 KiB over chatcompletions (1017 KiB over the bare net/http
// baseline against chatcompletions' 328; budgets 720 and 1060). Most of it is not object's own: decoding a reply
// into T with encoding/json/v2 links its reflective arshal machinery,
// about 540 KiB for any program that unmarshals into a struct (a bare
// json.Unmarshal into the same struct measures +540 KiB, and the
// agent's typed tools pay it too). Object itself, with the schema
// generator, jsonrepair, the partial-JSON closer and the validator, adds
// about 150 KiB on top (file size of otherwise identical programs). The
// limit leaves 4% headroom.
// valueBudget bounds GenerateValue alone: no Go type is decoded, so
// neither encoding/json/v2's reflective arshal nor the schema generator
// is linked. Measured 168 KiB over chatcompletions, against 689 for Generate[T]; before it
// stopped using json.Unmarshal and the schema generator it was about the same.
const valueBudget = 176 << 10

func TestObjectOverChatcompletions(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	skipUnlessMeasured(t)
	dir := t.TempDir()
	size := func(name string) int64 {
		out := filepath.Join(dir, name)
		goCmd(t, ".", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./testdata/size/"+name)
		return sectionBytes(t, out)
	}
	base, obj, cc := size("baseline"), size("object"), size("chatcompletions")
	over := obj - cc
	val := size("objectvalue") - cc
	t.Logf("object: baseline + %d KiB (budget 1060), %d KiB over chatcompletions (budget 720); GenerateValue only: %d KiB over (budget %d)", (obj-base)>>10, over>>10, val>>10, valueBudget>>10)
	if val > valueBudget {
		t.Errorf("GenerateValue adds %d KiB to chatcompletions, over the %d KiB budget: it must not link encoding/json/v2's reflection", val>>10, valueBudget>>10)
	}
	if obj-base > 1060<<10 {
		t.Errorf("object is %d KiB over the baseline, budget 1060 KiB", (obj-base)>>10)
	}
	if over > 720<<10 {
		t.Errorf("object adds %d KiB to chatcompletions, over the 720 KiB budget", over>>10)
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
