package servercodec_test

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
)

// logEncoder writes the name of each call, and refuses the event kind bad.
type logEncoder struct {
	w     io.Writer
	bad   fantasy.EventKind
	usage []fantasy.Usage
}

var errRefused = errors.New("refused")

func (e *logEncoder) Event(ev fantasy.Event) error {
	if ev.Kind == e.bad {
		return errRefused
	}
	if ev.Usage != nil {
		e.usage = append(e.usage, *ev.Usage)
	}
	_, err := fmt.Fprintln(e.w, ev.Kind)
	return err
}

func (e *logEncoder) Fail(err error) error {
	_, werr := fmt.Fprintln(e.w, "fail:", err)
	return werr
}

var errUpstream = errors.New("upstream")

// streamOf yields evs and then err, when set.
func streamOf(err error, evs ...fantasy.Event) iter.Seq2[fantasy.Event, error] {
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

func usageEvent(u fantasy.Usage) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventUsage, Usage: &u}
}

func TestWriteStream(t *testing.T) {
	startAs := func(id string) fantasy.Event {
		return fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: id}}
	}
	start := startAs("r")
	open := fantasy.Event{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}}
	delta := fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "hi"}
	text := fantasy.TextPart("hi")
	end := fantasy.Event{Kind: fantasy.EventPartEnd, Part: &text}
	finish := fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}
	ping := fantasy.Event{Kind: fantasy.EventKeepalive}
	in, more, out := usageEvent(fantasy.Usage{InputTokens: 10}), usageEvent(fantasy.Usage{InputTokens: 12, CacheReadTokens: 3}), usageEvent(fantasy.Usage{OutputTokens: 5})

	for _, tc := range []struct {
		name   string
		stream iter.Seq2[fantasy.Event, error]
		bad    fantasy.EventKind
		status int // http.StatusTeapot is writeErr's
		body   string
		err    error
		id     string
		usage  fantasy.Usage
		text   string
		sent   []fantasy.Usage // the usage events the encoder got
	}{
		{name: "whole reply", stream: streamOf(nil, ping, start, in, ping, more, open, delta, ping, end, out, finish), status: 200,
			body: "start\nusage\npart_start\ntext_delta\nkeepalive\npart_end\nusage\nfinish\n", id: "r", text: "hi",
			usage: fantasy.Usage{InputTokens: 12, CacheReadTokens: 3, OutputTokens: 5},
			sent:  []fantasy.Usage{{InputTokens: 12, CacheReadTokens: 3}, {OutputTokens: 5}}},
		{name: "finish is output", stream: streamOf(nil, start, finish), status: 200, body: "start\nfinish\n", id: "r"},
		{name: "no start", stream: streamOf(nil, delta, finish), status: 200, body: "text_delta\nfinish\n"},
		{name: "error first", stream: streamOf(errUpstream), status: http.StatusTeapot, body: "upstream", err: errUpstream},
		{name: "error after start, usage and pings", stream: streamOf(errUpstream, ping, start, ping, in, ping), status: http.StatusTeapot, body: "upstream", err: errUpstream},
		{name: "error after output", stream: streamOf(errUpstream, start, in, open, delta, end), status: 200,
			body: "start\nusage\npart_start\ntext_delta\npart_end\nfail: upstream\n", err: errUpstream, id: "r", text: "hi",
			usage: fantasy.Usage{InputTokens: 10}, sent: []fantasy.Usage{{InputTokens: 10}}},
		{name: "empty stream", stream: streamOf(nil), status: http.StatusTeapot, body: fantasy.ErrNoFinish.Error(), err: fantasy.ErrNoFinish},
		{name: "cut before output", stream: streamOf(nil, start, in), status: http.StatusTeapot, body: fantasy.ErrNoFinish.Error(), err: fantasy.ErrNoFinish},
		{name: "cut after output", stream: streamOf(nil, start, delta), status: 200,
			body: "start\ntext_delta\nfail: " + fantasy.ErrNoFinish.Error() + "\n", err: fantasy.ErrNoFinish, id: "r"},
		{name: "restart before output", stream: streamOf(nil, startAs("a"), in, start, out, delta, finish), status: 200,
			body: "start\nusage\ntext_delta\nfinish\n", id: "r", usage: fantasy.Usage{OutputTokens: 5}, sent: []fantasy.Usage{{OutputTokens: 5}}},
		{name: "restart after output keeps usage", stream: streamOf(nil, start, in, delta, startAs("b"), out, finish), status: 200,
			body: "start\nusage\ntext_delta\nstart\nusage\nfinish\n", id: "b", usage: fantasy.Usage{InputTokens: 10, OutputTokens: 5},
			sent: []fantasy.Usage{{InputTokens: 10}, {OutputTokens: 5}}},
		{name: "error after two restarts keeps usage", stream: streamOf(errUpstream, start, in, delta, startAs("b"), out, startAs("c"), out), status: 200,
			body: "start\nusage\ntext_delta\nstart\nusage\nstart\nusage\nfail: upstream\n", err: errUpstream, id: "c",
			usage: fantasy.Usage{InputTokens: 10, OutputTokens: 10},
			sent:  []fantasy.Usage{{InputTokens: 10}, {OutputTokens: 5}, {OutputTokens: 5}}},
		{name: "first start after output counts once", stream: streamOf(nil, in, delta, start, finish), status: 200,
			body: "usage\ntext_delta\nstart\nfinish\n", id: "r", usage: fantasy.Usage{InputTokens: 10}, sent: []fantasy.Usage{{InputTokens: 10}}},
		{name: "encoder refuses a held event", stream: streamOf(nil, start, delta, finish), bad: fantasy.EventStart, status: 200,
			body: "fail: refused\n", err: errRefused, id: "r"},
		{name: "encoder refuses an event", stream: streamOf(nil, start, delta, end, out, finish), bad: fantasy.EventUsage, status: 200,
			body: "start\ntext_delta\npart_end\nfail: refused\n", err: errRefused, id: "r", text: "hi", usage: fantasy.Usage{OutputTokens: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			enc := &logEncoder{bad: tc.bad}
			made := 0
			resp, err := servercodec.WriteStream(w, servercodec.ContentTypeSSE, tc.stream, func(w io.Writer) servercodec.Encoder {
				made++
				enc.w = w
				return enc
			}, func(w http.ResponseWriter, err error) {
				http.Error(w, err.Error(), http.StatusTeapot)
			})
			body := w.Body.String()
			if tc.status == http.StatusTeapot {
				tc.body += "\n" // http.Error's
			}
			if err != tc.err || w.Code != tc.status || body != tc.body {
				t.Errorf("err %v, status %d, body:\n%s\nwant err %v, status %d, body:\n%s", err, w.Code, body, tc.err, tc.status, tc.body)
			}
			if tc.status != 200 {
				if resp != nil || made != 0 || w.Header().Get("Cache-Control") != "" {
					t.Errorf("before output: response %v, %d encoders, header %v", resp, made, w.Header())
				}
				return
			}
			if made != 1 || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Cache-Control") != "no-cache" {
				t.Errorf("%d encoders, header %v", made, w.Header())
			}
			if resp == nil {
				t.Fatal("no response")
			}
			if resp.Info.ID != tc.id || resp.Usage != tc.usage || resp.Text() != tc.text {
				t.Errorf("response %+v", resp)
			}
			if !reflect.DeepEqual(enc.usage, tc.sent) {
				t.Errorf("usage events %+v, want %+v", enc.usage, tc.sent)
			}
		})
	}
}

// TestWriteStreamHeldUsageCopied: usage is merged as it comes, so a model
// that reuses its Usage changes nothing it already reported.
func TestWriteStreamHeldUsageCopied(t *testing.T) {
	var u fantasy.Usage
	stream := func(yield func(fantasy.Event, error) bool) {
		u.InputTokens = 7
		if !yield(fantasy.Event{Kind: fantasy.EventUsage, Usage: &u}, nil) {
			return
		}
		u.InputTokens = 99
		yield(fantasy.Event{Kind: fantasy.EventFinish}, nil)
	}
	resp, err := servercodec.WriteStream(httptest.NewRecorder(), "x/y", stream, func(w io.Writer) servercodec.Encoder { return &logEncoder{w: w} }, nil)
	if err != nil || resp.Usage.InputTokens != 7 {
		t.Errorf("%+v, %v", resp, err)
	}
}

// goneWriter is a client that hung up: every write fails.
type goneWriter struct{ *httptest.ResponseRecorder }

func (goneWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// TestWriteStreamClientGone: a failed write stops the upstream, and what it
// had produced is still returned to be billed.
func TestWriteStreamClientGone(t *testing.T) {
	pulled := 0
	stream := func(yield func(fantasy.Event, error) bool) {
		for {
			pulled++
			if !yield(usageEvent(fantasy.Usage{OutputTokens: int64(pulled)}), nil) || !yield(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}, nil) {
				return
			}
		}
	}
	w := goneWriter{httptest.NewRecorder()}
	resp, err := servercodec.WriteStream(w, "x/y", stream, func(w io.Writer) servercodec.Encoder { return &logEncoder{w: w} }, nil)
	if !errors.Is(err, io.ErrClosedPipe) || resp == nil || resp.Usage.OutputTokens != 1 || pulled != 1 {
		t.Errorf("%+v, %v after %d rounds", resp, err, pulled)
	}
	if got := w.Header(); got.Get("Content-Type") != "x/y" || got.Get("Cache-Control") != "" {
		t.Errorf("header %v: Cache-Control is for SSE", got)
	}
}

func TestWriteJSON(t *testing.T) {
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Kept", "1")
	if err := servercodec.WriteJSON(w, 429, http.Header{"Retry-After": {"7"}}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	want := http.Header{"Content-Type": {"application/json"}, "X-Kept": {"1"}, "Retry-After": {"7"}}
	if w.Code != 429 || w.Body.String() != `{}` || !reflect.DeepEqual(w.Header(), want) {
		t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	if err := servercodec.WriteJSON(goneWriter{w}, 200, nil, nil); err != io.ErrClosedPipe {
		t.Errorf("write error %v", err)
	}
}

func TestExtra(t *testing.T) {
	if got := servercodec.ExtraKeys(nil); got != nil {
		t.Errorf("keys of nil: %#v", got)
	}
	if got := servercodec.ExtraKeys(map[string]jsontext.Value{}); got != nil {
		t.Errorf("keys of an empty map: %#v", got)
	}
	extra := map[string]jsontext.Value{"b": nil, "a": nil, "c": nil}
	if got := servercodec.ExtraKeys(extra); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("keys %v", got)
	}
	servercodec.DropExtra(&extra, []string{"b", "absent"})
	if got := servercodec.ExtraKeys(extra); !slices.Equal(got, []string{"b"}) {
		t.Errorf("kept %v", got)
	}
	servercodec.DropExtra(&extra, nil)
	if extra != nil {
		t.Errorf("emptied map is %#v, want nil", extra)
	}
	servercodec.DropExtra(&extra, nil)
}
