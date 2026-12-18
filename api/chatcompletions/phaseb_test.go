package chatcompletions

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// TestExtraDeletes: an empty Extra value drops the member, the mandatory
// model and messages included.
func TestExtraDeletes(t *testing.T) {
	r := &Request{Model: "m", Messages: []Message{{Role: RoleUser, Content: TextContent("hi")}}, User: "u",
		Extra: map[string]jsontext.Value{"model": nil, "messages": {}, "user": nil, "x": jsontext.Value("null")}}
	b, err := encode(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	if got := string(b.Bytes()); got != `{"x":null}` {
		t.Errorf("got %s", got)
	}
}

// TestUnknownRoleAndKindSkipped: Role 0 messages and PartKind 0 parts are
// dropped, never sent as user content.
func TestUnknownRoleAndKindSkipped(t *testing.T) {
	req := &fantasy.Request{Model: "m",
		System: []fantasy.Part{{}, fantasy.TextPart("sys")},
		Messages: []fantasy.Message{
			{Parts: []fantasy.Part{fantasy.TextPart("lost")}},
			{Role: fantasy.RoleUser, Parts: []fantasy.Part{{}, fantasy.TextPart("hi"), {}}},
		}}
	w, err := NewRequest(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := appendRequest(nil, w)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"m","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

// TestCostObject: Hyper reports usage.cost as {"usd":..}.
func TestCostObject(t *testing.T) {
	var c Chunk
	var d ChunkDecoder
	if err := d.Decode([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"cost":{"hypercredits":9,"usd":0.25,"x":[1]}}}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Usage == nil || c.Usage.Cost != 0.25 || c.Usage.PromptTokens != 1 {
		t.Errorf("usage %+v", c.Usage)
	}
}

// TestKeepalive: SSE comment lines between events become EventKeepalive,
// which the stream contract allows even before EventStart.
func TestKeepalive(t *testing.T) {
	body := ": OPENROUTER PROCESSING\n\n" + sseBody(`{"choices":[{"delta":{"content":"a"},"finish_reason":"stop"}]}`, "[DONE]")
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: &fixedRT{status: 200, body: body}}}}
	var kinds []fantasy.EventKind
	for ev, err := range c.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, ev.Kind)
	}
	if len(kinds) < 3 || kinds[0] != fantasy.EventKeepalive || kinds[1] != fantasy.EventStart {
		t.Errorf("kinds %v", kinds)
	}
}

// TestCallHeaderAndErrors: Prepare sees canonical client and request
// headers and may delete them; Adapter.Error's nil, typed-nil and
// non-fantasy results fall back to the package classification; a
// non-fantasy Prepare error is ErrInvalidRequest; an in-stream error
// carries the response's request id.
func TestCallHeaderAndErrors(t *testing.T) {
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Header: http.Header{"x-req": {"r"}}}
	rt := &fixedRT{status: 429, body: `{"error":{"message":"slow"}}`, header: http.Header{"X-Request-Id": {"id1"}}}
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}, Header: http.Header{"x-cli": {"c"}}}}
	c.Adapter.Prepare = func(_ context.Context, call *Call) error {
		if call.Header.Get("X-Req") != "r" || call.Header["X-Cli"] == nil || call.Path != DefaultPath {
			t.Errorf("call %v %q", call.Header, call.Path)
		}
		call.Header.Del("X-Cli")
		return nil
	}
	custom := errors.New("custom")
	for _, res := range []error{nil, (*fantasy.Error)(nil), custom} {
		c.Adapter.Error = func(*transport.StatusError) error { return res }
		_, err := fantasy.Generate(t.Context(), c, req)
		fe, ok := errors.AsType[*fantasy.Error](err)
		if !ok || fe.Kind != fantasy.ErrRateLimit || fe.RequestID != "id1" || fe.Message != "slow" || (res == custom) != errors.Is(err, custom) {
			t.Errorf("%v: %#v", res, err)
		}
	}
	if rt.sent.Header.Get("X-Cli") != "" || rt.sent.Header.Get("X-Req") != "r" {
		t.Errorf("sent %v", rt.sent.Header)
	}
	c.Adapter.Error = func(*transport.StatusError) error { return &fantasy.Error{Kind: fantasy.ErrQuota} }
	if _, err := fantasy.Generate(t.Context(), c, req); fantasy.KindOf(err) != fantasy.ErrQuota {
		t.Errorf("custom kind: %v", err)
	}

	c.Adapter.Prepare = func(context.Context, *Call) error { return custom }
	if _, err := fantasy.Generate(t.Context(), c, req); fantasy.KindOf(err) != fantasy.ErrInvalidRequest || !errors.Is(err, custom) {
		t.Errorf("prepare: %v", err)
	}

	c.Adapter = Adapter{}
	*rt = fixedRT{status: 200, body: sseBody(`{"error":{"message":"boom"}}`),
		header: http.Header{"Content-Type": {"text/event-stream"}, "Request-Id": {"id2"}}}
	_, err := fantasy.Generate(t.Context(), c, req)
	fe, ok := errors.AsType[*fantasy.Error](err)
	if !ok || fe.Kind != fantasy.ErrUnknown || fe.RequestID != "id2" || fe.Header == nil || !strings.Contains(fe.Message, "boom") {
		t.Errorf("stream error %#v", err)
	}
}
