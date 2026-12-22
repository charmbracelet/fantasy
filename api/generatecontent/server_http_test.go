package generatecontent

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"iter"
	"net/http/httptest"
	"reflect"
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
	if got, want := w.Body.String(), want.String(); got != want {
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
		d, err := DecodeRequest(testModel, []byte(`{"cachedContent":"cachedContents/c","generationConfig":{"temperature":0.5},"contents":[{"role":"user","parts":[{"text":"hi"}]}]`+tail+`}`))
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

// TestWriteStreamJSONArray: without alt=sse the reply is one JSON array, and
// one that failed midway is still a whole one.
func TestWriteStreamJSONArray(t *testing.T) {
	opts := EncodeOptions{JSONArray: true}
	for _, tc := range []struct {
		err error
		n   int
	}{{nil, 8}, {rateLimited(), 6}} {
		w := httptest.NewRecorder()
		if _, err := WriteStream(w, httpStream(tc.err, httpEvents()[:tc.n]...), opts); err != tc.err {
			t.Errorf("returned %v, want %v", err, tc.err)
		}
		if h := w.Header(); w.Code != 200 || h.Get("Content-Type") != "application/json" || h.Get("Cache-Control") != "" {
			t.Errorf("%d %v", w.Code, h)
		}
		body := jsontext.Value(w.Body.Bytes())
		if body.Kind() != '[' || !body.IsValid() || strings.Contains(string(body), `"error"`) != (tc.err != nil) {
			t.Errorf("body: %s", body)
		}
	}

	w := httptest.NewRecorder()
	err := rateLimited()
	if _, got := WriteStream(w, httpStream(err, httpEvents()[:3]...), opts); got != error(err) {
		t.Errorf("returned %v", got)
	}
	checkErrorReply(t, w, err)
}

// TestDropUnmodeledRawConfig: a generationConfig kept raw is dropped whole,
// and the settings of it that Request holds are still sent.
func TestDropUnmodeledRawConfig(t *testing.T) {
	d, err := DecodeRequest(testModel, []byte(`{"generationConfig":{"temperature":0.5,"seed":3},"tools":[{"googleSearch":{}}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Unmodeled(); !slices.Equal(got, []string{"generationConfig"}) {
		t.Fatalf("Unmodeled() = %q", got)
	}
	d.DropUnmodeled()
	w, err := NewRequest(d.Request, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(w)
	if err != nil || strings.Contains(string(body), "seed") || !strings.Contains(string(body), `"temperature":0.5`) || !strings.Contains(string(body), "googleSearch") {
		t.Errorf("forwards %s, %v", body, err)
	}
}

// TestWriteStreamInvalidEventAfterOutput: an event that breaks the stream
// contract once output is out still ends the reply with an error frame, and
// the array framing is closed.
func TestWriteStreamInvalidEventAfterOutput(t *testing.T) {
	evs := append(httpEvents()[:5:5], httpEvents()[3], httpEvents()[7]) // the part starts twice
	for _, array := range []bool{false, true} {
		w := httptest.NewRecorder()
		resp, err := WriteStream(w, httpStream(nil, evs...), EncodeOptions{JSONArray: array})
		if fantasy.KindOf(err) != fantasy.ErrInvalidRequest || resp == nil || resp.Usage != (fantasy.Usage{InputTokens: 10}) {
			t.Errorf("array=%v: returned %+v, %v", array, resp, err)
		}
		body := w.Body.String()
		hello, failed := strings.Index(body, "hello"), strings.Index(body, `"error"`)
		if w.Code != 200 || hello < 0 || failed < hello {
			t.Errorf("array=%v: %d, no error frame after the output:\n%s", array, w.Code, body)
		}
		if v := jsontext.Value(body); array && (v.Kind() != '[' || !v.IsValid()) {
			t.Errorf("the array is not closed:\n%s", body)
		}
	}
}
