package v1compat

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func goList(t *testing.T, dir string, args ...string) []string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v in %s: %v", args, dir, err)
	}
	return strings.Fields(string(out))
}

// TestCoreIsV1Free: nothing in the v2 module, tests included, depends on v1
// or on this package, so a v2 program that never imports v1compat links
// none of it, and the v2 module's go.mod has no requirement on v1.
func TestCoreIsV1Free(t *testing.T) {
	const v1Path, self = "charm.land/fantasy", "charm.land/fantasy/v2/v1compat"
	for _, flags := range [][]string{{"-deps"}, {"-deps", "-test"}} {
		for _, p := range goList(t, "..", append(flags, "-f", "{{.ImportPath}}", "./...")...) {
			p, _, _ = strings.Cut(p, " ") // "pkg [pkg.test]"
			if p == v1Path || strings.HasPrefix(p, v1Path+"/") && !strings.HasPrefix(p, v1Path+"/v2") || strings.HasPrefix(p, self) {
				t.Errorf("v2 core depends on %s", p)
			}
		}
	}
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mod), "charm.land/fantasy ") || strings.Contains(string(mod), "require") {
		t.Errorf("core go.mod: %s", mod)
	}
	// Control: this module does see both.
	var v1Seen, v2Seen bool
	for _, p := range goList(t, ".", "-deps", "-f", "{{.ImportPath}}", ".") {
		v1Seen = v1Seen || p == v1Path
		v2Seen = v2Seen || p == "charm.land/fantasy/v2"
	}
	if !v1Seen || !v2Seen {
		t.Errorf("v1compat imports v1: %v, v2: %v", v1Seen, v2Seen)
	}
}
