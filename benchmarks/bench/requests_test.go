package bench

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// TestCheckRequestFails makes sure the request check is not vacuous: an
// unlisted difference, a listed one on the wrong library, and a size
// outside the tolerance all fail.
func TestCheckRequestFails(t *testing.T) {
	ref := `{"model":"m","tools":[{"function":{"name":"view"}}],"messages":[{"role":"user","content":"` + strings.Repeat("x", 1000) + `"}]}`
	v1 := libs.Lib{API: bf.ChatCompletions, Role: libs.RoleV1}
	sdk := libs.Lib{API: bf.ChatCompletions, Role: libs.RoleSDK}
	strict := strings.Replace(ref, `"name":"view"`, `"name":"view","strict":false`, 1)
	for _, tc := range []struct {
		name string
		l    libs.Lib
		body string
		ok   bool
	}{
		{"identical", sdk, ref, true},
		{"allowed default", v1, strict, true},
		{"default on another library", sdk, strict, false},
		{"changed content", v1, strings.Replace(ref, "xxxx", "xxxy", 1), false},
		{"dropped field", v1, strings.Replace(ref, `"model":"m",`, "", 1), false},
		{"size", sdk, strings.Replace(ref, `"model":"m"`, `"model":"m"`+strings.Repeat(" ", 100), 1), false},
	} {
		c, err := CheckRequest(tc.l, []byte(ref), []byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Err() == nil; got != tc.ok {
			t.Errorf("%s: ok=%v, want %v (%v)", tc.name, got, tc.ok, c.Err())
		}
	}
}

// TestCanonicalResponses checks that the Responses canonical form keeps
// the text, so a changed message still fails.
func TestCanonicalResponses(t *testing.T) {
	ref := `{"input":[{"role":"user","type":"message","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]}]}`
	sdk := libs.Lib{API: bf.Responses, Role: libs.RoleSDK}
	for body, ok := range map[string]bool{
		`{"input":[{"role":"user","content":"ab"}]}`: true,
		`{"input":[{"role":"user","content":"ax"}]}`: false,
	} {
		c, err := CheckRequest(sdk, []byte(ref), []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(c.Unexpected) == 0; got != ok {
			t.Errorf("%s: ok=%v, want %v", body, got, ok)
		}
	}
}
