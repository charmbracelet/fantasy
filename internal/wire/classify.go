package wire

import (
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// StatusKind is the kind of an error inside a 200 reply whose code is n:
// the one HTTP status n has when it is an error status, as gateways report
// their upstream's, and ErrUnknown otherwise.
func StatusKind(n int) fantasy.ErrorKind {
	if n < 400 || n > 599 {
		return fantasy.ErrUnknown
	}
	return (&transport.StatusError{Status: n}).Classify("", "", "").Kind
}

// CodeKind is StatusKind for a code read as text; one that is not a
// number is ErrUnknown.
func CodeKind(code string) fantasy.ErrorKind {
	n, _ := strconv.Atoi(code)
	return StatusKind(n)
}

// ThinkingRejected reports whether m, a lowercased error message, is
// Claude refusing a replayed thinking block, whose signature no longer
// verifies or that was edited, whichever API carries the message. It is the
// same test as Crush's thinking_replay.go.
func ThinkingRejected(m string) bool {
	return strings.Contains(m, "thinking") &&
		(strings.Contains(m, "signature") || strings.Contains(m, "cannot be modified"))
}
