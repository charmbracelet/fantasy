package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// compactionItem is a compaction output item. It has all fields of the
// SDK's ResponseCompactionItem. Live replies include only type, id and
// encrypted_content. created_by is from the SDK. It's kept here so sending
// the item back shows that a field the provider doesn't know is passed on.
const compactionItem = `{"type":"compaction","id":"cmp_01","encrypted_content":"gAAAAB-opaque-1","created_by":"server"}`

// compactionItemNoID is the item with the optional id left out.
const compactionItemNoID = `{"type":"compaction","encrypted_content":"gAAAAB-opaque-2"}`

// compactionReply is a whole reply. It holds the compaction item, then
// the answer the turn went on to.
func compactionReply(item string) map[string]any {
	var compaction map[string]any
	if err := json.Unmarshal([]byte(item), &compaction); err != nil {
		panic(err)
	}
	return map[string]any{
		"id":     "resp_compacted",
		"object": "response",
		"model":  "gpt-5.3-codex",
		"status": "completed",
		"output": []any{
			compaction,
			map[string]any{
				"type": "message", "id": "msg_01", "role": "assistant", "status": "completed",
				"content": []any{map[string]any{"type": "output_text", "text": "Item 37 is a green crate.", "annotations": []any{}}},
			},
		},
		"usage": map[string]any{"input_tokens": 210, "output_tokens": 12, "total_tokens": 222},
	}
}

// newCapturingResponsesServer answers every request with reply. It returns
// a channel that sends each request body it sees.
func newCapturingResponsesServer(reply map[string]any) (*httptest.Server, <-chan map[string]any) {
	bodies := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	return server, bodies
}

func awaitBody(t *testing.T, bodies <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case body := <-bodies:
		return body
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the request")
		return nil
	}
}

func compactionOptions(threshold *int64) fantasy.ProviderOptions {
	return fantasy.ProviderOptions{Name: &ResponsesProviderOptions{
		ContextManagement: []ResponsesContextManagement{{Type: ResponsesContextManagementCompaction, CompactThreshold: threshold}},
	}}
}

func TestResponsesGenerate_SendsContextManagement(t *testing.T) {
	t.Parallel()

	threshold := int64(200000)
	tests := map[string]struct {
		options fantasy.ProviderOptions
		want    any
	}{
		"with a threshold":   {compactionOptions(&threshold), []any{map[string]any{"type": "compaction", "compact_threshold": float64(200000)}}},
		"no threshold":       {compactionOptions(nil), []any{map[string]any{"type": "compaction"}}},
		"none asked for":     {nil, nil},
		"other options only": {fantasy.ProviderOptions{Name: &ResponsesProviderOptions{}}, nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
			defer server.Close()

			_, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
				Prompt:          testPrompt,
				ProviderOptions: tt.options,
			})
			require.NoError(t, err)
			body := awaitBody(t, bodies)
			if tt.want == nil {
				require.NotContains(t, body, "context_management")
				return
			}
			require.Equal(t, tt.want, body["context_management"])
		})
	}
}

func TestParseResponsesOptions_ContextManagement(t *testing.T) {
	t.Parallel()

	// Provider options kept in a JSON config come over as a map decoded
	// from it. Numbers in that map arrive as float64.
	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"context_management":[{"type":"compaction","compact_threshold":150000}]}`), &config))
	options, err := ParseResponsesOptions(config)
	require.NoError(t, err)
	threshold := int64(150000)
	require.Equal(t, []ResponsesContextManagement{{Type: ResponsesContextManagementCompaction, CompactThreshold: &threshold}}, options.ContextManagement)
}

func TestResponsesGenerate_CompactionBecomesReasoning(t *testing.T) {
	t.Parallel()

	for name, item := range map[string]string{"with every field": compactionItem, "without an id": compactionItemNoID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, _ := newCapturingResponsesServer(compactionReply(item))
			defer server.Close()

			response, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
				Prompt:          testPrompt,
				ProviderOptions: compactionOptions(nil),
			})
			require.NoError(t, err)
			require.Len(t, response.Content, 2)
			reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](response.Content[0])
			require.True(t, ok, "the compaction item is not reasoning content")
			require.Empty(t, reasoning.Text, "the item has no readable summary")
			compaction := GetCompactionMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
			require.NotNil(t, compaction)
			require.JSONEq(t, item, string(compaction.Item))
			text, ok := fantasy.AsContentType[fantasy.TextContent](response.Content[1])
			require.True(t, ok, "the turn carries on after compacting")
			require.Equal(t, "Item 37 is a green crate.", text.Text)
		})
	}
}

// compactionStream is a streamed reply that compacts first. As in live
// streams, the item is added with encrypted content that isn't final.
// The item is whole when done. The compacting event comes between. Live
// streams of short compactions leave that event out.
func compactionStream(item string) []string {
	var whole map[string]any
	if err := json.Unmarshal([]byte(item), &whole); err != nil {
		panic(err)
	}
	added := map[string]any{"type": "compaction", "encrypted_content": "gAAAAB-not-yet-final"}
	if id, ok := whole["id"]; ok {
		added["id"] = id
	}
	event := func(payload map[string]any) string {
		data, err := json.Marshal(payload)
		if err != nil {
			panic(err)
		}
		return responsesSSEEvent(payload["type"].(string), string(data))
	}
	message := map[string]any{"type": "message", "id": "msg_01", "role": "assistant", "status": "in_progress", "content": []any{}}
	return []string{
		event(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_compacted", "status": "in_progress", "output": []any{}}}),
		event(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": added}),
		event(map[string]any{"type": "response.compaction.compacting", "output_index": 0, "item_id": added["id"], "sequence_number": 2}),
		event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": whole}),
		event(map[string]any{"type": "response.output_item.added", "output_index": 1, "item": message}),
		event(map[string]any{"type": "response.output_text.delta", "output_index": 1, "item_id": "msg_01", "content_index": 0, "delta": "Item 37 is a green crate."}),
		event(map[string]any{"type": "response.output_item.done", "output_index": 1, "item": message}),
		event(map[string]any{"type": "response.completed", "response": map[string]any{
			"id": "resp_compacted", "status": "completed", "output": []any{},
			"usage": map[string]any{"input_tokens": 210, "output_tokens": 12, "total_tokens": 222},
		}}),
	}
}

func TestResponsesStream_CompactionBecomesReasoning(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		item, id string
	}{
		"with every field": {compactionItem, "cmp_01"},
		"without an id":    {compactionItemNoID, "compaction-0"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sms := newStreamingMockServer()
			defer sms.close()
			sms.chunks = compactionStream(tt.item)

			stream, err := newResponsesProvider(t, sms.server.URL).Stream(context.Background(), fantasy.Call{
				Prompt:          testPrompt,
				ProviderOptions: compactionOptions(nil),
			})
			require.NoError(t, err)
			var reasoning []fantasy.StreamPart
			var text strings.Builder
			var finish fantasy.FinishReason
			stream(func(part fantasy.StreamPart) bool {
				switch part.Type {
				case fantasy.StreamPartTypeReasoningStart, fantasy.StreamPartTypeReasoningDelta, fantasy.StreamPartTypeReasoningEnd:
					reasoning = append(reasoning, part)
				case fantasy.StreamPartTypeTextDelta:
					text.WriteString(part.Delta)
				case fantasy.StreamPartTypeFinish:
					finish = part.FinishReason
				case fantasy.StreamPartTypeError:
					t.Errorf("stream error: %v", part.Error)
				}
				return true
			})
			require.Len(t, reasoning, 2, "a start and an end, and no delta")
			require.Equal(t, fantasy.StreamPartTypeReasoningStart, reasoning[0].Type)
			require.Equal(t, fantasy.StreamPartTypeReasoningEnd, reasoning[1].Type)
			require.Equal(t, tt.id, reasoning[0].ID)
			require.Equal(t, tt.id, reasoning[1].ID)
			compaction := GetCompactionMetadata(fantasy.ProviderOptions(reasoning[1].ProviderMetadata))
			require.NotNil(t, compaction, "the end carries the item")
			require.JSONEq(t, tt.item, string(compaction.Item), "the item as it was when done")
			require.Equal(t, "Item 37 is a green crate.", text.String())
			require.Equal(t, fantasy.FinishReasonStop, finish)
		})
	}
}

func TestResponsesStream_CompactionStopsWhenTheCallerStops(t *testing.T) {
	t.Parallel()

	for _, stopAt := range []fantasy.StreamPartType{fantasy.StreamPartTypeReasoningStart, fantasy.StreamPartTypeReasoningEnd} {
		t.Run(string(stopAt), func(t *testing.T) {
			t.Parallel()
			sms := newStreamingMockServer()
			defer sms.close()
			sms.chunks = compactionStream(compactionItem)

			stream, err := newResponsesProvider(t, sms.server.URL).Stream(context.Background(), fantasy.Call{Prompt: testPrompt})
			require.NoError(t, err)
			var after []fantasy.StreamPartType
			stopped := false
			stream(func(part fantasy.StreamPart) bool {
				if stopped {
					after = append(after, part.Type)
				}
				if part.Type == stopAt {
					stopped = true
					return false
				}
				return true
			})
			require.True(t, stopped)
			require.Empty(t, after, "nothing comes after the caller stops")
		})
	}
}

// compactedPrompt is a conversation whose assistant turn starts with a
// compaction item. It has the shape the agent builds from a reply's
// content.
func compactedPrompt(assistant ...fantasy.MessagePart) fantasy.Prompt {
	return fantasy.Prompt{
		fantasy.NewUserMessage("Here is an inventory of 2,600 crates."),
		{Role: fantasy.MessageRoleAssistant, Content: assistant},
		fantasy.NewUserMessage("And item 12?"),
	}
}

func compactionPart(item string) fantasy.ReasoningPart {
	return fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{
		Name: &ResponsesCompactionMetadata{Item: json.RawMessage(item)},
	}}
}

// inputItems are the request's input items, each as JSON.
func inputItems(t *testing.T, body map[string]any) []string {
	t.Helper()
	input, ok := body["input"].([]any)
	require.True(t, ok, "input is %v", body["input"])
	var items []string
	for _, item := range input {
		data, err := json.Marshal(item)
		require.NoError(t, err)
		items = append(items, string(data))
	}
	return items
}

// TestResponsesGenerate_CompactionOnBothSidesOfTheAnswer uses the shape
// live replies had. At a low threshold the server compacts before the
// answer. The server compacts again after the answer. Both items are kept.
// They go back in order around the answer.
func TestResponsesGenerate_CompactionOnBothSidesOfTheAnswer(t *testing.T) {
	t.Parallel()

	before := `{"type":"compaction","id":"cmp_01","encrypted_content":"gAAAAB-before"}`
	after := `{"type":"compaction","id":"cmp_02","encrypted_content":"gAAAAB-after"}`
	reply := compactionReply(before)
	var second map[string]any
	require.NoError(t, json.Unmarshal([]byte(after), &second))
	reply["output"] = append(reply["output"].([]any), second)
	server, bodies := newCapturingResponsesServer(reply)
	defer server.Close()
	model := newResponsesProvider(t, server.URL)

	response, err := model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt, ProviderOptions: compactionOptions(nil)})
	require.NoError(t, err)
	awaitBody(t, bodies)
	require.Len(t, response.Content, 3)
	var assistant []fantasy.MessagePart
	for i, want := range []string{before, "", after} {
		if want == "" {
			text, ok := fantasy.AsContentType[fantasy.TextContent](response.Content[i])
			require.True(t, ok, "content %d is the answer", i)
			assistant = append(assistant, fantasy.TextPart{Text: text.Text})
			continue
		}
		reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](response.Content[i])
		require.True(t, ok, "content %d is a compaction item", i)
		compaction := GetCompactionMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
		require.NotNil(t, compaction)
		require.JSONEq(t, want, string(compaction.Item))
		assistant = append(assistant, fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions(reasoning.ProviderMetadata)})
	}

	_, err = model.Generate(context.Background(), fantasy.Call{Prompt: compactedPrompt(assistant...)})
	require.NoError(t, err)
	items := inputItems(t, awaitBody(t, bodies))
	require.Len(t, items, 5)
	require.JSONEq(t, before, items[1])
	require.Contains(t, items[2], "Item 37 is a green crate.")
	require.JSONEq(t, after, items[3])
}

func TestResponsesGenerate_SendsCompactionBack(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		assistant []fantasy.MessagePart
		// at is where the item lands among the input items.
		at, count int
	}{
		"before the answer": {[]fantasy.MessagePart{compactionPart(compactionItem), fantasy.TextPart{Text: "Item 37 is a green crate."}}, 1, 4},
		"on its own":        {[]fantasy.MessagePart{compactionPart(compactionItem)}, 1, 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
			defer server.Close()

			response, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{Prompt: compactedPrompt(tt.assistant...)})
			require.NoError(t, err)
			for _, w := range response.Warnings {
				require.NotContains(t, w.Message, "empty assistant message", "a turn holding only a compaction item is not empty")
			}
			items := inputItems(t, awaitBody(t, bodies))
			require.Len(t, items, tt.count)
			require.JSONEq(t, compactionItem, items[tt.at], "the item goes back exactly as it came")
		})
	}
}

func TestResponsesGenerate_OtherReasoningStillSkipped(t *testing.T) {
	t.Parallel()

	server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
	defer server.Close()

	encrypted := "opaque-reasoning"
	reasoning := fantasy.ReasoningPart{Text: "thinking", ProviderOptions: fantasy.ProviderOptions{
		Name: &ResponsesReasoningMetadata{ItemID: "rs_01", EncryptedContent: &encrypted},
	}}
	_, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
		Prompt: compactedPrompt(reasoning, fantasy.TextPart{Text: "Item 37 is a green crate."}),
	})
	require.NoError(t, err)
	for _, item := range inputItems(t, awaitBody(t, bodies)) {
		require.NotContains(t, item, `"type":"compaction"`)
		require.NotContains(t, item, "opaque-reasoning", "reasoning other than compaction is not replayed")
	}
}

// TestResponses_CompactionRoundTrip takes a compacting reply through what
// a caller does with it. The agent's step makes the next prompt. The
// prompt is stored as JSON in between, as a caller stores a session. The
// next request must carry the item exactly as the reply had it.
func TestResponses_CompactionRoundTrip(t *testing.T) {
	t.Parallel()

	server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
	defer server.Close()
	model := newResponsesProvider(t, server.URL)

	response, err := model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt, ProviderOptions: compactionOptions(nil)})
	require.NoError(t, err)
	awaitBody(t, bodies)

	// In the agent's step, each piece of content becomes a part of the
	// assistant message. Its metadata becomes the part's options.
	var assistant []fantasy.MessagePart
	for _, c := range response.Content {
		switch v := c.(type) {
		case fantasy.ReasoningContent:
			assistant = append(assistant, fantasy.ReasoningPart{Text: v.Text, ProviderOptions: fantasy.ProviderOptions(v.ProviderMetadata)})
		case fantasy.TextContent:
			assistant = append(assistant, fantasy.TextPart{Text: v.Text, ProviderOptions: fantasy.ProviderOptions(v.ProviderMetadata)})
		}
	}
	data, err := json.Marshal(fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: assistant})
	require.NoError(t, err)
	var stored fantasy.Message
	require.NoError(t, json.Unmarshal(data, &stored))

	_, err = model.Generate(context.Background(), fantasy.Call{
		Prompt:          fantasy.Prompt{testPrompt[0], stored, fantasy.NewUserMessage("And item 12?")},
		ProviderOptions: compactionOptions(nil),
	})
	require.NoError(t, err)
	items := inputItems(t, awaitBody(t, bodies))
	require.Len(t, items, 4)
	require.JSONEq(t, compactionItem, items[1])
}

func TestResponsesCompactionMetadata_RoundTrip(t *testing.T) {
	t.Parallel()

	in := fantasy.ProviderMetadata{Name: &ResponsesCompactionMetadata{Item: json.RawMessage(compactionItem)}}
	data, err := json.Marshal(in)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	back, err := fantasy.UnmarshalProviderMetadata(raw)
	require.NoError(t, err)
	got, ok := back[Name].(*ResponsesCompactionMetadata)
	require.True(t, ok)
	require.JSONEq(t, compactionItem, string(got.Item))

	_, err = fantasy.UnmarshalProviderMetadata(map[string]json.RawMessage{
		Name: json.RawMessage(`{"type":"` + TypeResponsesCompactionMetadata + `","data":"not an object"}`),
	})
	require.Error(t, err)
}

func TestGetCompactionMetadata_OnlyACompaction(t *testing.T) {
	t.Parallel()

	require.Nil(t, GetCompactionMetadata(nil))
	require.Nil(t, GetCompactionMetadata(fantasy.ProviderOptions{Name: &ResponsesReasoningMetadata{ItemID: "rs_01"}}))
	require.NotNil(t, GetCompactionMetadata(fantasy.ProviderOptions{Name: &ResponsesCompactionMetadata{}}))
}

// TestResponsesPrompt_WhichTurnsAreEmpty pins the check that drops an
// assistant turn with nothing to send. The turn of only a compaction item
// is kept. So is a stored turn of only a provider-executed tool call,
// which is sent as an item reference. Without store that call can't be
// referenced, so its turn is empty and dropped. The stored case is the
// one that fails if the item-reference test is broken. The other two pin
// the edges.
func TestResponsesPrompt_WhichTurnsAreEmpty(t *testing.T) {
	t.Parallel()

	webSearch := fantasy.ToolCallPart{ToolCallID: "ws_01", ToolName: "web_search", ProviderExecuted: true}
	tests := map[string]struct {
		part  fantasy.MessagePart
		store bool
		kept  bool
	}{
		"a compaction item":                {compactionPart(compactionItem), false, true},
		"a provider tool call, stored":     {webSearch, true, true},
		"a provider tool call, not stored": {webSearch, false, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prompt := fantasy.Prompt{
				fantasy.NewUserMessage("Hello"),
				{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{tt.part}},
			}
			input, warnings := toResponsesPrompt(prompt, "system", tt.store)
			dropped := false
			for _, w := range warnings {
				if strings.Contains(w.Message, "dropping empty assistant message") {
					dropped = true
				}
			}
			if tt.kept {
				require.Len(t, input, 2)
				require.False(t, dropped)
				return
			}
			require.Len(t, input, 1)
			require.True(t, dropped)
		})
	}
}

// onDemandItem is the item a compaction trigger got back live. The item
// is a summary, a third the size of a threshold item.
const onDemandItem = `{"type":"compaction","id":"cmp_od","encrypted_content":"gAAAAB-summary"}`

func onDemandReply() map[string]any {
	reply := compactionReply(onDemandItem)
	reply["output"] = reply["output"].([]any)[:1]
	return reply
}

func compactOptions(extra func(*ResponsesProviderOptions)) fantasy.ProviderOptions {
	compact := true
	o := &ResponsesProviderOptions{Compact: &compact}
	if extra != nil {
		extra(o)
	}
	return fantasy.ProviderOptions{Name: o}
}

func TestResponsesGenerate_CompactsOnDemand(t *testing.T) {
	t.Parallel()

	threshold := int64(5000)
	tests := map[string]struct {
		options fantasy.ProviderOptions
		cm      any
	}{
		"alone": {compactOptions(nil), nil},
		// unlike Anthropic's, the API takes a trigger beside a threshold
		"beside a threshold": {compactOptions(func(o *ResponsesProviderOptions) {
			o.ContextManagement = []ResponsesContextManagement{{Type: ResponsesContextManagementCompaction, CompactThreshold: &threshold}}
		}), []any{map[string]any{"type": "compaction", "compact_threshold": float64(5000)}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(onDemandReply())
			defer server.Close()

			response, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
				Prompt:          compactedPrompt(fantasy.TextPart{Text: "Item 37 is a green crate."}),
				ProviderOptions: tt.options,
			})
			require.NoError(t, err)
			body := awaitBody(t, bodies)
			items := inputItems(t, body)
			require.Len(t, items, 4, "the conversation, then the trigger")
			require.JSONEq(t, `{"type":"compaction_trigger"}`, items[3], "the trigger goes last")
			if tt.cm == nil {
				require.NotContains(t, body, "context_management")
			} else {
				require.Equal(t, tt.cm, body["context_management"])
			}

			require.Equal(t, fantasy.FinishReasonStop, response.FinishReason)
			require.Len(t, response.Content, 1)
			reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](response.Content[0])
			require.True(t, ok)
			compaction := GetCompactionMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
			require.NotNil(t, compaction)
			require.JSONEq(t, onDemandItem, string(compaction.Item))
		})
	}
}

func TestResponsesGenerate_NoTriggerWithoutCompact(t *testing.T) {
	t.Parallel()

	off := false
	for name, options := range map[string]fantasy.ProviderOptions{
		"no options":    nil,
		"compact unset": {Name: &ResponsesProviderOptions{}},
		"compact false": {Name: &ResponsesProviderOptions{Compact: &off}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
			defer server.Close()

			_, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{Prompt: testPrompt, ProviderOptions: options})
			require.NoError(t, err)
			for _, item := range inputItems(t, awaitBody(t, bodies)) {
				require.NotContains(t, item, "compaction_trigger")
			}
		})
	}
}

// The API refuses a compaction trigger beside max_output_tokens under
// 20,000. Smaller limits are left out, with a warning.
func TestResponsesGenerate_CompactionLeavesOutASmallMaxOutput(t *testing.T) {
	t.Parallel()

	n := func(v int64) *int64 { return &v }
	tests := map[string]struct {
		max     *int64
		compact bool
		sent    any
		warned  bool
	}{
		"under the floor":       {n(1000), true, nil, true},
		"one under the floor":   {n(19999), true, nil, true},
		"at the floor":          {n(20000), true, float64(20000), false},
		"none set":              {nil, true, nil, false},
		"small, not compacting": {n(1000), false, float64(1000), false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(onDemandReply())
			defer server.Close()

			var options fantasy.ProviderOptions
			if tt.compact {
				options = compactOptions(nil)
			}
			response, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
				Prompt: testPrompt, MaxOutputTokens: tt.max, ProviderOptions: options,
			})
			require.NoError(t, err)
			body := awaitBody(t, bodies)
			if tt.sent == nil {
				require.NotContains(t, body, "max_output_tokens")
			} else {
				require.Equal(t, tt.sent, body["max_output_tokens"])
			}
			warned := false
			for _, w := range response.Warnings {
				if w.Setting == "MaxOutputTokens" {
					warned = true
					require.Contains(t, w.Details, "20000")
				}
			}
			require.Equal(t, tt.warned, warned)
		})
	}
}

// The API fails a compaction request whose tool choice is required or
// names a tool. Those tool choices are dropped, with a warning. The tools
// are still sent.
func TestResponsesGenerate_CompactionDropsAForcedToolChoice(t *testing.T) {
	t.Parallel()

	lookup := fantasy.FunctionTool{Name: "lookup", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}}
	choice := func(c fantasy.ToolChoice) *fantasy.ToolChoice { return &c }
	tests := map[string]struct {
		choice  *fantasy.ToolChoice
		compact bool
		sent    any
		details string
	}{
		"required":                 {choice(fantasy.ToolChoiceRequired), true, nil, "required tool choice not supported with compaction"},
		"named":                    {choice("lookup"), true, nil, "named tool lookup not supported with compaction"},
		"auto":                     {choice(fantasy.ToolChoiceAuto), true, "auto", ""},
		"none":                     {choice(fantasy.ToolChoiceNone), true, "none", ""},
		"required, not compacting": {choice(fantasy.ToolChoiceRequired), false, "required", ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, bodies := newCapturingResponsesServer(onDemandReply())
			defer server.Close()

			var options fantasy.ProviderOptions
			if tt.compact {
				options = compactOptions(nil)
			}
			response, err := newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
				Prompt: testPrompt, Tools: []fantasy.Tool{lookup}, ToolChoice: tt.choice, ProviderOptions: options,
			})
			require.NoError(t, err)
			body := awaitBody(t, bodies)
			require.Len(t, body["tools"], 1, "the tools still go")
			if tt.sent == nil {
				require.NotContains(t, body, "tool_choice")
			} else {
				require.Equal(t, tt.sent, body["tool_choice"])
			}
			var details string
			for _, w := range response.Warnings {
				if w.Setting == "ToolChoice" {
					details = w.Details
				}
			}
			require.Equal(t, tt.details, details)
		})
	}
}

func TestResponsesStream_CompactsOnDemand(t *testing.T) {
	t.Parallel()

	var item map[string]any
	require.NoError(t, json.Unmarshal([]byte(onDemandItem), &item))
	event := func(payload map[string]any) string {
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		return responsesSSEEvent(payload["type"].(string), string(data))
	}
	sms := newStreamingMockServer()
	defer sms.close()
	sms.chunks = []string{
		event(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_od", "status": "in_progress", "output": []any{}}}),
		event(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "compaction", "id": "cmp_od", "encrypted_content": "gAAAAB-partial"}}),
		event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item}),
		event(map[string]any{"type": "response.completed", "response": map[string]any{
			"id": "resp_od", "status": "completed", "output": []any{},
			"usage": map[string]any{"input_tokens": 11481, "output_tokens": 293, "total_tokens": 11774},
		}}),
	}

	stream, err := newResponsesProvider(t, sms.server.URL).Stream(context.Background(), fantasy.Call{Prompt: testPrompt, ProviderOptions: compactOptions(nil)})
	require.NoError(t, err)
	var compaction *ResponsesCompactionMetadata
	var finish fantasy.FinishReason
	stream(func(part fantasy.StreamPart) bool {
		switch part.Type {
		case fantasy.StreamPartTypeReasoningEnd:
			compaction = GetCompactionMetadata(fantasy.ProviderOptions(part.ProviderMetadata))
		case fantasy.StreamPartTypeFinish:
			finish = part.FinishReason
		}
		return true
	})
	require.NotNil(t, compaction)
	require.JSONEq(t, onDemandItem, string(compaction.Item))
	require.Equal(t, fantasy.FinishReasonStop, finish)
}

func TestParseResponsesOptions_Compact(t *testing.T) {
	t.Parallel()

	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"compact":true}`), &config))
	options, err := ParseResponsesOptions(config)
	require.NoError(t, err)
	require.NotNil(t, options.Compact)
	require.True(t, *options.Compact)
}
