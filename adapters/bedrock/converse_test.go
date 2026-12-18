package bedrock

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
)

func converseFrame(typ, payload string) []byte {
	return frame([]hdr{str(":event-type", typ), str(":content-type", "application/json"), str(":message-type", "event")}, []byte(payload))
}

// converseBody is a live Converse stream (padding shortened) in eventstream
// frames.
func converseBody(extra ...[]byte) []byte {
	var b []byte
	for _, f := range [][2]string{
		{"messageStart", `{"p":"abcdefghijklmn","role":"assistant"}`},
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello"},"p":"abcdefghijklmnopqrstuvw"}`},
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"! How can I assist"},"p":"abcdefghijklmnopqrstuvwxyzABCD"}`},
		{"contentBlockStop", `{"contentBlockIndex":0,"p":"abcdefghijklm"}`},
		{"messageStop", `{"p":"ab","stopReason":"max_tokens"}`},
	} {
		b = append(b, converseFrame(f[0], f[1])...)
	}
	for _, x := range extra {
		b = append(b, x...)
	}
	return b
}

func TestEventDecoder(t *testing.T) {
	d := NewEventDecoder(bytes.NewReader(converseBody()))
	var types, data []string
	for d.Next() {
		types = append(types, string(d.Event()))
		data = append(data, string(d.Data()))
	}
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(types, ","); got != "messageStart,contentBlockDelta,contentBlockDelta,contentBlockStop,messageStop" {
		t.Fatal(got)
	}
	if data[1] != `{"contentBlockIndex":0,"delta":{"text":"Hello"},"p":"abcdefghijklmnopqrstuvw"}` {
		t.Fatal(data[1])
	}
	// The InvokeModel decoder still skips non-chunk events.
	if d := NewDecoder(bytes.NewReader(converseBody())); d.Next() || d.Err() != nil {
		t.Fatalf("chunk decoder yielded %q (%v)", d.Data(), d.Err())
	}
}

func TestNewConverse(t *testing.T) {
	meta := converseFrame("metadata", `{"metrics":{"latencyMs":546},"p":"a","usage":{"inputTokens":2,"outputTokens":20,"serverToolUsage":{},"totalTokens":22}}`)
	var path string
	c := NewConverse("eu-west-1", APIKey("k"))
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		path = r.URL.Host + r.URL.EscapedPath()
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}, "X-Amzn-Requestid": {"rid"}},
			Body: io.NopCloser(bytes.NewReader(converseBody(meta))), Request: r}, nil
	})}
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "us.amazon.nova-micro-v1:0", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if path != "bedrock-runtime.eu-west-1.amazonaws.com/model/us.amazon.nova-micro-v1%3A0/converse-stream" {
		t.Fatal(path)
	}
	if r.Text() != "Hello! How can I assist" || r.Finish != fantasy.FinishLength || r.Usage.OutputTokens != 20 || r.Info.ID != "rid" {
		t.Fatalf("%+v", r)
	}
}

func TestNewConverseErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header http.Header
		body   []byte
		kind   fantasy.ErrorKind
	}{
		{"throttling exception mid-stream", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
			converseBody(exceptionFrame("throttlingException", `{"message":"Too many requests"}`)), fantasy.ErrRateLimit},
		{"model stream error", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
			converseBody(exceptionFrame("modelStreamErrorException", `{"message":"Model produced invalid sequence as part of ToolUse."}`)), fantasy.ErrTransient},
		{"validation overflow", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
			exceptionFrame("validationException", `{"message":"Input is too long for requested model."}`), fantasy.ErrContextOverflow},
		{"truncated frame", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
			converseBody()[:40], fantasy.ErrTransient},
		{"no metadata is fine", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, converseBody(), 0},
		{"unknown model", 400, http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
			[]byte(`{"message":"The provided model identifier is invalid."}`), fantasy.ErrInvalidRequest},
		{"legacy model", 404, http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"ResourceNotFoundException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
			[]byte(`{"message":"Access denied. This Model is marked by provider as Legacy"}`), fantasy.ErrNotFound},
		{"bad key", 403, http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"AccessDeniedException:x"}},
			[]byte(`{"Message":"Invalid API Key format"}`), fantasy.ErrAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewConverse("us-east-1", APIKey("k"))
			c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				r.Body.Close()
				return &http.Response{StatusCode: tc.status, Header: tc.header, Body: io.NopCloser(bytes.NewReader(tc.body)), Request: r}, nil
			})}
			r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
			if tc.kind == 0 {
				if err != nil || r.Text() == "" {
					t.Fatal(err)
				}
				return
			}
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != tc.kind || (fe.Message == "" && fe.Cause == nil) || fe.API != converse.API {
				t.Fatalf("%#v", err)
			}
		})
	}
}

// FuzzEventDecoder: raw mode never yields more payload than it read and
// fails only with *fantasy.Error.
func FuzzEventDecoder(f *testing.F) {
	f.Add(converseBody())
	f.Add(converseBody(exceptionFrame("throttlingException", `{"message":"m"}`)))
	f.Add(rawFrame(nil, nil))
	f.Fuzz(func(t *testing.T, b []byte) {
		d := NewEventDecoder(bytes.NewReader(b))
		n := 0
		for d.Next() {
			n += len(d.Data()) + len(d.Event())
		}
		if err := d.Err(); err != nil {
			if _, ok := errors.AsType[*fantasy.Error](err); !ok {
				t.Fatalf("non-fantasy error %T", err)
			}
		}
		if n > len(b) {
			t.Fatalf("decoded %d bytes from %d", n, len(b))
		}
	})
}

// BenchmarkConverseStream is the whole client path over a 5000-delta
// eventstream: transport, raw decoder, payload decoding and the converse
// event machine.
func BenchmarkConverseStream(b *testing.B) {
	const n = 5000
	body := converseFrame("messageStart", `{"p":"abcdefghijklmn","role":"assistant"}`)
	for range n {
		body = append(body, converseFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello there, a few words of text"},"p":"abcdefghijklmnopqrstuvw"}`)...)
	}
	body = append(body, converseFrame("contentBlockStop", `{"contentBlockIndex":0,"p":"abcdefghijklm"}`)...)
	body = append(body, converseFrame("messageStop", `{"p":"ab","stopReason":"end_turn"}`)...)
	body = append(body, converseFrame("metadata", `{"usage":{"inputTokens":2,"outputTokens":5000,"totalTokens":5002}}`)...)
	c := NewConverse("us-east-1", APIKey("k"))
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
	req := &fantasy.Request{Model: "us.amazon.nova-micro-v1:0", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		deltas := 0
		for ev, err := range c.Stream(b.Context(), req) {
			if err != nil {
				b.Fatal(err)
			}
			if ev.Kind == fantasy.EventTextDelta {
				deltas++
			}
		}
		if deltas != n {
			b.Fatal(deltas)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/delta")
}
