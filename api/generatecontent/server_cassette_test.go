package generatecontent

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// serverCassette is one recorded generateContent interaction: its request
// body, the model in its URL path, and its reply.
type serverCassette struct {
	file         string
	interaction  int
	model        string
	body         string
	reply        string
	code         int
	streamed     bool
	sse          bool
	plainRequest bool // the client recorded it without a model in the path
}

// serverCassettes lists every recorded generateContent and
// streamGenerateContent interaction under testdata/cassettes, in file
// order.
func serverCassettes(t *testing.T) []serverCassette {
	t.Helper()
	var files []string
	for _, g := range []string{
		filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"),
		filepath.Join("..", "..", "testdata", "cassettes", "*", "*.json"),
		filepath.Join("..", "..", "testdata", "cassettes", "v2", "gemini", "*.json"),
		filepath.Join("..", "..", "testdata", "cassettes", "v1object", "*", "*", "*.json"),
	} {
		fs, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, fs...)
	}
	var out []serverCassette
	for _, file := range files {
		is, err := cassette.Load(file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for i := range is {
			in := &is[i]
			u := in.Request.URL
			var method string
			switch {
			case strings.Contains(u, ":generateContent"):
				method = "generateContent"
			case strings.Contains(u, ":streamGenerateContent"):
				method = "streamGenerateContent"
			}
			if method == "" {
				continue
			}
			c := serverCassette{
				file:        filepath.Join(filepath.Base(filepath.Dir(file)), filepath.Base(file)),
				interaction: i, body: in.Request.Body, reply: string(in.ResponseBody()), code: in.Response.Code,
				streamed: method == "streamGenerateContent", sse: strings.Contains(u, "alt=sse"),
			}
			if _, rest, ok := strings.Cut(u, "/models/"); ok {
				c.model, _, _ = strings.Cut(rest, ":")
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatal("no generateContent cassettes")
	}
	return out
}

// TestServerRequestCassettes round-trips every recorded request: the
// gateway's decode, the model from the URL path, the client's encode.
// What comes back is the recorded body, differs only as requestLosses
// pins, or was refused by the gateway as requestRefusals says; anything
// else fails.
func TestServerRequestCassettes(t *testing.T) {
	var same, lost, refused, failed int
	for _, c := range serverCassettes(t) {
		t.Run(fmt.Sprintf("%s/%d", c.file, c.interaction), func(t *testing.T) {
			req, err := DecodeRequest([]byte(c.body))
			if err != nil {
				fe, ok := err.(*fantasy.Error)
				reason := ""
				if ok {
					reason = refusalReason(fe.Param)
				}
				if !ok || fe.Kind != fantasy.ErrInvalidRequest || reason == "" {
					t.Fatalf("DecodeRequest: %v\n%s", err, c.body)
				}
				refused++
				t.Logf("refused at %q: %s", fe.Param, reason)
				return
			}
			req.Model = c.model
			once := encodeWire(t, req)
			// The re-encoded body is a fixed point whatever it looks like.
			again, err := DecodeRequest(once)
			if err != nil {
				t.Fatalf("the gateway cannot re-decode its own output: %v\n%s", err, once)
			}
			again.Model = c.model
			if twice := encodeWire(t, again); string(twice) != string(once) {
				t.Fatalf("not a fixed point\nonce  %s\ntwice %s", once, twice)
			}
			diff := strings.Join(cassette.BodyDiff([]byte(c.body), once), "\n")
			if diff == "" {
				same++
				return
			}
			// Every difference line must be one a pinned loss names.
			var names []string
			for _, line := range strings.Split(diff, "\n") {
				found := ""
				for _, l := range requestLosses {
					if l.line(line) {
						found = l.name
						break
					}
				}
				if found == "" {
					t.Errorf("unexplained difference %s\nrecorded %s\nre-encoded %s", line, c.body, once)
					failed++
					return
				}
				names = append(names, found)
			}
			lost++
			t.Logf("pinned loss %s: %s", strings.Join(names, ", "), diff)
		})
	}
	t.Logf("requests: %d identical, %d pinned losses, %d refused, %d unexplained", same, lost, refused, failed)
	if failed != 0 {
		t.Errorf("%d recorded requests re-encoded with an unexplained difference", failed)
	}
}

// requestLoss pins a difference between a recorded request body and what
// the gateway re-encodes from it. line reports whether one cassette.BodyDiff
// difference is one it names.
type requestLoss struct {
	name   string
	reason string
	line   func(diff string) bool
}

// requestLosses are the differences a gateway accepts. Each is one the API
// reads the same way, so a client's request means what it meant.
var requestLosses = []requestLoss{
	{
		"systemInstruction role",
		"the client's encoder writes a system instruction without a role; the API gives systemInstruction no role to read",
		func(line string) bool { return strings.HasPrefix(line, "$.systemInstruction.role:") },
	},
	{
		"toolConfig AUTO",
		"AUTO is the default and the client sends no toolConfig for it",
		func(line string) bool { return strings.HasPrefix(line, "$.toolConfig:") },
	},
	{
		"legacy parameters",
		"the older Schema spelling (parameters, uppercase type names) becomes the same schema as JSON Schema in parametersJsonSchema, which the API reads the same way",
		func(line string) bool {
			return strings.Contains(line, ".functionDeclarations[") &&
				(strings.HasSuffix(strings.SplitN(line, ":", 2)[0], ".parameters") || strings.HasSuffix(strings.SplitN(line, ":", 2)[0], ".parametersJsonSchema"))
		},
	},
}

// requestRefusals are the recorded requests the gateway refuses, by the
// member the error names (matched at the end of its path): each has no
// carrier in fantasy.
var requestRefusals = map[string]string{
	"functionResponse.response.result": "a function result under a key other than output or error: the object is what the model reads, and fantasy holds only a tool result's text",
}

// refusalReason is why the gateway refuses a member, "" for one it has no
// recorded reason for.
func refusalReason(param string) string {
	for suffix, reason := range requestRefusals {
		if strings.HasSuffix(param, suffix) {
			return reason
		}
	}
	return ""
}
