package generatecontent

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/internal/wire"
)

// TestServerEncodeError checks the error envelope of each fantasy kind:
// the HTTP status implied by the kind, the canonical status name the
// client's classification reads, no internal Go error text on the wire, and
// the message. An error's own message is kept, except for the three kinds
// the client reads from the words of the message alone: a message without
// those words gets the kind's wording in front of it, so the kind survives.
func TestServerEncodeError(t *testing.T) {
	for name, tc := range map[string]struct {
		kind   fantasy.ErrorKind
		status int
		name   string
		msg    string
	}{
		"unknown":            {fantasy.ErrUnknown, 500, "INTERNAL", "upstream request failed"},
		"auth":               {fantasy.ErrAuth, 401, "UNAUTHENTICATED", "API key not valid. Please pass a valid API key."},
		"rate_limit":         {fantasy.ErrRateLimit, 429, "RESOURCE_EXHAUSTED", "the rate limit for this model was exceeded; retry later"},
		"quota":              {fantasy.ErrQuota, 429, "RESOURCE_EXHAUSTED", "the quota for this model was exceeded"},
		"overloaded":         {fantasy.ErrOverloaded, 503, "UNAVAILABLE", "the model is overloaded. Please try again later."},
		"transient":          {fantasy.ErrTransient, 500, "INTERNAL", "upstream request failed"},
		"context_overflow":   {fantasy.ErrContextOverflow, 400, "INVALID_ARGUMENT", `the input token count exceeds the maximum number of tokens allowed for this model: bad "thing"`},
		"invalid_request":    {fantasy.ErrInvalidRequest, 400, "INVALID_ARGUMENT", `bad "thing"`},
		"not_found":          {fantasy.ErrNotFound, 404, "NOT_FOUND", "the model or endpoint was not found"},
		"content_filter":     {fantasy.ErrContentFilter, 400, "FAILED_PRECONDITION", `the request was blocked: bad "thing"`},
		"reasoning_rejected": {fantasy.ErrReasoningRejected, 400, "INVALID_ARGUMENT", `a replayed thought signature was rejected: bad "thing"`},
		"canceled":           {fantasy.ErrCanceled, 499, "CANCELLED", "request cancelled by the client"},
	} {
		t.Run(name, func(t *testing.T) {
			err := fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: `bad "thing"`, Param: "model"})
			status, _, body := EncodeError(err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			st := parseError(body)
			if st.Code != tc.status || st.Status != tc.name || st.Message != tc.msg {
				t.Fatalf("body %s parsed as %+v", body, st)
			}
			if strings.Contains(string(body), "gateway:") {
				t.Fatalf("Go error text on the wire: %s", body)
			}
		})
	}
	// A message Google's own errors are named by is kept as it is.
	for _, tc := range []struct {
		kind fantasy.ErrorKind
		msg  string
	}{
		{fantasy.ErrContextOverflow, "The input token count (9) exceeds the maximum"},
		{fantasy.ErrContentFilter, "The request was blocked by safety filters"},
		{fantasy.ErrReasoningRejected, "Function call is missing a thought_signature"},
	} {
		_, _, body := EncodeError(&fantasy.Error{Kind: tc.kind, Message: tc.msg})
		if parseError(body).Message != tc.msg {
			t.Errorf("%v: message changed: %s", tc.kind, body)
		}
	}
}

// TestServerErrorRoundTrip checks that an error goes through EncodeError
// and back through the package's own client with its kind and RetryAfter
// intact: wrapped as a gateway wraps it, with or without a message of its
// own. ErrUnknown is the one kind the envelope cannot carry (see
// EncodeError): it reads back as ErrTransient.
func TestServerErrorRoundTrip(t *testing.T) {
	for kind := fantasy.ErrUnknown; kind <= fantasy.ErrCanceled; kind++ {
		for _, msg := range []string{"", "provider said no"} {
			sent := &fantasy.Error{Kind: kind, Message: msg}
			switch kind {
			case fantasy.ErrRateLimit:
				sent.RetryAfter = 3 * time.Second
			case fantasy.ErrOverloaded:
				sent.RetryAfter = 1500 * time.Millisecond
			case fantasy.ErrQuota:
				sent.RetryAfter = time.Hour
			}
			status, _, body := EncodeError(fmt.Errorf("gateway: %w", sent))
			got := modelError(t, client(t, &server{status: status, ctype: "application/json", body: string(body)}))
			want := kind
			if kind == fantasy.ErrUnknown {
				want = fantasy.ErrTransient
			}
			fe, _ := got.(*fantasy.Error)
			if fantasy.KindOf(got) != want || fe == nil || fe.RetryAfter != sent.RetryAfter {
				t.Errorf("%v (%q): client read %v %+v from %s", kind, msg, got, fe, body)
			}
			if kind == fantasy.ErrCanceled && fe != nil && fe.Retryable() {
				t.Errorf("a canceled request came back retryable: %+v", fe)
			}
			// A kind that may carry upstream internals loses the provider's
			// text on purpose; the rest keep it.
			redacted := wire.PublicMessage(kind, sent) == ""
			if !redacted && msg != "" && (fe == nil || !strings.Contains(fe.Message, msg)) {
				t.Errorf("%v: the provider's message was lost: %+v", kind, fe)
			}
			if redacted && msg != "" && strings.Contains(string(body), msg) {
				t.Errorf("%v: the provider's message reached the wire: %s", kind, body)
			}
		}
	}
}

// modelError is the error that ends a stream of m, or nil.
func modelError(t *testing.T, m fantasy.Model) error {
	t.Helper()
	var err error
	for _, e := range m.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if e != nil {
			err = e
		}
	}
	return err
}

func TestServerEncodeErrorRedacts(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		msg    string
	}{
		"plain":      {errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "upstream request failed"},
		"cause":      {&fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("dial tcp 10.1.2.3:443")}, 500, "upstream request failed"},
		"deadline":   {context.DeadlineExceeded, 504, "the upstream request timed out"},
		"canceled":   {context.Canceled, 499, "request cancelled by the client"},
		"no message": {&fantasy.Error{Kind: fantasy.ErrInvalidRequest, Param: "contents"}, 400, "the request was rejected"},
		"auth":       {&fantasy.Error{Kind: fantasy.ErrAuth, Message: "secret AKIAIOSFODNN7EXAMPLE"}, 401, "API key not valid. Please pass a valid API key."},
		"quota":      {&fantasy.Error{Kind: fantasy.ErrQuota, Message: "secret org-123"}, 429, "the quota for this model was exceeded"},
		"overloaded": {&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "arn:aws:bedrock:123456789012:secret"}, 503, "the model is overloaded. Please try again later."},
		"html":       {&fantasy.Error{Kind: fantasy.ErrUnknown, Message: "<html>secret proxy</html>"}, 500, "upstream request failed"},
	} {
		t.Run(name, func(t *testing.T) {
			status, _, body := EncodeError(tc.err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			st := parseError(body)
			if st.Message != tc.msg || strings.Contains(string(body), "10.1.2.3") || strings.Contains(string(body), "secret") || strings.Contains(string(body), "AKIA") || strings.Contains(string(body), "arn:aws") {
				t.Fatalf("body %s", body)
			}
		})
	}
}

// serverEvents is a gateway's view of a reply: the events a model yields.
func startEvent(model string) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "r1", Model: model}}
}

// TestServerStreamText checks a plain streamed reply in both framings: the
// client reads back the same text, finish, id, model and usage.
func TestServerStreamText(t *testing.T) {
	for _, alt := range []bool{true, false} {
		events := []fantasy.Event{
			startEvent("gemini-3-flash"),
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hel"},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"},
			{Kind: fantasy.EventKeepalive},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
			{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 5, OutputTokens: 2}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}
		wire, got := encodeEvents(t, events, EncodeOptions{JSONArray: !alt})
		r := gather(t, got)
		if r.Text() != "Hello" || r.Finish != fantasy.FinishStop || r.Info.ID != "r1" || r.Info.Model != "gemini-3-flash" || r.Usage.InputTokens != 5 || r.Usage.OutputTokens != 2 {
			t.Fatalf("alt=%v: reply %+v\n%s", alt, r, wire)
		}
		if len(wire) == 0 || strings.Contains(wire, "error") {
			t.Fatalf("wire %q", wire)
		}
		if alt && !strings.HasPrefix(wire, "data: {") {
			t.Fatalf("SSE framing %q", wire)
		}
		if !alt && !strings.HasPrefix(wire, "[\n{") || !alt && !strings.HasSuffix(wire, "]\n") && !strings.HasSuffix(wire, "]") {
			t.Fatalf("array framing %q", wire)
		}
	}
}

// TestServerStreamParts checks the parts of a streamed reply: parallel
// calls with ids and arguments, thoughts with signatures (and one from
// another producer, which is not written), a thought without text, and
// files and provider parts.
func TestServerStreamParts(t *testing.T) {
	sig := b64(sigA)
	for _, alt := range []bool{true, false} {
		events := []fantasy.Event{
			startEvent("gemini-3-flash"),
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "thinking"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "thinking", Producer: producerOf}}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "secret"},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "secret", Producer: "messages:claude"}}},
			{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventReasoningDelta, Index: 2, Delta: "signed"},
			{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "signed", Signature: sigA, Producer: producerOf}}},
			{Kind: fantasy.EventPartStart, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventPartEnd, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sigA, Producer: producerOf}}},
			{Kind: fantasy.EventPartStart, Index: 4, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "f"}}},
			{Kind: fantasy.EventToolInputDelta, Index: 4, Delta: `{"a":`},
			{Kind: fantasy.EventToolInputDelta, Index: 4, Delta: `1}`},
			{Kind: fantasy.EventPartEnd, Index: 4, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "f", Input: jsonValue(`{"a":1}`)}}},
			{Kind: fantasy.EventPartStart, Index: 5, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c2", Name: "g"}}},
			{Kind: fantasy.EventToolInputDelta, Index: 5, Delta: `{}`},
			{Kind: fantasy.EventPartEnd, Index: 5, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c2", Name: "g", Input: jsonValue(`{}`)}}},
			{Kind: fantasy.EventPartStart, Index: 6, Part: &fantasy.Part{Kind: fantasy.PartFile}},
			{Kind: fantasy.EventPartEnd, Index: 6, Part: &fantasy.Part{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/png", Data: []byte("a")}}},
			{Kind: fantasy.EventPartStart, Index: 7, Part: &fantasy.Part{Kind: fantasy.PartProvider}},
			{Kind: fantasy.EventPartEnd, Index: 7, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producerOf, Type: "executableCode", Data: jsonValue(`{"executableCode":{"code":"1"}}`)}}},
			{Kind: fantasy.EventPartStart, Index: 8, Part: &fantasy.Part{Kind: fantasy.PartProvider}},
			{Kind: fantasy.EventPartEnd, Index: 8, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: "openai:gpt", Type: "web_search_call", Data: jsonValue(`{"web_search_call":{}}`)}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls, Info: &fantasy.ResponseInfo{FinishRaw: "STOP"}},
		}
		wire, got := encodeEvents(t, events, EncodeOptions{JSONArray: !alt})
		r := gather(t, got)
		want := []string{
			"reasoning:thinking|",
			"reasoning:signed|" + sig,
			"reasoning:|" + sig,
			"call:c1:f:{\"a\":1}",
			"call:c2:g:{}",
			"file:image/png",
			"provider:executableCode",
		}
		var have []string
		for _, p := range r.Message.Parts {
			switch p.Kind {
			case fantasy.PartReasoning:
				have = append(have, "reasoning:"+p.Reasoning.Text+"|"+b64(p.Reasoning.Signature))
			case fantasy.PartToolCall:
				have = append(have, "call:"+p.ToolCall.ID+":"+p.ToolCall.Name+":"+string(p.ToolCall.Input))
			case fantasy.PartFile:
				have = append(have, "file:"+p.File.MediaType)
			case fantasy.PartProvider:
				have = append(have, "provider:"+p.Provider.Type)
			}
		}
		if strings.Join(have, " ") != strings.Join(want, " ") {
			t.Fatalf("alt=%v: parts\ngot  %v\nwant %v\n%s", alt, have, want, wire)
		}
		if r.Finish != fantasy.FinishToolCalls || r.Info.FinishRaw != "STOP" {
			t.Fatalf("finish %v %q", r.Finish, r.Info.FinishRaw)
		}
		if strings.Contains(wire, "secret") || strings.Contains(wire, "web_search_call") {
			t.Fatalf("a part of another producer was written: %s", wire)
		}
	}
}

// TestServerStreamTruncated checks a tool call cut off by max tokens: the
// call's partial arguments are written once, as the client reads them back
// as Invalid, and the finish is MAX_TOKENS.
func TestServerStreamTruncated(t *testing.T) {
	for _, alt := range []bool{false, true} {
		events := []fantasy.Event{
			startEvent("m"),
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}},
			{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"a":1`},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsonValue(`"{\"a\":1"`), Invalid: true}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}
		wire, got := encodeEvents(t, events, EncodeOptions{JSONArray: !alt})
		r := gather(t, got)
		if len(r.Message.Parts) != 1 || r.Message.Parts[0].ToolCall == nil || !r.Message.Parts[0].ToolCall.Invalid || !equalJSON(string(r.Message.Parts[0].ToolCall.Input), `"{\"a\":1"`) {
			t.Fatalf("alt=%v: call %+v\n%s", alt, r.Message.Parts, wire)
		}
		if r.Finish != fantasy.FinishLength {
			t.Fatalf("alt=%v: finish %v", alt, r.Finish)
		}
		if n := strings.Count(wire, "functionCall"); n != 1 {
			t.Fatalf("alt=%v: the call went out %d times: %s", alt, n, wire)
		}
	}
}

// TestServerStreamEmpty checks a reply with no output: the client reads an
// empty model turn and the finish.
func TestServerStreamEmpty(t *testing.T) {
	wire, got := encodeEvents(t, []fantasy.Event{startEvent("m"), {Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter}}, EncodeOptions{})
	r := gather(t, got)
	if r.Finish != fantasy.FinishContentFilter || len(r.Message.Parts) != 0 || !strings.Contains(wire, "SAFETY") {
		t.Fatalf("reply %+v\n%s", r, wire)
	}
}

// TestServerStreamUnicode checks a rune split across two text deltas of
// one part: it is not replaced on the wire, and the client reads the
// same text whether the part's end completes it or not. A rune no later
// byte completes goes out as the bytes went in: jsonw writes each one as
// U+FFFD, exactly as the one delta holding them would have carried.
func TestServerStreamUnicode(t *testing.T) {
	const emoji = "\U0001F600"
	for name, tc := range map[string]struct {
		deltas []string
		full   string
		want   string
	}{
		"completed by the next delta": {[]string{"a", emoji[:1], emoji[1:]}, "a" + emoji, "a" + emoji},
		"completed at the part's end": {[]string{"a", emoji[:2]}, "a" + emoji, "a" + emoji},
		"never completed":             {[]string{"a", emoji[:2]}, "a", "a" + "\uFFFD\uFFFD"},
	} {
		t.Run(name, func(t *testing.T) {
			events := []fantasy.Event{
				startEvent("m"),
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			}
			for _, d := range tc.deltas {
				events = append(events, fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: d})
			}
			events = append(events,
				fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: tc.full}},
				fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
			)
			wire, got := encodeEvents(t, events, EncodeOptions{})
			if r := gather(t, got); r.Text() != tc.want {
				t.Fatalf("text %q, want %q\n%s", r.Text(), tc.want, wire)
			}
			if strings.Contains(wire, "\uFFFD") && tc.want == "a"+emoji {
				t.Fatalf("split rune replaced on the wire: %q", wire)
			}
			// The events the client read back describe the same reply. A
			// rune nothing completes is not one of them: the part's text
			// holds only what was completed, the wire the replaced bytes.
			if tc.want == "a"+emoji {
				checkEvents(t, events, got)
			}
		})
	}
}

// TestServerStreamInterleavedUnicode: two parts stream at once, each with
// a rune cut across two of its deltas. Each part carries its own tail, so
// the interleaving completes both runes: one part's held bytes are neither
// clobbered nor flushed as U+FFFD by the other part's delta.
func TestServerStreamInterleavedUnicode(t *testing.T) {
	const emoji = "😀" // F0 9F 98 80
	const euro = "€"  // E2 82 AC
	events := []fantasy.Event{
		startEvent("m"),
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x" + emoji[:2]},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "y" + euro[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[2:]},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: euro[1:]},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x" + emoji}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "y" + euro}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	for _, alt := range []bool{true, false} {
		wire, got := encodeEvents(t, events, EncodeOptions{JSONArray: !alt})
		if strings.Contains(wire, "\uFFFD") || strings.Contains(wire, `\ufffd`) {
			t.Fatalf("alt=%v: an interleaved split rune was replaced:\n%s", alt, wire)
		}
		for _, part := range []string{"x", "y", emoji, euro} {
			if !strings.Contains(wire, `"text":"`+part+`"`) {
				t.Fatalf("alt=%v: wire lacks completed rune %q:\n%s", alt, part, wire)
			}
		}
		if text := gather(t, got).Text(); text != "xy"+emoji+euro {
			t.Fatalf("alt=%v: text %q, want %q", alt, text, "xy"+emoji+euro)
		}
	}
}

// TestServerStreamRuneSplitAcrossParts checks a rune split across a text
// delta and a tool call's argument delta: each part carries what it was
// given, and neither repeats the other's bytes.
// jsonValue is v as a raw JSON value.
func jsonValue(v string) jsontext.Value { return jsontext.Value(v) }

// TestServerStreamFail checks an error after some output: one error chunk
// ends the stream, the client reports the error, and later calls write
// nothing.
func TestServerStreamFail(t *testing.T) {
	for _, alt := range []bool{true, false} {
		var out strings.Builder
		e := NewStreamEncoder(&out, EncodeOptions{JSONArray: !alt})
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "partial"}); err != nil {
			t.Fatal(err)
		}
		if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "busy"}); err != nil {
			t.Fatal(err)
		}
		before := out.String()
		if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "more"}); err == nil {
			t.Fatal("a failed stream wrote more")
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish}); err == nil {
			t.Fatal("a failed stream finished")
		}
		if out.String() != before {
			t.Fatal("writing after Fail changed the output")
		}
		var last error
		m := serverClient(t, before, alt)
		for ev, err := range m.Stream(t.Context(), &fantasy.Request{Model: "m"}) {
			if err != nil {
				last = err
			}
			_ = ev
		}
		if fe, ok := last.(*fantasy.Error); !ok || fe.Kind != fantasy.ErrOverloaded || fe.Message != "the model is overloaded. Please try again later." {
			t.Fatalf("alt=%v: client error %v", alt, last)
		}
	}
}

// TestServerStreamSticky checks that a finished stream stays finished.
func TestServerStreamSticky(t *testing.T) {
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{})
	e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"start":  func() error { return e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}) },
		"event":  func() error { return e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}) },
		"finish": func() error { return e.Event(fantasy.Event{Kind: fantasy.EventFinish}) },
		"fail":   func() error { return e.Fail(errors.New("x")) },
	} {
		if err := f(); err == nil {
			t.Errorf("%s after Finish returned nil", name)
		}
	}
	if !strings.Contains(out.String(), "STOP") {
		t.Fatalf("wire %q", out.String())
	}
}

// errWriter fails after n bytes.
type errWriter struct{ n int }

func (w *errWriter) Write(b []byte) (int, error) {
	if w.n <= 0 {
		return 0, errors.New("client gone")
	}
	w.n--
	return len(b), nil
}

// TestServerStreamDisconnect checks that a client that went away surfaces
// as an error from the encoder and fails the stream.
func TestServerStreamDisconnect(t *testing.T) {
	for _, alt := range []bool{true, false} {
		e := NewStreamEncoder(&errWriter{0}, EncodeOptions{JSONArray: !alt})
		e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}})
		err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}})
		if err == nil {
			err = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"})
		}
		if err == nil {
			err = e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
		}
		if err == nil {
			t.Fatalf("alt=%v: a dead client surfaced no error", alt)
		}
		if e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}) == nil {
			t.Fatal("a failed stream keeps writing")
		}
	}
}

// TestServerEncodeResponse checks the whole-reply encoder against what the
// client makes of it.
func TestServerEncodeResponse(t *testing.T) {
	sig := b64(sigA)
	resp := &fantasy.Response{
		Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "t", Signature: sigA, Producer: producerOf}},
			{Kind: fantasy.PartText, Text: "hi"},
			{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsonValue(`{"a":1}`)}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "foreign", Producer: "openai:gpt"}},
		}},
		Finish: fantasy.FinishToolCalls,
		Usage:  fantasy.Usage{InputTokens: 3, OutputTokens: 5, ReasoningTokens: 2},
		Info:   fantasy.ResponseInfo{ID: "r1", Model: "m"},
	}
	body, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := serverEvents(t, string(body), false, "m")
	r := gather(t, got)
	if r.Text() != "hi" || len(r.Message.Parts) != 3 || r.Finish != fantasy.FinishToolCalls || r.Usage != resp.Usage || r.Info.ID != "r1" || r.Info.Model != "m" {
		t.Fatalf("reply %+v\nusage %+v\n%s", r, r.Usage, body)
	}
	if !strings.Contains(string(body), `"thought":true,"thoughtSignature":"`+sig+`"`) || !strings.Contains(string(body), `"functionCall":{"id":"c","name":"f","args":{"a":1}}`) || strings.Contains(string(body), "foreign") {
		t.Fatalf("body %s", body)
	}
	// A cut-off call stops the reply on MAX_TOKENS.
	cut := &fantasy.Response{Message: fantasy.Message{Parts: []fantasy.Part{{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsonValue(`"{}"`), Invalid: true}}}}, Finish: fantasy.FinishStop}
	body, err = EncodeResponse(cut, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r = gather(t, serverEvents(t, string(body), false, "m"))
	if r.Finish != fantasy.FinishLength || !r.Message.Parts[0].ToolCall.Invalid {
		t.Fatalf("cut reply %+v\n%s", r, body)
	}
	// A call without a name cannot be written.
	_, err = EncodeResponse(&fantasy.Response{Message: fantasy.Message{Parts: []fantasy.Part{{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{}}}}}, EncodeOptions{})
	if err == nil {
		t.Fatal("a nameless tool call encoded")
	}
}

// TestServerStreamParallelNullArguments: a model that sends null for a call
// without arguments has not been cut off, so parallel calls go through.
func TestServerStreamParallelNullArguments(t *testing.T) {
	var none, some fantasy.ToolCall
	none.ID, none.Name, some.ID, some.Name = "t0", "f", "t1", "g"
	wire.FinishToolCall(&none, []byte("null"), false)
	wire.FinishToolCall(&some, []byte(`{"a":1}`), false)
	events := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}}
	for i, c := range []*fantasy.ToolCall{&none, &some} {
		events = append(events,
			fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: c.ID, Name: c.Name}}},
			fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: c}})
	}
	events = append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls})
	_, read := encodeEvents(t, events, EncodeOptions{})
	got := gather(t, read)
	calls := got.Message.ToolCalls()
	if got.Finish != fantasy.FinishToolCalls || len(calls) != 2 ||
		calls[0].Invalid || string(calls[0].Input) != `{}` || calls[1].Invalid || string(calls[1].Input) != `{"a":1}` {
		t.Errorf("read back %+v, finish %v", calls, got.Finish)
	}
}

// TestStreamWriteFailureState: after a failed write the stream answers that
// it failed, as its state says, not the write's own error again: the state is
// read after the event, not before it.
func TestStreamWriteFailureState(t *testing.T) {
	e := NewStreamEncoder(closedWriter{}, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
		t.Fatal(err)
	}
	ev := fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}
	if err := e.Event(ev); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error %v", err)
	}
	if err := e.Event(ev); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("after a failed write: %v", err)
	}
}

// closedWriter fails every write.
type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
