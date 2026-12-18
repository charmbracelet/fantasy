// Package floor is net/http alone: it posts a prepared body and drains
// the reply without parsing it, the cost every library pays on top of.
package floor

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is the floor for api.
func Lib(api string) libs.Lib {
	return libs.Lib{Name: "net/http floor (no parsing)", API: api, Role: libs.RoleFloor, New: func(base string, hc *http.Client) libs.Client {
		return &client{url: base + Path(api), hc: hc}
	}}
}

// Path is where api's requests go.
func Path(api string) string {
	switch api {
	case bf.Messages:
		return "/v1/messages"
	case bf.Responses:
		return "/v1/responses"
	case bf.GenerateContent:
		return "/v1beta/models/m:streamGenerateContent?alt=sse"
	case bf.Converse:
		return "/model/m/converse-stream"
	case bf.Invoke:
		return "/model/m/invoke-with-response-stream"
	}
	return "/v1/chat/completions"
}

// client keeps its read buffers in a pool, so Send allocates none in the
// steady state (libraries reuse theirs too) and stays safe for
// concurrent use.
type client struct {
	url  string
	hc   *http.Client
	bufs sync.Pool
}

func (*client) Tools(tools []bf.Tool) any { return tools }

// Build encodes the conversation once with encoding/json; Send then costs
// only the transport.
func (*client) Build(c *bf.Conv, tools any) any {
	b, err := json.Marshal(struct {
		*bf.Conv
		Tools  []bf.Tool
		Stream bool
	}{c, tools.([]bf.Tool), true})
	if err != nil {
		panic(err)
	}
	return b
}

func (c *client) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(req.([]byte)))
	if err != nil {
		return bf.Result{}, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(r)
	if err != nil {
		return bf.Result{}, err
	}
	defer resp.Body.Close()
	bp, _ := c.bufs.Get().(*[]byte)
	if bp == nil {
		b := make([]byte, 32<<10)
		bp = &b
	}
	defer c.bufs.Put(bp)
	buf := *bp
	n, err := resp.Body.Read(buf)
	if n > 0 && first != nil {
		first()
	}
	if err == io.EOF {
		return bf.Result{}, nil
	}
	if err != nil {
		return bf.Result{}, err
	}
	_, err = libs.ReadAll(resp.Body, buf)
	return bf.Result{}, err
}
