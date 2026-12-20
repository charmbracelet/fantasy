package modelcatalog

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func goList(t *testing.T, dir string, args ...string) []string {
	t.Helper()
	return strings.Fields(goListRaw(t, dir, args...))
}

func goListRaw(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v in %s: %v", args, dir, err)
	}
	return string(out)
}

// TestCoreIsCatwalkFree: nothing in the v2 module outside this package,
// tests included, depends on catwalk, so a v2 program that never imports
// modelcatalog links neither catwalk nor its etag requirement, and the core
// bytes stay what the size gates measure.
func TestCoreIsCatwalkFree(t *testing.T) {
	const catwalkPath, self = "charm.land/catwalk/v3", "charm.land/fantasy/v2/modelcatalog"
	// owner names the package a go list entry belongs to: an entry may be
	// the plain package, its test variant ("pkg [pkg.test]"), its external
	// test package ("pkg_test [pkg.test]") or the test binary ("pkg.test").
	owner := func(entry string) string {
		name, test, ok := strings.Cut(entry, " ")
		if ok {
			name = strings.TrimSuffix(strings.TrimSuffix(test, "]"), ".test")
		}
		return strings.TrimSuffix(name, ".test")
	}
	bad := func(p string) bool {
		return p == catwalkPath || strings.HasPrefix(p, catwalkPath+"/") ||
			p == self || strings.HasPrefix(p, self+"/")
	}
	out := goListRaw(t, "..", "-test", "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...")
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) == 0 || owner(f[0]) == self {
			continue // modelcatalog is the one package allowed to import catwalk
		}
		for _, dep := range f[1:] {
			if bad(dep) {
				t.Errorf("%s depends on %s", f[0], dep)
			}
		}
	}
	// A plain messages client program is the smallest caller a catalog
	// user grows out of; it must stay catwalk-free too.
	for _, p := range goList(t, "..", "-deps", "-f", "{{.ImportPath}}", "./internal/gates/testdata/size/messages") {
		if bad(p) {
			t.Errorf("plain messages client depends on %s", p)
		}
	}
	// Control: this package does see both, so the checks above are not
	// passing because go list failed to look.
	var catwalkSeen, v2Seen bool
	for _, p := range goList(t, ".", "-deps", "-f", "{{.ImportPath}}", ".") {
		catwalkSeen = catwalkSeen || p == catwalkPath+"/pkg/catwalk"
		v2Seen = v2Seen || p == "charm.land/fantasy/v2"
	}
	if !catwalkSeen || !v2Seen {
		t.Errorf("modelcatalog imports catwalk: %v, v2: %v", catwalkSeen, v2Seen)
	}
}

// TestNoBrotliDependency: brotli and its dictionary compressor are the
// caller's dependency. This package's tests link the embedded catalog, so
// check with -test too: neither the package nor its tests may pull in
// transport/brotli or go-brrr, which is what would happen if SetCompress
// grew a built-in brotli compressor.
func TestNoBrotliDependency(t *testing.T) {
	for _, p := range goList(t, ".", "-deps", "-test", "-f", "{{.ImportPath}}", ".") {
		if p == "charm.land/fantasy/v2/transport/brotli" || strings.HasPrefix(p, "github.com/molecule-man/go-brrr") {
			t.Errorf("modelcatalog depends on %s", p)
		}
	}
}

// TestManifest pins the catwalk version the root module carries: modelcatalog
// was written against it, and it is the version the root's tidy and tests
// resolve.
func TestManifest(t *testing.T) {
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"module charm.land/fantasy/v2",
		"charm.land/catwalk/v3 v3.14.0",
	} {
		if !strings.Contains(string(mod), want) {
			t.Errorf("go.mod lacks %q:\n%s", want, mod)
		}
	}
}
