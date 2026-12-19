package object

import (
	"os/exec"
	"strings"
	"testing"
)

// TestImportsOnlyCore: the package links fantasy, schema, jsonrepair and
// internal packages and nothing else of this module (no agent, no api
// package, no adapter, no fantasytest), so using it adds no client to a
// binary. go list -deps leaves test imports out, so the tests here may
// use whatever they need.
func TestImportsOnlyCore(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	const mod = "charm.land/fantasy/v2"
	allowed := []string{mod, mod + "/schema", mod + "/jsonrepair", mod + "/object"}
	for _, p := range strings.Fields(string(out)) {
		ok := strings.HasPrefix(p, mod+"/internal/")
		for _, a := range allowed {
			ok = ok || p == a
		}
		if !ok {
			t.Errorf("package object depends on %s", p)
		}
	}
}
