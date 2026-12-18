package jsonw

import (
	"net/http"
	"strings"
)

// IsJSON reports whether h's Content-Type is application/json, parameters
// aside. Media types are case-insensitive. Parsed by hand:
// mime.ParseMediaType adds ~15 KiB.
func IsJSON(h http.Header) bool {
	mt, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mt), "application/json")
}
