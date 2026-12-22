package generatecontent

import (
	"runtime"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// deepSchema is an object nested n levels under a member "a" of each.
func deepSchema(n int) string {
	return strings.Repeat(`{"a":`, n) + `{}` + strings.Repeat(`}`, n)
}

// deepParametersBody is a request whose only function declaration takes
// schema as its parameters.
func deepParametersBody(schema string) string {
	return `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object","properties":{"a":` + schema + `}}}]}]}`
}

// TestDecodeRequestDeepSchema: a function declaration's parameters schema
// nested deeper than schemaMaxDepth is refused with ErrInvalidRequest naming
// the member, without cloning the remaining subtree at every level.
func TestDecodeRequestDeepSchema(t *testing.T) {
	body := deepParametersBody(deepSchema(500))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	req, err := DecodeRequest([]byte(body))
	runtime.ReadMemStats(&after)
	if req != nil || err == nil {
		t.Fatalf("deep schema accepted: %+v %v", req, err)
	}
	fe, ok := err.(*fantasy.Error)
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || !strings.Contains(fe.Param, "parameters") {
		t.Fatalf("got %v (%T), want ErrInvalidRequest naming parameters", err, err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("decoding a 500-deep schema allocated %d bytes; the subtree is cloned per level", grew)
	}
}

// TestDecodeRequestShallowSchema: a schema well under the depth cap still
// converts to JSON Schema.
func TestDecodeRequestShallowSchema(t *testing.T) {
	req, err := DecodeRequest([]byte(deepParametersBody(deepSchema(10))))
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Tools) != 1 || req.Tools[0].Schema.Kind() != '{' || !strings.Contains(string(req.Tools[0].Schema), `"properties"`) {
		t.Fatalf("schema %s", req.Tools[0].Schema)
	}
}

// TestLegacySchemaKeepsOrder: members keep the order the client wrote them
// in, with the type respelled in place whether nullable comes before or
// after it: a reordered tool schema misses the provider's prompt cache.
func TestLegacySchemaKeepsOrder(t *testing.T) {
	const in = `{"type":"OBJECT","description":"d","properties":{"a":{"nullable":true,"type":"STRING","format":"f"},"b":{"type":"ARRAY","items":{"type":"INTEGER","nullable":true},"nullable":true}},"required":["a"]}`
	const want = `{"type":"object","description":"d","properties":{"a":{"type":["string","null"],"format":"f"},"b":{"type":["array","null"],"items":{"type":["integer","null"]}}},"required":["a"]}`
	req, err := DecodeRequest([]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":` + in + `}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(req.Tools[0].Schema); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}
