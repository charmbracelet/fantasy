package gates

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testSupport are the non-test packages allowed to import testing. They
// exist for _test.go files; production code importing one would link
// the testing package and its flags into every binary.
var testSupport = [...]string{
	"charm.land/fantasy/v2/fantasytest",
	"charm.land/fantasy/v2/internal/enccache/cachetest",
	"charm.land/fantasy/v2/internal/gateway/gatewaytest",
	"charm.land/fantasy/v2/internal/testenv",
	"charm.land/fantasy/v2/internal/wirecheck",
}

// harnesses are nested modules that are tools, not libraries: the
// benchmark runner drives testing.Benchmark on purpose. They may import
// testing but still not the test-support packages.
var harnesses = [...]string{"benchmarks"}

// TestTestSupportStaysInTests checks, in the core module and every
// nested one, that no production package depends, even indirectly, on
// testing or a test-support package such as fantasytest. go list's Deps
// leaves out test imports, so _test.go files may use them freely.
func TestTestSupportStaysInTests(t *testing.T) {
	mods := []string{root}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() && path != root && hasGoMod(path) {
			mods = append(mods, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) < 4 {
		t.Fatalf("found modules %v; want the core and its nested modules", mods)
	}
	for _, dir := range mods {
		rel, _ := filepath.Rel(root, dir)
		harness := slices.Contains(harnesses[:], filepath.ToSlash(rel))
		out := goCmd(t, dir, "list", "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...")
		for line := range strings.Lines(out) {
			f := strings.Fields(line)
			if len(f) == 0 || slices.Contains(testSupport[:], f[0]) {
				continue
			}
			for _, dep := range f[1:] {
				if dep == "testing" && !harness || slices.Contains(testSupport[:], dep) {
					t.Errorf("%s depends on %s", f[0], dep)
				}
			}
		}
	}
}
