package brotli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"go/build"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2/transport"
)

// corpus returns real files to feed conversations as tool results: this
// repo's Go sources and recorded LLM cassettes, then the Go standard
// library for volume.
func corpus(t testing.TB, limit int) [][]byte {
	t.Helper()
	var out [][]byte
	total := 0
	walk := func(root string, exts ...string) {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || total >= limit {
				return filepath.SkipDir
			}
			for _, e := range exts {
				if !d.IsDir() && strings.HasSuffix(p, e) {
					if b, err := os.ReadFile(p); err == nil && len(b) < 256<<10 {
						out = append(out, b)
						total += len(b)
					}
				}
			}
			return nil
		})
	}
	walk("../..", ".go", ".json")
	walk(filepath.Join(build.Default.GOROOT, "src"), ".go")
	if total < limit {
		t.Skipf("corpus only %d bytes", total)
	}
	return out
}

// systemPrompt is shared by every conversation, like an agent's system
// prompt and tool definitions, so prefix matching has to tell them apart.
var systemPrompt = strings.Repeat("You are Crush, a coding agent. Use the tools to read and edit files. ", 600)

// conversation builds the request body of each agent step: the whole
// history so far, re-sent every time.
type conversation struct {
	name  string
	msgs  []byte
	files [][]byte
	next  int
}

func newConversation(name string, files [][]byte) *conversation {
	sys, _ := json.Marshal(systemPrompt)
	return &conversation{
		name:  name,
		msgs:  []byte(`{"model":"claude-sonnet-4","max_tokens":8192,"stream":true,"system":` + string(sys) + `,"messages":[{"role":"user","content":"` + name + `: refactor the providers"}`),
		files: files,
	}
}

// step appends one tool round trip and returns a fresh body.
func (c *conversation) step() []byte {
	f := c.files[c.next%len(c.files)]
	c.next++
	a, _ := json.Marshal(map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": c.name + "_" + string(rune('a'+c.next%26)), "name": "view", "input": map[string]any{"file": c.next}}}})
	u, _ := json.Marshal(map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": c.name, "content": string(f)}}})
	c.msgs = append(append(append(append(c.msgs, ','), a...), ','), u...)
	body := make([]byte, 0, len(c.msgs)+2)
	return append(append(body, c.msgs...), "]}"...)
}

// wireLog records what reached the server before decoding.
type wireLog struct {
	mu      sync.Mutex
	reqs    []wireReq
	storeMu sync.Mutex
	store   *MemoryStore
}

// restart empties the server's dictionary store.
func (l *wireLog) restart() {
	l.storeMu.Lock()
	l.store = NewMemoryStore(1<<30, 0)
	l.storeMu.Unlock()
}

func (l *wireLog) currentStore() DictStore {
	l.storeMu.Lock()
	defer l.storeMu.Unlock()
	return l.store
}

type wireReq struct {
	encoding, dict string
	wire           int
	status         int
}

func (l *wireLog) last(n int) []wireReq {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]wireReq(nil), l.reqs[max(0, len(l.reqs)-n):]...)
}

// echoServer runs DecodeRequests in front of a handler that answers with
// the SHA-256 of the body it saw. outer, if set, sees the raw request.
func echoServer(t testing.TB, log *wireLog, outer func(r *http.Request, raw []byte)) *httptest.Server {
	t.Helper()
	log.restart()
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(b)
		w.Write(sum[:])
	}), storeFunc(log.currentStore), Options{Scope: testScope})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if outer != nil {
			outer(r, raw)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		wr := wireReq{r.Header.Get("Content-Encoding"), r.Header.Get(HeaderAvailable), len(raw), 0}
		h.ServeHTTP(rec, r)
		wr.status = rec.status
		log.mu.Lock()
		log.reqs = append(log.reqs, wr)
		log.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testScope(*http.Request) string { return "acct" }

// storeFunc lets a test swap the server's store, simulating a restart.
type storeFunc func() DictStore

func (f storeFunc) Get(k DictKey) ([]byte, bool) { return f().Get(k) }
func (f storeFunc) Put(k DictKey, d []byte) bool { return f().Put(k, d) }

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func post(t testing.TB, c *transport.Client, body []byte) {
	t.Helper()
	resp, err := c.Post(t.Context(), "test", "/", body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	want := sha256.Sum256(body)
	if string(got) != string(want[:]) {
		t.Fatalf("server decoded a different body")
	}
}
