package generatecontent

import (
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wirecheck"
)

// TestOptionsOverlay: every field of Options is laid over the client's.
func TestOptionsOverlay(t *testing.T) {
	wirecheck.Options(t, func(own, defaults *Options) *Options {
		return options(&fantasy.Request{Options: []fantasy.Option{own}}, defaults)
	})
}
