package libs

import (
	"context"
	"io"
	"net/http"
	"strings"

	"charm.land/fantasy/v2/benchmarks/fixture"
)

// Floor posts a fixed body and reads the reply without parsing it: the
// cost of net/http alone.
func Floor(api string) Lib {
	return Lib{"net/http floor (no parsing)", api, func(base string, hc *http.Client) Client {
		path := "/v1/chat/completions"
		if api == fixture.Anthropic {
			path = "/v1/messages"
		}
		return raw{base + path, hc}
	}}
}

type raw struct {
	url string
	hc  *http.Client
}

func (raw) Build(*fixture.Conv) any {
	return `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true}`
}

func (c raw) Send(ctx context.Context, req any, first func()) (fixture.Result, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, strings.NewReader(req.(string)))
	if err != nil {
		return fixture.Result{}, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(r)
	if err != nil {
		return fixture.Result{}, err
	}
	defer resp.Body.Close()
	n, err := resp.Body.Read(make([]byte, 512))
	if n > 0 && first != nil {
		first()
	}
	if err != nil && err != io.EOF {
		return fixture.Result{}, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return fixture.Result{}, err
}
