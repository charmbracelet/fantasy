package cassette

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// cassettes returns every recorded cassette, at any depth.
func cassettes(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir("../../testdata/cassettes", func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".json") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestLoadAll(t *testing.T) {
	files := cassettes(t)
	if len(files) < 100 {
		t.Fatalf("found %d cassettes", len(files))
	}
	streams := 0
	for _, f := range files {
		is, err := Load(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for i := range is {
			if is[i].IsStream() {
				streams++
			}
		}
	}
	if streams == 0 {
		t.Fatal("no streaming interactions found")
	}
}

func TestBinaryBodies(t *testing.T) {
	is, err := Load("../../testdata/cassettes/TestBedrockBasicAuth/simple_streaming.json")
	if err != nil {
		t.Skip(err)
	}
	b := is[0].ResponseBody()
	if len(b) < 16 || b[0] != 0 {
		t.Fatalf("eventstream body looks wrong: % x", b[:min(16, len(b))])
	}
}

var awsKey = regexp.MustCompile(`(?:^|[^A-Za-z0-9+/])(?:AKIA|ASIA)[0-9A-Z]{16}(?:$|[^A-Za-z0-9+/])|ABSK[A-Za-z0-9+/=]{40,}|AIza[0-9A-Za-z_-]{35}`)

// TestNoSecrets fails if a recorded cassette contains something that looks
// like a credential.
func TestNoSecrets(t *testing.T) {
	for _, f := range cassettes(t) {
		if strings.ContainsAny(filepath.Base(f), `:*?"<>|`) {
			t.Errorf("%s: name is not portable", f)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range []string{"sk-ant-api", "sk-proj-", `"Authorization"`, `"X-Api-Key"`, `"X-Goog-Api-Key"`, `"Chatgpt-Account-Id"`, "Bearer "} {
			if bytes.Contains(b, []byte(needle)) {
				t.Errorf("%s contains %q", f, needle)
			}
		}
		// AWS key ids and Bedrock API keys; anchored so base64 payloads that
		// happen to contain "AKIA" don't trip it.
		if m := awsKey.Find(b); m != nil {
			t.Errorf("%s contains an AWS credential %.8s…", f, m)
		}
	}
}

// TestRecordReplay checks a recorded text body replays intact: an empty
// body_base64 must not shadow it.
func TestRecordReplay(t *testing.T) {
	rec := &Recorder{Next: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Header: http.Header{"Authorization": {"secret"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"nope"}}`)), Request: r}, nil
	})}
	req, _ := http.NewRequest("POST", "https://x/y", strings.NewReader(`{"a":1}`))
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := rec.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := rec.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("body_base64")) {
		t.Fatalf("recording %s", raw)
	}
	is, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(is[0].ResponseBody()); got != `{"error":{"message":"nope"}}` {
		t.Fatalf("replayed %q", got)
	}
	// Recordings made before the fix carry "body_base64":"".
	is[0].Response.Body64 = []byte{}
	if len(is[0].ResponseBody()) == 0 {
		t.Fatal("empty body_base64 shadows body")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
