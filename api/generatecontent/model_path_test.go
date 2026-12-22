package generatecontent

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestModelPathInjectionRefused: a model name that could alter the URL
// path or query is refused with ErrInvalidRequest naming model before any
// request is sent.
func TestModelPathInjectionRefused(t *testing.T) {
	for _, model := range []string{
		"x:batchGenerateContent?key=EVIL",
		"../v1alpha/files?x=",
		"x#",
		"models/a%2F..%2Fb",
		"a\\b",
		"a\x00b",
		"a\x7fb",
		"models/..",
		".",
		"",
	} {
		t.Run(strings.ReplaceAll(model, "/", "_"), func(t *testing.T) {
			s := &server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`)}
			var gotErr error
			for _, err := range client(t, s).Stream(t.Context(), &fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("hi")}}) {
				if err != nil {
					gotErr = err
				}
			}
			if fantasy.KindOf(gotErr) != fantasy.ErrInvalidRequest {
				t.Fatalf("model %q: got %v, want ErrInvalidRequest", model, gotErr)
			}
			if fe, ok := gotErr.(*fantasy.Error); !ok || fe.Param != "model" {
				t.Fatalf("model %q: error %+v, want Param model", model, gotErr)
			}
			if s.req != nil {
				t.Fatalf("model %q reached the transport as %s", model, s.req.URL)
			}
			if p := Path(model); p != "" {
				t.Fatalf("Path(%q) = %q, want empty", model, p)
			}
		})
	}
	// Resource names and bare ids still build their paths.
	for model, want := range map[string]string{
		"gemini-2.5-flash":  "/models/gemini-2.5-flash:streamGenerateContent?alt=sse",
		"models/gemini-2.5": "/models/gemini-2.5:streamGenerateContent?alt=sse",
		"tunedModels/x":     "/tunedModels/x:streamGenerateContent?alt=sse",
	} {
		if got := Path(model); got != want {
			t.Errorf("Path(%q) = %q, want %q", model, got, want)
		}
	}
}
