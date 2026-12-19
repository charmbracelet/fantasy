package modelcatalog

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// goList runs go list in dir; ok is false when it could not run, which
// happens for a module consumed from the module cache before its go.sum
// carries every dependency.
func goList(t *testing.T, dir string, args ...string) (pkgs []string, ok bool) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return strings.Fields(string(out)), true
}

// inRepo reports whether this module sits inside the fantasy repository.
// From the module cache there is no parent module to inspect.
func inRepo() bool {
	_, err := os.Stat("../go.mod")
	return err == nil
}

// TestCoreIsCatwalkFree: nothing in the v2 core module, tests included,
// depends on catwalk or on this package, so a v2 program that never reads a
// catalog links neither catwalk nor its etag requirement, and the core
// bytes stay what the size gates measure.
func TestCoreIsCatwalkFree(t *testing.T) {
	if !inRepo() {
		t.Skip("not inside the fantasy repository: the core module is not present to inspect")
	}
	const catwalkPath, self = "charm.land/catwalk/v3", "charm.land/fantasy/v2/modelcatalog"
	bad := func(p string) bool {
		return p == catwalkPath || strings.HasPrefix(p, catwalkPath+"/") || p == self
	}
	for _, flags := range [][]string{{"-deps"}, {"-deps", "-test"}} {
		pkgs, ok := goList(t, "..", append(flags, "-f", "{{.ImportPath}}", "./...")...)
		if !ok {
			// inRepo() already proved the parent module is here, so a
			// failure is a real problem and not a cache artifact.
			t.Fatalf("go list on the core module failed inside the repository")
		}
		for _, p := range pkgs {
			p, _, _ = strings.Cut(p, " ") // "pkg [pkg.test]"
			if bad(p) {
				t.Errorf("v2 core depends on %s", p)
			}
		}
	}
	// A plain messages client program is the smallest caller a catalog
	// user grows out of; it must stay catwalk-free too.
	plain, ok := goList(t, "..", "-deps", "-f", "{{.ImportPath}}", "./internal/gates/testdata/size/messages")
	if !ok {
		t.Fatalf("go list on the plain client program failed inside the repository")
	}
	for _, p := range plain {
		if bad(p) {
			t.Errorf("plain messages client depends on %s", p)
		}
	}
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mod), "require") || strings.Contains(string(mod), "catwalk") {
		t.Errorf("core go.mod: %s", mod)
	}

	// Control: this module does see both, so the checks above are not
	// passing because go list failed to look.
	var catwalkSeen, v2Seen bool
	pkgs, ok := goList(t, ".", "-deps", "-f", "{{.ImportPath}}", ".")
	if !ok {
		t.Skip("go list failed, as it does before this module's go.sum is complete")
	}
	for _, p := range pkgs {
		catwalkSeen = catwalkSeen || p == catwalkPath+"/pkg/catwalk"
		v2Seen = v2Seen || p == "charm.land/fantasy/v2"
	}
	if !catwalkSeen || !v2Seen {
		t.Errorf("modelcatalog imports catwalk: %v, v2: %v", catwalkSeen, v2Seen)
	}
}

// TestNoBrotliDependency: brotli and its dictionary compressor are the
// caller's dependency. This module's tests link the embedded catalog, so
// check with -test too: neither the package nor its tests may pull in
// transport/brotli or go-brrr, which is what would happen if SetCompress
// grew a built-in brotli compressor.
func TestNoBrotliDependency(t *testing.T) {
	pkgs, ok := goList(t, ".", "-deps", "-test", "-f", "{{.ImportPath}}", ".")
	if !ok {
		t.Skip("go list failed, as it does before this module's go.sum is complete")
	}
	for _, p := range pkgs {
		if p == "charm.land/fantasy/v2/transport/brotli" || strings.HasPrefix(p, "github.com/molecule-man/go-brrr") {
			t.Errorf("modelcatalog depends on %s", p)
		}
	}
}

// TestManifest pins the module's own go.mod: the catwalk version it was
// written against, and fantasy v2 either through the local replace used in
// development or through a real version once released.
func TestManifest(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"module charm.land/fantasy/v2/modelcatalog",
		"charm.land/catwalk/v3 v3.14.0",
	} {
		if !strings.Contains(string(mod), want) {
			t.Errorf("go.mod lacks %q:\n%s", want, mod)
		}
	}
	if !strings.Contains(string(mod), "replace charm.land/fantasy/v2 => ../") &&
		!strings.Contains(string(mod), "charm.land/fantasy/v2 v") {
		t.Errorf("go.mod names neither the development replace nor a released fantasy version:\n%s", mod)
	}
}
