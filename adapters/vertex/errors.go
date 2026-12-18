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
func googleStatus(b []byte) (status, msg string) {
	if !jsontext.Value(b).IsValid() {
		return "", ""
	}
	d := jsontext.NewDecoder(bytes.NewReader(b))
	if d.PeekKind() == '[' {
		if _, err := d.ReadToken(); err != nil {
			return "", ""
		}
	}
	if d.PeekKind() != '{' {
		return "", ""
	}
	if _, err := d.ReadToken(); err != nil {
		return "", ""
	}
	for d.PeekKind() == '"' {
		name, err := d.ReadToken()
		if err != nil {
			return "", ""
		}
		if name.String() != "error" || d.PeekKind() != '{' {
			if d.SkipValue() != nil {
				return "", ""
			}
			continue
		}
		if _, err := d.ReadToken(); err != nil {
			return "", ""
		}
		for d.PeekKind() == '"' {
			k, err := d.ReadToken()
			if err != nil {
				return "", ""
			}
			key := k.String()
			if (key == "status" || key == "message") && d.PeekKind() == '"' {
				v, err := d.ReadToken()
				if err != nil {
					return "", ""
				}
				if key == "status" {
					status = v.String()
				} else {
					msg = v.String()
				}
			} else if d.SkipValue() != nil {
				return "", ""
			}
		}
		return status, msg
	}
	return "", ""
}
