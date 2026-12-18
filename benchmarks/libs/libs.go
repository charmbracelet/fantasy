// Package libs defines how the harness talks to each library: every
// library sits behind the same three calls, so every workload feeds them
// identical inputs. The adapters live in subpackages (one per library, so
// a binary can link exactly one); package all lists them.
package libs

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"

	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Roles, as they appear in benchmark names (role=v2 and so on).
const (
	RoleV2    = "v2"    // fantasy v2, this repository
	RoleV1    = "v1"    // fantasy v1, charm.land/fantasy
	RoleSDK   = "sdk"   // the provider's official Go SDK
	RoleFloor = "floor" // net/http alone, no parsing
)

// Client is one library configured against a server.
type Client interface {
	// Tools converts tool definitions to the library's types. Apps do it
	// once, so the harness does it outside every measured loop.
	Tools(tools []bf.Tool) any
	// Build converts the conversation to the library's request type,
	// with tools from Tools.
	Build(c *bf.Conv, tools any) any
	// Send streams req and assembles the result the way a user of the
	// library would. first runs once, at the first content delta.
	Send(ctx context.Context, req any, first func()) (bf.Result, error)
}

// Lib is one library under test for one wire API (a benchfixture API).
type Lib struct {
	Name, API, Role string
	// New configures the library against base, the server root (e.g.
	// http://127.0.0.1:1234), sending through hc.
	New func(base string, hc *http.Client) Client
}

// Key is the benchmark sub-name: api=<api>/role=<role>.
func (l Lib) Key() string { return "api=" + l.API + "/role=" + l.Role }

// Once calls F the first time Do runs.
type Once struct {
	F    func()
	done bool
}

// Do runs F unless it already ran.
func (o *Once) Do() {
	if !o.done {
		o.done = true
		if o.F != nil {
			o.F()
		}
	}
}

// Redirect returns a client that sends every request to base's scheme and
// host, keeping the path: for SDKs that build their own endpoint URLs.
func Redirect(base string, hc *http.Client) *http.Client {
	u, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c := *hc
	c.Transport = redirect{u, next}
	return &c
}

type redirect struct {
	to   *url.URL
	next http.RoundTripper
}

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host, req.Host = r.to.Scheme, r.to.Host, r.to.Host
	return r.next.RoundTrip(req)
}

// ReadAll drains r with a plain Read loop into a fixed buffer, so no
// library gets an io.WriterTo or io.ReaderFrom shortcut the others lack.
// It returns the byte count.
func ReadAll(r io.Reader, buf []byte) (int64, error) {
	var n int64
	for {
		m, err := r.Read(buf)
		n += int64(m)
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// AgentRunner drives a library's own agent loop: conv's history and
// tools, steps tool calls answered with result(i), then stop.
type AgentRunner interface {
	Run(ctx context.Context, conv *bf.Conv, steps int, result func(int) string) error
}

// AgentLib is a library's agent for one wire API.
type AgentLib struct {
	Name, API, Role string
	New             func(base string, hc *http.Client) AgentRunner
}

// StepsError reports an agent that ran the wrong number of tool calls.
func StepsError(got, want int) error {
	return fmt.Errorf("agent ran %d tool calls, want %d", got, want)
}
