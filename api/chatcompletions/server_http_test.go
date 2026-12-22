package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"iter"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// httpStream yields evs and then err, when set.
func httpStream(err error, evs ...fantasy.Event) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		for _, ev := range evs {
			if !yield(ev, nil) {
				return
			}
		}
		if err != nil {
			yield(fantasy.Event{}, err)
		}
	}
}

// httpEvents is a text reply; its first three events carry no output.
func httpEvents() []fantasy.Event {
	text := fantasy.TextPart("hello")
	return []fantasy.Event{
		{Kind: fantasy.EventKeepalive},
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "up", Model: "upstream"}},
		{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 10}},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "hello"},
		{Kind: fantasy.EventPartEnd, Part: &text},
		{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 5}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
}

func rateLimited() *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrRateLimit, Status: 429, RetryAfter: 7 * time.Second, Message: "slow down"}
}

// checkErrorReply checks that w answers err with its status, header and body.
func checkErrorReply(t *testing.T, w *httptest.ResponseRecorder, err error) {
	t.Helper()
	status, header, body := EncodeError(err)
	if w.Code != status || w.Body.String() != string(body) || !jsontext.Value(body).IsValid() {
		t.Errorf("answered %d %s, want %d %s", w.Code, w.Body, status, body)
	}
	if got := w.Header(); got.Get("Content-Type") != "application/json" || got.Get("Retry-After") != header.Get("Retry-After") || got.Get("Cache-Control") != "" {
		t.Errorf("header %v, want JSON and %v", got, header)
	}
}

// TestWriteStreamErrorBeforeOutput: an upstream that refuses the call is
// answered with its real status, even once its stream has opened.
func TestWriteStreamErrorBeforeOutput(t *testing.T) {
	for n := range 4 {
		w := httptest.NewRecorder()
		err := rateLimited()
		resp, got := WriteStream(w, httpStream(err, httpEvents()[:n]...), EncodeOptions{})
		if resp != nil || got != error(err) {
			t.Errorf("after %d events: returned %v, %v", n, resp, got)
		}
		checkErrorReply(t, w, err)
		if w.Code != 429 || w.Header().Get("Retry-After") != "7" {
			t.Errorf("after %d events: %d %v", n, w.Code, w.Header())
		}
	}
}

// TestWriteStreamErrorAfterOutput: once output is out the error is a frame of
// the stream, and what was delivered is returned to be billed.
func TestWriteStreamErrorAfterOutput(t *testing.T) {
	err := rateLimited()
	evs := httpEvents()[:6]
	w := httptest.NewRecorder()
	resp, got := WriteStream(w, httpStream(err, evs...), EncodeOptions{})
	if got != error(err) || resp == nil || resp.Text() != "hello" || resp.Usage != (fantasy.Usage{InputTokens: 10}) || resp.Finish != 0 {
		t.Errorf("returned %+v, %v", resp, got)
	}
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Retry-After") != "" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	var want strings.Builder
	e := NewStreamEncoder(&want, EncodeOptions{ID: "up", Model: "upstream"})
	for _, ev := range evs[1:] {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	sent := want.Len()
	if err := e.Fail(err); err != nil {
		t.Fatal(err)
	}
	if want.Len() == sent {
		t.Fatal("Fail wrote no error frame")
	}
	// Two encoders stamp their own times and item ids.
	varies := regexp.MustCompile(`"created(_at)?":\d+|msg_[0-9a-f]{32}`)
	if got, want := varies.ReplaceAllString(w.Body.String(), ""), varies.ReplaceAllString(want.String(), ""); got != want {
		t.Errorf("body:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteStreamWhole(t *testing.T) {
	want, err := fantasy.Collect(httpStream(nil, httpEvents()...))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	resp, err := WriteStream(w, httpStream(nil, httpEvents()...), EncodeOptions{})
	if err != nil || !reflect.DeepEqual(resp, want) || resp.Usage != (fantasy.Usage{InputTokens: 10, OutputTokens: 5}) {
		t.Errorf("returned %+v, %v; want %+v", resp, err, want)
	}
	if w.Code != 200 || !w.Flushed || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("%d %v, flushed %v", w.Code, w.Header(), w.Flushed)
	}
	if !strings.Contains(w.Body.String(), "hello") {
		t.Errorf("body:\n%s", w.Body)
	}
}

func TestWriteResponse(t *testing.T) {
	resp, err := fantasy.Collect(httpStream(nil, httpEvents()...))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := WriteResponse(w, resp, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || !jsontext.Value(w.Body.Bytes()).IsValid() || !strings.Contains(w.Body.String(), "hello") {
		t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
	}

	w = httptest.NewRecorder()
	if err = WriteResponse(w, nil, EncodeOptions{}); err == nil {
		t.Error("a nil response was encoded")
	}
	checkErrorReply(t, w, err)
}

func TestWriteError(t *testing.T) {
	for _, err := range []error{rateLimited(), &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: "bad"}, fantasy.ErrNoFinish} {
		w := httptest.NewRecorder()
		WriteError(w, err)
		checkErrorReply(t, w, err)
	}
}

// TestDropUnmodeled: a gateway sees what it would forward unread, and
// dropping it leaves everything decoded into fields alone.
func TestDropUnmodeled(t *testing.T) {
	decode := func(tail string) *Decoded {
		t.Helper()
		d, err := DecodeRequest([]byte(`{"model":"m","max_completion_tokens":64,"temperature":0.5,"messages":[{"role":"user","content":"hi"}]` + tail + `}`))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	const both = `,"models":["expensive"],"metadata":{"k":"v"}`
	d, metadata, clean := decode(both), decode(`,"metadata":{"k":"v"}`), decode(``)
	if got := d.Unmodeled(); !slices.Equal(got, []string{"metadata", "models"}) {
		t.Fatalf("Unmodeled() = %q", got)
	}
	if got := clean.Unmodeled(); got != nil {
		t.Errorf("Unmodeled() of a modeled request = %#v", got)
	}
	d.DropUnmodeled("metadata", "absent")
	if got := d.Unmodeled(); !slices.Equal(got, []string{"metadata"}) || !reflect.DeepEqual(d, metadata) {
		t.Errorf("kept %q in %+v, want %+v", got, d.Request, metadata.Request)
	}
	w, err := NewRequest(d.Request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := json.Marshal(w); err != nil || strings.Contains(string(body), "expensive") || !strings.Contains(string(body), `"metadata":{"k":"v"}`) {
		t.Errorf("forwards %s, %v", body, err)
	}
	d.DropUnmodeled()
	if o, _ := fantasy.OptionFor[*Options](d.Request); o == nil || o.Extra != nil {
		t.Errorf("emptied options %+v, want a nil Extra", o)
	}
	if !reflect.DeepEqual(d, clean) || reflect.DeepEqual(clean.Request.Options, []fantasy.Option{&Options{}}) {
		t.Errorf("left %+v, want %+v with typed options", d.Request, clean.Request)
	}

	for _, d := range []*Decoded{nil, {}, {Request: &fantasy.Request{}}, {Request: &fantasy.Request{Options: []fantasy.Option{(*Options)(nil)}}}} {
		d.DropUnmodeled()
		if got := d.Unmodeled(); got != nil {
			t.Errorf("Unmodeled() = %q", got)
		}
	}
}

// TestWriteStreamUsageExtraFails: usage members that are not JSON fail the
// finish; the client gets the error frame and [DONE], the caller the usage.
func TestWriteStreamUsageExtraFails(t *testing.T) {
	w := httptest.NewRecorder()
	resp, err := WriteStream(w, httpStream(nil, httpEvents()...), EncodeOptions{Usage: UsageTrailing, UsageExtra: func(fantasy.Usage) map[string]jsontext.Value {
		return map[string]jsontext.Value{"cost": jsontext.Value("{")}
	}})
	if err == nil || resp == nil || resp.Usage != (fantasy.Usage{InputTokens: 10, OutputTokens: 5}) {
		t.Errorf("returned %+v, %v", resp, err)
	}
	if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, `"error"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Errorf("%d body:\n%s", w.Code, body)
	}
}

// TestDecodeUser: user is modeled, so a gateway that drops what it does not
// model still forwards it.
func TestDecodeUser(t *testing.T) {
	decode := func(user string) (*Decoded, error) {
		return DecodeRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"user":` + user + `}`))
	}
	d, err := decode(`"u1"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Unmodeled(); got != nil {
		t.Errorf("Unmodeled() = %q", got)
	}
	d.DropUnmodeled()
	if o, _ := fantasy.OptionFor[*Options](d.Request); o == nil || o.User != "u1" {
		t.Fatalf("options %+v, want User u1", o)
	}
	w, err := NewRequest(d.Request, nil)
	if err != nil || w.User != "u1" {
		t.Errorf("forwards %+v, %v", w, err)
	}

	d, err = decode(`null`)
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := fantasy.OptionFor[*Options](d.Request); o == nil || o.User != "" || o.Extra != nil {
		t.Errorf("null user: options %+v", o)
	}
	for _, bad := range []string{`1`, `true`, `{}`, `["u1"]`} {
		_, err := decode(bad)
		fe, ok := errors.AsType[*fantasy.Error](err)
		if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "user" {
			t.Errorf("user %s: %v, want an invalid request at user", bad, err)
		}
	}
}
