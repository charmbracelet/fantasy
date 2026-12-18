package cassette

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
