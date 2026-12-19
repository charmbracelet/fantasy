package api_test

import (
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestSSEUnderAnyContentType: a stream is a stream whatever its servers
// call it. text/plain, octet-stream, html and ndjson are all seen on real
// SSE endpoints; the first bytes decide when the type is neither JSON nor
// event-stream.
func TestSSEUnderAnyContentType(t *testing.T) {
	cts := []string{"text/plain", "text/plain; charset=utf-8", "application/octet-stream", "text/html", "application/x-ndjson", "application/problem+json", ""}
	prefixes := []string{"", "\n", "\r\n", "\r", "\n\n\n", ": ping\n\n", "\ufeff", "\ufeff\n", "retry: 100\n\n", "id: 1\n"}
	for _, api := range apis {
		if api == "converse" {
			continue // no SSE of its own; the adapter picks the framing
		}
		for _, ct := range cts {
			for _, pre := range prefixes {
				if r := runSSE(t, api, ct, pre+streamBody(api)); !r.finished() {
					t.Errorf("%s ct=%q prefix=%q: stream did not finish: %v", api, ct, pre, r.err)
				}
			}
		}
	}
}

// TestSniffKeepsRepliesAsReplies: what the sniff must not take for a
// stream: an HTML page, a JSON body of any type, a word that begins like a
// field name, even behind blank lines.
func TestSniffKeepsRepliesAsReplies(t *testing.T) {
	for _, api := range apis {
		if api == "converse" {
			continue
		}
		for _, ct := range []string{"text/plain", "text/html", "application/octet-stream", "application/problem+json", ""} {
			for _, body := range []string{"<html>502</html>", "\n<html>502</html>", " data: x", "database unavailable", "\n\nretries exhausted", "idle", "events are down"} {
				r := runSSE(t, api, ct, body)
				if r.err == nil || r.finished() || !strings.Contains(r.err.Error(), strings.TrimSpace(body)[:4]) {
					t.Errorf("%s ct=%q body=%q: want the body quoted in an error, got %v", api, ct, body, r.err)
				}
			}
			if r := run(t, api, ct, "\n"+replyBody[api]); !r.finished() {
				t.Errorf("%s ct=%q: JSON reply behind a blank line did not finish: %v", api, ct, r.err)
			}
		}
	}
}

// TestEmptyBodyIsTransient: an empty 200 is a connection that closed
// before saying anything, retryable whatever the Content-Type.
func TestEmptyBodyIsTransient(t *testing.T) {
	for _, api := range apis {
		for _, ct := range []string{"", "application/json", "text/event-stream", "text/plain", "text/html"} {
			for _, body := range []string{"", " ", "\n\n"} {
				for name, f := range map[string]func(*testing.T, string, string, string) result{"reply": run, "sse": runSSE} {
					r := f(t, api, ct, body)
					if k := fantasy.KindOf(r.err); k != fantasy.ErrTransient {
						t.Errorf("%s %s ct=%q body=%q: kind %v, want transient: %v", api, name, ct, body, k, r.err)
					}
				}
			}
		}
	}
}

// chatcompletions used to turn three malformed answers into a quiet
// success or a retried "empty response stream". Each is an error now.

const ccStart = "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n"
const ccToolsDone = "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"

// TestObjectToolCallsFail: tool_calls must be an array. An object used to
// be skipped, and the turn ended as a tool_calls finish with no calls.
func TestObjectToolCallsFail(t *testing.T) {
	obj := `{"index":0,"id":"t","type":"function","function":{"name":"f","arguments":"{}"}}`
	stream := ccStart + `data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":` + obj + `}}]}` + "\n\n" + ccToolsDone
	reply := `{"id":"c","model":"m","choices":[{"index":0,"message":{"tool_calls":` + obj + `},"finish_reason":"tool_calls"}]}`
	for name, r := range map[string]result{
		"stream": runSSE(t, "chatcompletions", "text/event-stream", stream),
		"reply":  run(t, "chatcompletions", "application/json", reply),
	} {
		if r.err == nil || r.finished() {
			t.Errorf("%s: object tool_calls accepted: events %d, err %v", name, len(r.events), r.err)
		} else if k := fantasy.KindOf(r.err); k == fantasy.ErrTransient {
			t.Errorf("%s: a malformed shape is not retryable: %v", name, r.err)
		}
	}
}

// TestToolCallsFinishWithoutCalls: finish_reason "tool_calls" with no call
// in the stream is a broken answer, not a finished turn. It is transient:
// the request was fine, and the usual cause is a gateway or a flaky
// upstream dropping the tool-call deltas, which a retry gets right.
// Reporting it as ErrInvalidRequest would blame a request that is not at
// fault.
func TestToolCallsFinishWithoutCalls(t *testing.T) {
	reply := `{"id":"c","model":"m","choices":[{"index":0,"message":{"content":"let me"},"finish_reason":"tool_calls"}]}`
	for name, r := range map[string]result{
		"stream": runSSE(t, "chatcompletions", "text/event-stream", ccStart+ccToolsDone),
		"reply":  run(t, "chatcompletions", "application/json", reply),
	} {
		if r.err == nil || r.finished() {
			t.Errorf("%s: tool_calls finish with no calls ended well: %v", name, r.err)
		} else if k := fantasy.KindOf(r.err); k != fantasy.ErrTransient {
			t.Errorf("%s: kind %v, want transient: %v", name, k, r.err)
		}
	}
	// With a call, it is the normal finish.
	call := ccStart + `data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}` + "\n\n" + ccToolsDone
	if r := runSSE(t, "chatcompletions", "text/event-stream", call); !r.finished() {
		t.Errorf("a real tool call failed: %v", r.err)
	}
}

// TestNonObjectErrorSurfaces: {"error": ["quota"]} and {"error": 429} are
// errors carrying the raw value, not a stream with nothing in it.
func TestNonObjectErrorSurfaces(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`["quota"]`, `["quota"]`}, {`429`, `429`}, {`true`, `true`}, {`{}`, ``},
	} {
		doc := `{"error":` + tc.raw + `}`
		for name, r := range map[string]result{
			"stream":       runSSE(t, "chatcompletions", "text/event-stream", "data: "+doc+"\n\ndata: [DONE]\n\n"),
			"stream-after": runSSE(t, "chatcompletions", "text/event-stream", ccStart+"data: "+doc+"\n\ndata: [DONE]\n\n"),
			"reply":        run(t, "chatcompletions", "application/json", doc),
		} {
			var fe *fantasy.Error
			if r.err == nil || !errors.As(r.err, &fe) {
				t.Errorf("%s %s: no error: %v", name, doc, r.err)
				continue
			}
			if strings.Contains(r.err.Error(), "empty response stream") || !strings.Contains(string(fe.Body), doc) || !strings.Contains(r.err.Error(), tc.want) {
				t.Errorf("%s %s: error does not carry the value (body %q): %v", name, doc, fe.Body, r.err)
			}
		}
	}
	// Not errors: null and false mean "no error".
	for _, raw := range []string{`null`, `false`} {
		body := ccStart + `data: {"id":"c","error":` + raw + `,"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
		if r := runSSE(t, "chatcompletions", "text/event-stream", body); !r.finished() {
			t.Errorf(`"error":%s broke a good stream: %v`, raw, r.err)
		}
	}
}
