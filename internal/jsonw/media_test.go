package jsonw

import (
	"net/http"
	"testing"
)

func TestIsJSON(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json":                 true,
		"Application/JSON":                 true,
		"APPLICATION/JSON; charset=UTF-8":  true,
		" application/json ;charset=utf-8": true,
		"application/jsonp":                false,
		"application/json-seq":             false,
		"text/event-stream":                false,
		"application/problem+json":         false,
		"":                                 false,
	} {
		if got := IsJSON(http.Header{"Content-Type": {ct}}); got != want {
			t.Errorf("%q: got %v", ct, got)
		}
	}
}
