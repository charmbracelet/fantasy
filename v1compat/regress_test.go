package v1compat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// TestGenerateRepairsInvalidToolCall: v2 marks a call with malformed
// arguments Invalid, but v1's agent keeps that flag through its own
// repair and then refuses to run the repaired call. The bridge leaves the
// judgement to v1.
func TestGenerateRepairsInvalidToolCall(t *testing.T) {
	cut := v2.ToolCall{ID: "c1", Name: "weather", Input: []byte(`"{\"location\":\"Rome\""`), Invalid: true}
	lm := fake(
		fantasytest.Turn{Parts: []v2.Part{v2.ToolCallPart(cut)}, Finish: v2.FinishToolCalls},
		fantasytest.Turn{Parts: []v2.Part{v2.TextPart("done")}},
	)
	var ran []string
	weather := v1.NewAgentTool("weather", "w", func(_ context.Context, in weatherInput, _ v1.ToolCall) (v1.ToolResponse, error) {
		ran = append(ran, in.Location)
		return v1.NewTextResponse("40 C"), nil
	})
	res, err := v1.NewAgent(lm, v1.WithTools(weather)).Generate(t.Context(), v1.AgentCall{Prompt: "weather?"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != "Rome" {
		t.Fatalf("repaired tool ran with %q", ran)
	}
	calls := res.Steps[0].Content.ToolCalls()
	if len(calls) != 1 || calls[0].Invalid || !sameJSON(calls[0].Input, []byte(`{"location":"Rome"}`)) {
		t.Errorf("call %+v", calls)
	}
}

// assistantHistory is a response as v1's agent stores it.
func assistantHistory(content v1.ResponseContent) v1.Message {
	m := v1.Message{Role: v1.MessageRoleAssistant}
	for _, c := range content {
		switch c := c.(type) {
		case v1.TextContent:
			m.Content = append(m.Content, v1.TextPart{Text: c.Text, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		case v1.ReasoningContent:
			m.Content = append(m.Content, v1.ReasoningPart{Text: c.Text, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		case v1.ToolCallContent:
			m.Content = append(m.Content, v1.ToolCallPart{ToolCallID: c.ToolCallID, ToolName: c.ToolName, Input: c.Input, ProviderExecuted: c.ProviderExecuted, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		}
	}
	return m
}

// replay converts one history message and returns its v2 parts.
func replay(t *testing.T, m v1.Message) []v2.Part {
	t.Helper()
	l := LanguageModel(&fantasytest.Fake{}, WithModel("m")).(*lm)
	r, _, _, err := l.request(v1.Call{Prompt: v1.Prompt{m}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 1 {
		t.Fatalf("messages %+v", r.Messages)
	}
	return r.Messages[0].Parts
}

func generated(t *testing.T, parts ...v2.Part) v1.Message {
	t.Helper()
	resp, err := fake(fantasytest.Turn{Parts: parts}).Generate(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	return assistantHistory(resp.Content)
}

// TestEditedHistoryReplaysEdits: a v1 part the caller edited (redaction,
// a repaired call) is sent as edited, not as the response once was.
func TestEditedHistoryReplaysEdits(t *testing.T) {
	hist := generated(t,
		v2.Part{Kind: v2.PartReasoning, Reasoning: &v2.Reasoning{Text: "secret thought", Signature: []byte("S"), Producer: "messages:m"}},
		v2.TextPart("secret text"),
		v2.ToolCallPart(v2.ToolCall{ID: "c1", Name: "weather", Input: []byte(`{"location":"Rome"}`)}),
	)
	for i, p := range hist.Content {
		switch p := p.(type) {
		case v1.ReasoningPart:
			p.Text = "REDACTED"
			hist.Content[i] = p
		case v1.TextPart:
			p.Text = "REDACTED"
			hist.Content[i] = p
		case v1.ToolCallPart:
			p.ToolCallID, p.Input = "c2", `{"location":"Oslo"}`
			hist.Content[i] = p
		}
	}
	got := replay(t, hist)
	if len(got) != 3 || got[0].Reasoning.Text != "REDACTED" || got[1].Text != "REDACTED" ||
		got[2].ToolCall.ID != "c2" || string(got[2].ToolCall.Input) != `{"location":"Oslo"}` {
		t.Fatalf("replayed stale content: %+v %+v %+v", got[0].Reasoning, got[1], got[2].ToolCall)
	}
	wantUnsigned(t, got[0].Reasoning)

	// The same for every producer whose metadata v1 has a type for, before
	// and after v1's JSON storage.
	for _, rs := range []v2.Reasoning{
		{Signature: []byte("S"), Encrypted: []byte("E"), ID: "rs_1", Producer: "messages:m"},
		{Signature: []byte("S"), Encrypted: []byte("E"), ID: "rs_1", Producer: "responses:m"},
		{Signature: []byte("S"), Encrypted: []byte("E"), ID: "rs_1", Producer: "generatecontent:m"},
		{Signature: []byte("S"), Encrypted: []byte("E"), ID: "rs_1", Producer: "chatcompletions:m"},
	} {
		rs.Text = "secret thought"
		api, _, _ := strings.Cut(rs.Producer, ":")
		f := &fantasytest.Fake{Turns: []fantasytest.Turn{{Parts: []v2.Part{{Kind: v2.PartReasoning, Reasoning: &rs}}}}, API: api}
		resp, err := LanguageModel(f, WithModel("m")).Generate(t.Context(), v1.Call{})
		if err != nil {
			t.Fatal(err)
		}
		m := assistantHistory(resp.Content)
		p := m.Content[0].(v1.ReasoningPart)
		p.Text = "REDACTED"
		m.Content[0] = p
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var stored v1.Message
		if err := json.Unmarshal(b, &stored); err != nil {
			t.Fatal(err)
		}
		for _, h := range []v1.Message{m, stored} {
			got := replay(t, h)
			if len(got) != 1 || got[0].Reasoning.Text != "REDACTED" {
				t.Fatalf("%s: replayed %+v", rs.Producer, got)
			}
			wantUnsigned(t, got[0].Reasoning)
		}
	}
}

// wantUnsigned: edited reasoning carries nothing that vouched for, or
// hides a copy of, the original.
func wantUnsigned(t *testing.T, r *v2.Reasoning) {
	t.Helper()
	if len(r.Signature) != 0 || len(r.Encrypted) != 0 || r.ID != "" {
		t.Errorf("%s: edited reasoning kept signature %q, encrypted %q, id %q", r.Producer, r.Signature, r.Encrypted, r.ID)
	}
}

// TestProviderCallIDsAreTaken: the id of a provider-executed call in the
// history, with a carrier or without, is not given to a new call.
func TestProviderCallIDsAreTaken(t *testing.T) {
	block := v2.ProviderBlock{Producer: "messages:m", Type: "server_tool_use", Data: []byte(`{}`)}
	part := v2.Part{Kind: v2.PartProvider, Provider: &block}
	hist := generated(t, part)
	old := hist.Content[0].(v1.ToolCallPart)
	edited, bare := old, old
	edited.Input = `{"q":"REDACTED"}`
	bare.ProviderOptions = nil
	for name, past := range map[string]v1.ToolCallPart{"carried": old, "edited": edited, "no carrier": bare} {
		turn := fantasytest.Turn{Parts: []v2.Part{part, v2.ToolCallPart(v2.ToolCall{ID: old.ToolCallID, Name: "w", Input: []byte(`{}`)})}}
		resp, err := fake(turn).Generate(t.Context(), v1.Call{Prompt: v1.Prompt{{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{past}}}})
		if err != nil {
			t.Fatal(err)
		}
		calls := assistantHistory(resp.Content).Content
		if len(calls) != 2 {
			t.Fatalf("%s: content %+v", name, resp.Content)
		}
		for _, c := range calls {
			if id := c.(v1.ToolCallPart).ToolCallID; id == old.ToolCallID {
				t.Errorf("%s: history id %q reused", name, id)
			}
		}
	}
}

// TestOnlyReasoningAndProviderPartsCarry: text and ordinary calls are
// fully described by v1's own fields.
func TestOnlyReasoningAndProviderPartsCarry(t *testing.T) {
	hist := generated(t, v2.TextPart("a"), v2.ToolCallPart(v2.ToolCall{ID: "c1", Name: "w", Input: []byte(`{}`)}))
	for _, p := range hist.Content {
		if _, ok := p.Options()[carrierKey]; ok {
			t.Errorf("%s part has a carrier", p.GetType())
		}
	}
}

// TestProviderCarrier: a provider block survives v1's JSON storage, and an
// edited one is not replaced by the original.
func TestProviderCarrier(t *testing.T) {
	block := v2.ProviderBlock{Producer: "messages:m", Type: "server_tool_use", Data: []byte(`{ "q": "a<b", "n": 1 }`)}
	hist := generated(t, v2.Part{Kind: v2.PartProvider, Provider: &block})
	b, err := json.Marshal(hist)
	if err != nil {
		t.Fatal(err)
	}
	var stored v1.Message
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if got := replay(t, stored); len(got) != 1 || got[0].Provider == nil || got[0].Provider.Producer != "messages:m" {
		t.Fatalf("provider block lost in storage: %+v", got)
	}
	call := stored.Content[0].(v1.ToolCallPart)
	call.Input = `{"q":"REDACTED"}`
	l := LanguageModel(&fantasytest.Fake{}, WithModel("m")).(*lm)
	r, _, _, err := l.request(v1.Call{Prompt: v1.Prompt{{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{call}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 0 {
		t.Errorf("an edited provider block was replayed: %+v", r.Messages[0].Parts[0].Provider)
	}
}

// TestCarrierKeepsCacheHint: a cache hint on a part with a carrier is kept.
func TestCarrierKeepsCacheHint(t *testing.T) {
	rs := &v2.Reasoning{Text: "t", ID: "rs_1", Producer: "responses:m"}
	f := &fantasytest.Fake{Turns: []fantasytest.Turn{{Parts: []v2.Part{{Kind: v2.PartReasoning, Reasoning: rs}}}}, API: "responses"}
	resp, err := LanguageModel(f, WithModel("m")).Generate(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	hist := assistantHistory(resp.Content)
	p := hist.Content[0].(v1.ReasoningPart)
	p.ProviderOptions[anthropic.Name] = &anthropic.ProviderCacheControlOptions{CacheControl: anthropic.CacheControl{Type: "ephemeral"}}
	got := replay(t, hist)
	if got[0].Cache == nil {
		t.Error("cache hint dropped")
	}
	if got[0].Reasoning.ID != "rs_1" {
		t.Errorf("carrier not used: %+v", got[0].Reasoning)
	}
}

func TestMalformedGoogleSignatureIsDropped(t *testing.T) {
	got := replay(t, v1.Message{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{
		v1.ReasoningPart{Text: "t", ProviderOptions: v1.ProviderOptions{google.Name: &google.ReasoningMetadata{Signature: "AAAA!!bad"}}},
	}})
	if r := got[0].Reasoning; len(r.Signature) != 0 {
		t.Errorf("sent a partial signature %x", r.Signature)
	}
}

func TestNilToolResultOutput(t *testing.T) {
	got := replay(t, v1.Message{Role: v1.MessageRoleTool, Content: []v1.MessagePart{v1.ToolResultPart{ToolCallID: "c1"}}})
	if len(got) != 1 || got[0].ToolResult == nil || got[0].ToolResult.CallID != "c1" {
		t.Errorf("got %+v", got)
	}
}

// TestUnusableCarrier: a nil carrier, or one without its payload, falls
// back to the v1 part.
func TestUnusableCarrier(t *testing.T) {
	for name, k := range map[string]*carrier{
		"typed nil":  nil,
		"no payload": {v2.Part{Kind: v2.PartReasoning}},
	} {
		t.Run(name, func(t *testing.T) {
			got := replay(t, v1.Message{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{
				v1.TextPart{Text: "x", ProviderOptions: v1.ProviderOptions{carrierKey: k}},
				v1.ReasoningPart{Text: "y", ProviderOptions: v1.ProviderOptions{carrierKey: k}},
			}})
			if len(got) != 2 || got[0].Text != "x" || got[1].Reasoning == nil || got[1].Reasoning.Text != "y" {
				t.Errorf("got %+v", got)
			}
		})
	}
}

// TestStreamedReasoningKeepsCarrier: v1's agent builds reasoning text from
// the deltas, so those must add up to what the carrier holds, or replaying
// an unedited stream would drop it.
func TestStreamedReasoningKeepsCarrier(t *testing.T) {
	seen := 0
	for _, rc := range reasoning {
		if rc.name != "thinking-streaming" {
			continue
		}
		t.Run(rc.suite+"/"+rc.model, func(t *testing.T) {
			lm, _, _ := rc.open(t, rc.name, WithPrepare(thinking))
			text := map[string]string{}
			for _, p := range drain(t, lm, v1.Call{Prompt: v1.Prompt{v1.NewUserMessage("hi")}}) {
				switch p.Type {
				case v1.StreamPartTypeReasoningDelta:
					text[p.ID] += p.Delta
				case v1.StreamPartTypeReasoningEnd:
					k, _ := p.ProviderMetadata[carrierKey].(*carrier)
					if !k.matches(v1.ReasoningPart{Text: text[p.ID]}) {
						t.Errorf("block %s: deltas %q do not match the carrier", p.ID, text[p.ID])
					}
					seen++
				}
			}
		})
	}
	if seen == 0 {
		t.Error("no reasoning streamed")
	}
}
