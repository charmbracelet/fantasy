package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

// decodeReq is the request DecodeRequest reads from body.
func decodeReq(body []byte) (*fantasy.Request, error) {
	d, err := DecodeRequest(body)
	if err != nil {
		return nil, err
	}
	return d.Request, nil
}

// extraOf is the Extra of r's own *Options, where a decoded request keeps
// the body members this package does not model.
func extraOf(r *fantasy.Request) map[string]jsontext.Value {
	if o, ok := fantasy.OptionFor[*Options](r); ok {
		return o.Extra
	}
	return nil
}

// forwarded decodes a recorded body, checks that its transport flags came
// out of it, and returns the request with the body less those flags: what a
// gateway sends on.
func forwarded(t *testing.T, body string) (*fantasy.Request, []byte, error) {
	t.Helper()
	d, err := DecodeRequest([]byte(body))
	if err != nil {
		return nil, nil, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if stream, _ := m["stream"].(bool); d.Stream != stream {
		t.Errorf("Stream %v, body says %v", d.Stream, m["stream"])
	}
	so, _ := m["stream_options"].(map[string]any)
	if usage, _ := so["include_usage"].(bool); d.IncludeUsage != usage {
		t.Errorf("IncludeUsage %v, body says %v", d.IncludeUsage, so)
	}
	delete(m, "stream")
	delete(m, "stream_options")
	rest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return d.Request, rest, nil
}

// TestDecodedTransportFlags: stream and stream_options say how to answer the
// client; they are typed on Decoded and never forwarded.
func TestDecodedTransportFlags(t *testing.T) {
	const base = `{"model":"m","messages":[{"role":"user","content":"hi"}]`
	for _, tc := range []struct {
		tail   string
		stream bool
		usage  bool
		param  string // the member an invalid value is refused at
	}{
		{tail: ``},
		{tail: `,"stream":true`, stream: true},
		{tail: `,"stream":false`},
		{tail: `,"stream":null`},
		{tail: `,"stream":"yes"`, param: "stream"},
		{tail: `,"stream":true,"stream_options":{"include_usage":true,"include_obfuscation":false}`, stream: true, usage: true},
		{tail: `,"stream":true,"stream_options":{"include_usage":null}`, stream: true},
		{tail: `,"stream_options":null`},
		{tail: `,"stream_options":true`, param: "stream_options"},
		{tail: `,"stream_options":{"include_usage":1}`, param: "stream_options.include_usage"},
		{tail: `,"stream_options":{"include_usage":true,"include_usage":false}`, param: "stream_options"},
	} {
		d, err := DecodeRequest([]byte(base + tc.tail + `}`))
		if tc.param != "" {
			if fe, ok := err.(*fantasy.Error); !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != tc.param {
				t.Errorf("%s: got %v, want ErrInvalidRequest at %q", tc.tail, err, tc.param)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.tail, err)
		}
		if d.Stream != tc.stream || d.IncludeUsage != tc.usage || len(extraOf(d.Request)) != 0 {
			t.Errorf("%s: decoded %+v, extra %v", tc.tail, d, extraOf(d.Request))
		}
	}
}
