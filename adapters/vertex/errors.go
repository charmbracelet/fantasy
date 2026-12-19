package vertex

import (
	"bytes"
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/transport"
)

// anthropicError classifies the google.rpc.Status bodies Vertex sends,
// wrapped in an array, for errors it raises before Anthropic sees the
// request (auth, quota, model access; recorded live). Anthropic's own
// bodies return nil and go to the messages classifier.
func anthropicError(se *transport.StatusError) error {
	status, msg := googleStatus(se.Body)
	if status == "" {
		return nil // an untyped nil: a nil *fantasy.Error here would not read as nil
	}
	fe := se.Classify(messages.API, status, msg)
	switch status {
	case "UNAUTHENTICATED", "PERMISSION_DENIED":
		fe.Kind = fantasy.ErrAuth
	case "NOT_FOUND":
		fe.Kind = fantasy.ErrNotFound
	case "RESOURCE_EXHAUSTED":
		fe.Kind = fantasy.ErrRateLimit
	case "UNAVAILABLE":
		fe.Kind = fantasy.ErrOverloaded
	case "INTERNAL", "DEADLINE_EXCEEDED":
		fe.Kind = fantasy.ErrTransient
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE":
		fe.Kind = fantasy.ErrInvalidRequest
	}
	return fe
}

// googleStatus reads error.status and error.message from {"error":{...}}
// or [{"error":{...}}]; status is empty for any other body, including a
// truncated or malformed one, which keeps the HTTP status classification.
// jsontext only, as elsewhere in the adapters: unmarshalling into a struct
// with encoding/json/v2 links its reflective machinery, some 540 KiB
// (internal/gates) in every program that talks to Vertex.
func googleStatus(b []byte) (status, msg string) {
	if !jsontext.Value(b).IsValid() {
		return "", ""
	}
	d := jsontext.NewDecoder(bytes.NewReader(b))
	// A valid value's tokens and skips cannot fail; bad keeps the reads
	// short rather than checking each one, and answers nothing if one does.
	bad := false
	read := func() jsontext.Token {
		t, err := d.ReadToken()
		bad = bad || err != nil
		return t
	}
	skip := func() { bad = bad || d.SkipValue() != nil }
	if d.PeekKind() == '[' { // Vertex wraps the object in an array
		read()
	}
	if d.PeekKind() != '{' {
		return "", ""
	}
	read()
	for !bad && d.PeekKind() == '"' {
		if read().String() != "error" || d.PeekKind() != '{' {
			skip()
			continue
		}
		read()
		for !bad && d.PeekKind() == '"' {
			key := read().String()
			if (key == "status" || key == "message") && d.PeekKind() == '"' {
				v := read().String()
				if key == "status" {
					status = v
				} else {
					msg = v
				}
			} else {
				skip()
			}
		}
		break
	}
	if bad {
		return "", ""
	}
	return status, msg
}
