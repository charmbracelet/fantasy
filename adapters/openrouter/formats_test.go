package openrouter_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/internal/gateway"
)

// go doc shows a constant's source, so the Format values are literals, which
// must stay the gateway's.
func TestFormatsAreLiterals(t *testing.T) {
	for _, f := range [][2]string{
		{openrouter.FormatAnthropic, gateway.FormatAnthropic},
		{openrouter.FormatOpenAI, gateway.FormatOpenAI},
		{openrouter.FormatXAI, gateway.FormatXAI},
		{openrouter.FormatGemini, gateway.FormatGemini},
		{openrouter.FormatUnknown, gateway.FormatUnknown},
	} {
		if f[0] != f[1] {
			t.Errorf("%s, gateway has %s", f[0], f[1])
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "openrouter.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	literals := 0
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "Format") {
			return true
		}
		lit, ok := spec.Values[0].(*ast.BasicLit)
		if !ok {
			t.Errorf("%s is not a literal", spec.Names[0].Name)
		} else if _, err := strconv.Unquote(lit.Value); err == nil {
			literals++
		}
		return true
	})
	if literals != 5 {
		t.Errorf("%d literal Format constants, want 5", literals)
	}
}
