package generatecontent

import "testing"

func TestStreamFloatUsage(t *testing.T) {
	chunk := `{"candidates":[{"content":{"parts":[{"text":"x"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10.0,"candidatesTokenCount":1e0,"totalTokenCount":11.0}}`
	r, err := generate(t, client(t, &server{body: sseBody(chunk)}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.InputTokens != 10 || r.Usage.OutputTokens != 1 {
		t.Fatalf("usage %+v", r.Usage)
	}
}
