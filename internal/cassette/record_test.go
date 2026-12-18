package cassette

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestRecordRoundTrip guards against text bodies replaying empty: json v2
// writes a nil []byte as "", which once shadowed the text body.
func TestRecordRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"ping\"}\n\n")
	}))
	defer srv.Close()
	rec := &Recorder{}
	resp, err := (&http.Client{Transport: rec}).Post(srv.URL, "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := rec.Save(path); err != nil {
		t.Fatal(err)
	}
	is, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(is[0].ResponseBody()); got != "data: {\"type\":\"ping\"}\n\n" {
		t.Errorf("response body %q", got)
	}
	if is[0].Request.Body != `{"a":1}` || len(is[0].Request.Body64) != 0 || len(is[0].Response.Body64) != 0 {
		t.Errorf("request %+v", is[0].Request)
	}
	replayed, err := NewReplayer(is).RoundTrip(httptest.NewRequest("POST", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(replayed.Body); len(b) == 0 {
		t.Error("replay returned an empty body")
	}
}

func TestScrub(t *testing.T) {
	h := http.Header{"Authorization": {"Bearer x"}, "Chatgpt-Account-Id": {"acct"}, "Originator": {"crush"}}
	h.Set("chatgpt-account-id", "acct")
	got := Scrub(h)
	if len(got) != 1 || got["Originator"] == nil {
		t.Errorf("scrubbed %v", got)
	}
}

func TestRedact(t *testing.T) {
	names := []string{"safety_identifier", "user"}
	for in, want := range map[string]string{
		`{"safety_identifier":"user-abc","x":1}`:                              `{"safety_identifier":"redacted","x":1}`,
		`{"safety_identifier" : "a\"b\\", "user":null}`:                       `{"safety_identifier" : "redacted", "user":null}`,
		"data: {\"response\":{\"user\":\"u\"}}\n\ndata: {\"user\":\"v\"}\n\n": "data: {\"response\":{\"user\":\"redacted\"}}\n\ndata: {\"user\":\"redacted\"}\n\n",
		`{"text":"\"user\": \"keep\"","a":"\\","user":"x"}`:                   `{"text":"\"user\": \"keep\"","a":"\\","user":"redacted"}`,
		`["user","safety_identifier"]`:                                        `["user","safety_identifier"]`,
		`{"safety\u005fidentifier":"user-secret","u\u0073er" : "x"}`:          `{"safety\u005fidentifier":"redacted","u\u0073er" : "redacted"}`,
		"event: e\ndata: {\"a\":{\"us\\u0065r\":\"x\"}}\r\n\ndata: [DONE]\n":  "event: e\ndata: {\"a\":{\"us\\u0065r\":\"redacted\"}}\r\n\ndata: [DONE]\n",
		"{\n  \"user\": \"x\",\n  \"k\": [1, {\"user\": \"y\"}]\n}":           "{\n  \"user\": \"redacted\",\n  \"k\": [1, {\"user\": \"redacted\"}]\n}",
		`{"user":{"user":"x"}}`:                                               `{"user":{"user":"redacted"}}`,
	} {
		if got := string(Redact([]byte(in), names)); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestRecorderRedacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"safety_identifier":"user-secret"}`)
	}))
	defer srv.Close()
	rec := &Recorder{}
	resp, err := (&http.Client{Transport: rec}).Post(srv.URL, "application/json", strings.NewReader(`{"safety_identifier":"mine"}`))
	if err != nil {
		t.Fatal(err)
	}
	live, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	in := rec.interactions[0]
	if in.Response.Body != `{"safety_identifier":"redacted"}` || in.Request.Body != `{"safety_identifier":"mine"}` || string(live) != `{"safety_identifier":"user-secret"}` {
		t.Errorf("recorded %q / %q, live %q", in.Response.Body, in.Request.Body, live)
	}
}

// FuzzRedact checks Redact against a reflective walk on valid JSON.
func FuzzRedact(f *testing.F) {
	for _, s := range []string{`{"user":"x","a":{"user":"y"},"b":["user",{"user":null}]}`, `{"t":"\\","user":"z"}`, `{"user" :"\u0041"}`, `{"us\u0065r":"x","\u0075ser":"y"}`, "data: {\"u\\u0073er\":\"z\"}\n\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		var want any
		if json.Unmarshal(in, &want, jsontext.AllowDuplicateNames(true)) != nil {
			return
		}
		var walk func(any) any
		walk = func(v any) any {
			switch v := v.(type) {
			case map[string]any:
				for k, x := range v {
					if _, ok := x.(string); ok && k == "user" {
						v[k] = "redacted"
					} else {
						v[k] = walk(x)
					}
				}
			case []any:
				for i := range v {
					v[i] = walk(v[i])
				}
			}
			return v
		}
		want = walk(want)
		out := Redact(append([]byte(nil), in...), []string{"user"})
		var got any
		if err := json.Unmarshal(out, &got, jsontext.AllowDuplicateNames(true)); err != nil {
			t.Fatalf("%s -> invalid %s: %v", in, out, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s -> %s", in, out)
		}
		// SSE framing around a one-line value redacts the same way.
		if !bytes.ContainsAny(in, "\r\n") {
			sse := Redact([]byte("event: x\ndata: "+string(in)+"\n\n"), []string{"user"})
			if want := "event: x\ndata: " + string(out) + "\n\n"; string(sse) != want {
				t.Fatalf("sse %q, want %q", sse, want)
			}
		}
	})
}
