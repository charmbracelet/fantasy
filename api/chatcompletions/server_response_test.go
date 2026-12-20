package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

func TestEncodeResponseCreated(t *testing.T) {
	resp := &fantasy.Response{
		Info:    fantasy.ResponseInfo{ID: "x", Model: "m"},
		Message: fantasy.Message{Parts: []fantasy.Part{fantasy.TextPart("hi")}},
		Finish:  fantasy.FinishStop,
	}
	body, err := EncodeResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Created *int64 `json:"created"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Created == nil || *doc.Created <= 0 {
		t.Fatalf("created missing or not positive: %s", body)
	}
	body, err = EncodeResponseWith(resp, StreamOptions{Created: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	doc.Created = nil
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Created == nil || *doc.Created != 1700000000 {
		t.Fatalf("created = %v, want 1700000000 in %s", doc.Created, body)
	}
}

func TestEncodeResponseUsageExtra(t *testing.T) {
	resp := &fantasy.Response{
		Info:    fantasy.ResponseInfo{ID: "x", Model: "m"},
		Message: fantasy.Message{Parts: []fantasy.Part{fantasy.TextPart("hi")}},
		Finish:  fantasy.FinishStop,
		Usage:   fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.01},
	}
	extra := map[string]jsontext.Value{
		"cost":      jsontext.Value(`{"usd":0.01,"hypercredits":2}`),
		"remaining": jsontext.Value(`{"hypercredits":100}`),
	}
	body, err := EncodeResponseWith(resp, StreamOptions{Created: 1700000000, UsageExtra: extra})
	if err != nil {
		t.Fatal(err)
	}
	if !jsontext.Value(body).IsValid() {
		t.Fatalf("invalid JSON (duplicate member?): %s", body)
	}
	if n := bytes.Count(body, []byte(`"cost"`)); n != 1 {
		t.Fatalf("cost written %d times: %s", n, body)
	}
	var doc struct {
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	cost, ok := doc.Usage["cost"].(map[string]any)
	if !ok || cost["usd"] != 0.01 || cost["hypercredits"] != float64(2) {
		t.Fatalf("usage.cost = %#v, want the UsageExtra object", doc.Usage["cost"])
	}
	remaining, ok := doc.Usage["remaining"].(map[string]any)
	if !ok || remaining["hypercredits"] != float64(100) {
		t.Fatalf("usage.remaining = %#v", doc.Usage["remaining"])
	}
	if doc.Usage["prompt_tokens"] != float64(3) || doc.Usage["completion_tokens"] != float64(4) || doc.Usage["total_tokens"] != float64(7) {
		t.Fatalf("standard usage fields lost: %#v", doc.Usage)
	}
}
