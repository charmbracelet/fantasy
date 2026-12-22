package converse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

func TestEncodeResponse(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	resp := &fantasy.Response{
		Finish: fantasy.FinishToolCalls,
		Usage:  fantasy.Usage{InputTokens: 100, CacheReadTokens: 60, CacheWriteTokens: 20, OutputTokens: 7},
		Info:   fantasy.ResponseInfo{Model: "m"},
		Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			fantasy.TextPart("hi "),
			fantasy.TextPart(""),
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think", Signature: []byte("sig"), Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte{1, 2, 3}, Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "unsigned", Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "foreign", Signature: []byte("x"), Producer: fantasy.ProducerOf("other", "m")}},
			{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "x", Data: []byte(`{"a":1}`)}},
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "tooluse_1", Name: "f", Input: []byte(`{"a":1}`)}),
		}},
	}
	body, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	all := string(body)
	for _, want := range []string{
		`"role":"assistant"`,
		`{"text":"hi "}`,
		`{"reasoningContent":{"reasoningText":{"text":"think","signature":"sig"}}}`,
		`{"reasoningContent":{"redactedContent":"AQID"}}`,
		`{"toolUse":{"toolUseId":"tooluse_1","name":"f","input":{"a":1}}}`,
		`"stopReason":"tool_use"`,
		`"inputTokens":20,"outputTokens":7,"totalTokens":107,"cacheReadInputTokens":60,"cacheWriteInputTokens":20`,
	} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	for _, absent := range []string{"unsigned", "foreign", `"x":1`} {
		if strings.Contains(all, absent) {
			t.Errorf("body copied a part it should skip (%q): %s", absent, body)
		}
	}
	// The v2 client reads the reply back into the same response.
	got := readJSON(t, body, "m")
	g := got
	// Compare parts that were written.
	if len(g.Message.Parts) != 4 || g.Usage != resp.Usage || g.Finish != fantasy.FinishToolCalls || g.Info.FinishRaw != "tool_use" {
		t.Fatalf("read back: %+v", g)
	}
	if g.Message.Parts[0].Text != "hi " || string(g.Message.Parts[1].Reasoning.Signature) != "sig" || !bytes.Equal(g.Message.Parts[2].Reasoning.Encrypted, []byte{1, 2, 3}) || g.Message.Parts[3].ToolCall.ID != "tooluse_1" {
		t.Fatalf("parts: %+v", g.Message.Parts)
	}
	// Empty response: content [] and zero usage.
	body, err = EncodeResponse(&fantasy.Response{Finish: fantasy.FinishStop}, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"content":[]`)) || !bytes.Contains(body, []byte(`"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}`)) {
		t.Errorf("empty reply: %s", body)
	}
	if _, err := EncodeResponse(nil, EncodeOptions{}); err == nil {
		t.Error("nil response encoded")
	}
	// A cut call stops on max_tokens and comes back Invalid.
	cut := &fantasy.Response{
		Finish:  fantasy.FinishStop,
		Message: fantasy.Message{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "t", Name: "save", Input: []byte(`"{\"a\":1"`), Invalid: true})}},
	}
	body, err = EncodeResponse(cut, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"stopReason":"max_tokens"`)) {
		t.Errorf("cut reply: %s", body)
	}
	g = readJSON(t, body, "m")
	call := g.Message.ToolCalls()[0]
	if g.Finish != fantasy.FinishLength || !call.Invalid || string(call.Input) != `"{}"` || call.ID != "t" {
		t.Errorf("cut call read back: %+v", g)
	}
	// A generated toolUseId is tooluse_-shaped.
	body, _ = EncodeResponse(&fantasy.Response{Finish: fantasy.FinishToolCalls, Message: fantasy.Message{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: "f", Input: []byte(`{}`)})}}}, EncodeOptions{})
	if !bytes.Contains(body, []byte(`"toolUseId":"tooluse_`)) {
		t.Errorf("no generated toolUseId: %s", body)
	}
}

// readJSON reads a whole Converse reply through the v2 client.
func readJSON(t *testing.T, body []byte, model string) *fantasy.Response {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: bodyRT{body: body, ctype: "application/json", hdr: http.Header{"X-Amzn-Requestid": {"rid"}}}}}}
	evs, err := readStream(t, c, model)
	if err != nil {
		t.Fatalf("client rejected the JSON reply: %v\n%s", err, body)
	}
	return gather(t, evs)
}

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
		msg    string // the message the wire carries; "" keeps the provider's
	}{
		{fantasy.ErrUnknown, 500, "internalServerException", "upstream request failed"},
		{fantasy.ErrAuth, 403, "AccessDeniedException", "auth error"},
		{fantasy.ErrRateLimit, 429, "ThrottlingException", "rate limit error"},
		{fantasy.ErrQuota, 429, "ServiceQuotaExceededException", "quota error"},
		{fantasy.ErrOverloaded, 503, "ServiceUnavailableException", "overloaded error"},
		{fantasy.ErrTransient, 500, "ModelStreamErrorException", "upstream request failed"},
		{fantasy.ErrContextOverflow, 400, "ValidationException", ""},
		{fantasy.ErrInvalidRequest, 400, "ValidationException", ""},
		{fantasy.ErrNotFound, 404, "ResourceNotFoundException", "not found error"},
		{fantasy.ErrContentFilter, 400, "ValidationException", ""},
		{fantasy.ErrReasoningRejected, 400, "ValidationException", ""},
		{fantasy.ErrCanceled, 499, "OperationCanceledException", "request canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			status, _, body := EncodeError(fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\""}))
			if status != tc.status {
				t.Fatalf("EncodeError = %d", status)
			}
			msg := tc.msg
			if msg == "" {
				msg = `bad \"thing\"`
			}
			want := `{"message":"` + msg + `","__type":"` + tc.typ + `"}`
			if string(body) != want {
				t.Fatalf("body %s, want %s", body, want)
			}
		})
	}
	// Internal text is redacted; defaults name the kind's cause.
	for _, tc := range []struct {
		err    error
		status int
		typ    string
		msg    string
	}{
		{errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "internalServerException", "upstream request failed"},
		{&fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("dial tcp 10.1.2.3:443")}, 500, "ModelStreamErrorException", "upstream request failed"},
		{context.DeadlineExceeded, 408, "ModelTimeoutException", "upstream request timed out"},
		{&fantasy.Error{Kind: fantasy.ErrContextOverflow}, 400, "ValidationException", "prompt is too long"},
		{&fantasy.Error{Kind: fantasy.ErrAuth, Message: "secret AKIAIOSFODNN7EXAMPLE"}, 403, "AccessDeniedException", "auth error"},
		{&fantasy.Error{Kind: fantasy.ErrQuota, Message: "secret org-123"}, 429, "ServiceQuotaExceededException", "quota error"},
		{&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "arn:aws:bedrock:123456789012:secret"}, 503, "ServiceUnavailableException", "overloaded error"},
		{&fantasy.Error{Kind: fantasy.ErrUnknown, Message: "<html>secret proxy</html>"}, 500, "internalServerException", "upstream request failed"},
	} {
		status, _, body := EncodeError(tc.err)
		if status != tc.status || !bytes.Contains(body, []byte(`"__type":"`+tc.typ+`"`)) || !bytes.Contains(body, []byte(`"message":"`+tc.msg+`"`)) {
			t.Errorf("EncodeError(%v) = %d %s", tc.err, status, body)
		}
		if bytes.Contains(body, []byte("secret")) || bytes.Contains(body, []byte("AKIA")) || bytes.Contains(body, []byte("arn:aws")) {
			t.Errorf("internal error text reached the client: %s", body)
		}
	}
}

// shortWriter fails after n bytes, as a connection closed mid-message does.
