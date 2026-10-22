package openai

import (
	"encoding/json"
	"fmt"

	"charm.land/fantasy"
	"github.com/charmbracelet/openai-go/packages/param"
	"github.com/charmbracelet/openai-go/responses"
)

// The Responses API can compact a long conversation on the server. Past a
// token threshold (ContextManagement) it replaces the conversation so far
// with one compaction item, opaque and encrypted, and carries on with the
// turn. On demand (Compact) it answers with only that item. Either way the
// item is kept here as reasoning content with ResponsesCompactionMetadata,
// the way the Anthropic provider keeps its compaction block, and the next
// request sends it back unchanged in its input.

// TypeResponsesCompactionMetadata is the type identifier of
// ResponsesCompactionMetadata.
const TypeResponsesCompactionMetadata = Name + ".responses.compaction_metadata"

func init() {
	fantasy.RegisterProviderType(TypeResponsesCompactionMetadata, func(data []byte) (fantasy.ProviderOptionsData, error) {
		var v ResponsesCompactionMetadata
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		return &v, nil
	})
}

// ResponsesContextManagementType is the kind of a context management entry.
type ResponsesContextManagementType string

// ResponsesContextManagementCompaction compacts the conversation once it
// passes CompactThreshold tokens. It is the only kind the API has.
const ResponsesContextManagementCompaction ResponsesContextManagementType = "compaction"

// ResponsesContextManagement is one entry of a request's context_management.
type ResponsesContextManagement struct {
	Type ResponsesContextManagementType `json:"type"`
	// CompactThreshold is the token count at which the server compacts.
	// Left nil, none is sent.
	CompactThreshold *int64 `json:"compact_threshold,omitempty"`
}

// ResponsesCompactionMetadata keeps a compaction item exactly as the API
// sent it. It rides on a reasoning part, whose text is empty because the
// item has no readable summary.
type ResponsesCompactionMetadata struct {
	Item json.RawMessage `json:"item"`
}

// Options implements the ProviderOptions interface.
func (*ResponsesCompactionMetadata) Options() {}

// MarshalJSON implements custom JSON marshaling with type info for
// ResponsesCompactionMetadata.
func (m ResponsesCompactionMetadata) MarshalJSON() ([]byte, error) {
	type plain ResponsesCompactionMetadata
	return fantasy.MarshalProviderType(TypeResponsesCompactionMetadata, plain(m))
}

// UnmarshalJSON implements custom JSON unmarshaling with type info for
// ResponsesCompactionMetadata.
func (m *ResponsesCompactionMetadata) UnmarshalJSON(data []byte) error {
	type plain ResponsesCompactionMetadata
	var p plain
	if err := fantasy.UnmarshalProviderType(data, &p); err != nil {
		return err
	}
	*m = ResponsesCompactionMetadata(p)
	return nil
}

// GetCompactionMetadata returns the compaction item a part or a piece of
// content carries, or nil when it carries none.
func GetCompactionMetadata(providerOptions fantasy.ProviderOptions) *ResponsesCompactionMetadata {
	if m, ok := providerOptions[Name].(*ResponsesCompactionMetadata); ok {
		return m
	}
	return nil
}

// contextManagementParams is the request's context_management, one entry
// for each the caller set.
func contextManagementParams(entries []ResponsesContextManagement) []responses.ResponseNewParamsContextManagement {
	var out []responses.ResponseNewParamsContextManagement
	for _, e := range entries {
		entry := responses.ResponseNewParamsContextManagement{Type: string(e.Type)}
		if e.CompactThreshold != nil {
			entry.CompactThreshold = param.NewOpt(*e.CompactThreshold)
		}
		out = append(out, entry)
	}
	return out
}

// compactionContent is a compaction item as reasoning content. raw is the
// item's JSON as the API sent it.
func compactionContent(raw string) fantasy.ReasoningContent {
	return fantasy.ReasoningContent{
		ProviderMetadata: fantasy.ProviderMetadata{Name: &ResponsesCompactionMetadata{Item: json.RawMessage(raw)}},
	}
}

// compactionStreamID names a streamed compaction item's reasoning parts.
// The API may leave the item's id out, so the output index stands in.
func compactionStreamID(itemID string, outputIndex int64) string {
	if itemID != "" {
		return itemID
	}
	return fmt.Sprintf("compaction-%d", outputIndex)
}

// compactionInputItem is a kept compaction item as an input item, its
// JSON sent exactly as it came.
func compactionInputItem(item json.RawMessage) responses.ResponseInputItemUnionParam {
	compaction := param.Override[responses.ResponseCompactionItemParam](item)
	return responses.ResponseInputItemUnionParam{OfCompaction: &compaction}
}

// compactionTriggerMinOutput is the smallest max_output_tokens the API
// takes beside a compaction trigger. Below it, the request is refused.
const compactionTriggerMinOutput = 20000

// compactionTriggerItem asks the API to compact the conversation now. The
// API refuses it anywhere but last in the input.
func compactionTriggerItem() responses.ResponseInputItemUnionParam {
	return responses.ResponseInputItemUnionParam{OfCompactionTrigger: &responses.ResponseInputItemCompactionTriggerParam{}}
}

// compactionToolChoice is the tool choice a compaction request is sent
// with. A required or named tool choice is dropped, with a warning: the
// API fails such a request with a server error, and a summary runs no
// tools.
func compactionToolChoice(choice responses.ResponseNewParamsToolChoiceUnion, warnings []fantasy.CallWarning) (responses.ResponseNewParamsToolChoiceUnion, []fantasy.CallWarning) {
	var details string
	switch {
	case choice.OfFunctionTool != nil:
		details = fmt.Sprintf("named tool %s not supported with compaction", choice.OfFunctionTool.Name)
	case choice.OfToolChoiceMode.Value == responses.ToolChoiceOptionsRequired:
		details = "required tool choice not supported with compaction"
	default:
		return choice, warnings
	}
	return responses.ResponseNewParamsToolChoiceUnion{}, append(warnings, fantasy.CallWarning{
		Type:    fantasy.CallWarningTypeUnsupportedSetting,
		Setting: "ToolChoice",
		Details: details,
	})
}
