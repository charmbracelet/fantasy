package bench

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// SizeTolerance is how far a library's request body may be from fantasy
// v2's for the same API, as a fraction. The known spread is escaping
// (v1 anthropic, google and bedrock, anthropic-sdk-go and genai write <>&
// as \u003c..., 6 bytes instead of 1) and the allowed default fields
// below: at most 1.27% on the 1.8 MB request.
const SizeTolerance = 0.02

// rule says how one library's request may legitimately differ from
// fantasy v2's for the same conversation. Everything else is a failure:
// a benchmark of a library that sends less (or more) would not be
// measuring the same work.
type rule struct {
	// normalize rewrites the library's decoded body where it says the same
	// thing in another form, so the content is still compared.
	normalize func(map[string]any)
	// allow lists Diff entries that are the library's own defaults, each
	// matched as a prefix of "path: what". Keep them as specific as the
	// entry allows (include the value when it is short).
	allow []string
}

// rules, keyed by libs.Lib.Key. Libraries without an entry must match
// exactly.
var rules = map[string]rule{
	// v1 openaicompat always sends strict:false on function tools.
	key(bf.ChatCompletions, libs.RoleV1): {allow: []string{
		"$.tools[*].function.strict: extra (false)",
	}},
	// v1 anthropic always sends disable_parallel_tool_use:false and an
	// empty required list for tools without required properties.
	key(bf.Messages, libs.RoleV1): {allow: []string{
		"$.tool_choice.disable_parallel_tool_use: extra (false)",
		"$.tools[*].input_schema.required: extra ([])",
	}},
	// Same anthropic converter as messages, over Bedrock InvokeModel.
	key(bf.Invoke, libs.RoleV1): {allow: []string{
		"$.tools[*].input_schema.required: extra ([])",
	}},
	// v1 openai puts the system prompt in input[0] as a system message
	// (normalized back into instructions) and sends strict:false.
	key(bf.Responses, libs.RoleV1): {normalize: systemToInstructions, allow: []string{
		"$.tools[*].strict: extra (false)",
	}},
	// v1 google converts schemas to the OpenAPI subset (uppercase types,
	// some keywords dropped) in parameters instead of sending the JSON
	// Schema in parametersJsonSchema; names the function result "result"
	// (normalized to v2's "output" so the text is compared); sets the
	// system instruction's role and an explicit AUTO tool config.
	key(bf.GenerateContent, libs.RoleV1): {normalize: resultToOutput, allow: []string{
		"$.tools[*].functionDeclarations[*].parameters: extra (",
		"$.tools[*].functionDeclarations[*].parametersJsonSchema: only in reference (",
		`$.systemInstruction.role: extra ("user")`,
		// Diff truncates values to 37 bytes, hence the cut.
		`$.toolConfig: extra ({"functionCallingConfig":{"mode":"AUT`,
	}},
	// genai fills in the system instruction's role.
	key(bf.GenerateContent, libs.RoleSDK): {allow: []string{
		`$.systemInstruction.role: extra ("user")`,
	}},
}

func key(api, role string) string { return "api=" + api + "/role=" + role }

// canonical rewrites both sides of a comparison for API-level forms that
// are equivalent on the wire.
func canonical(api string, m map[string]any) {
	if api != bf.Responses {
		return
	}
	// Message content may be a string or a list of input_text/output_text
	// parts (openai-go's easy messages send strings); "type":"message" is
	// optional on items with a role.
	items, _ := m["input"].([]any)
	for _, it := range items {
		item, ok := it.(map[string]any)
		if !ok || item["role"] == nil {
			continue
		}
		if item["type"] == "message" {
			delete(item, "type")
		}
		parts, ok := item["content"].([]any)
		if !ok {
			continue
		}
		if s, ok := joinText(parts); ok {
			item["content"] = s
		}
	}
}

// joinText concatenates parts that are all bare input_text/output_text.
func joinText(parts []any) (string, bool) {
	var text strings.Builder
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		s, ok := pm["text"].(string)
		if !ok || len(pm) != 2 || (pm["type"] != "input_text" && pm["type"] != "output_text") {
			return "", false
		}
		text.WriteString(s)
	}
	return text.String(), true
}

func systemToInstructions(m map[string]any) {
	items, _ := m["input"].([]any)
	if len(items) == 0 {
		return
	}
	first, _ := items[0].(map[string]any)
	if first["role"] != "system" && first["role"] != "developer" {
		return
	}
	if _, ok := m["instructions"]; ok {
		return
	}
	m["instructions"] = first["content"]
	m["input"] = items[1:]
}

func resultToOutput(m map[string]any) {
	contents, _ := m["contents"].([]any)
	for _, c := range contents {
		cm, _ := c.(map[string]any)
		parts, _ := cm["parts"].([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			fr, _ := pm["functionResponse"].(map[string]any)
			resp, _ := fr["response"].(map[string]any)
			if v, ok := resp["result"]; ok && len(resp) == 1 {
				resp["output"] = v
				delete(resp, "result")
			}
		}
	}
}

// RequestCheck is the comparison of one library's request with fantasy
// v2's for the same API.
type RequestCheck struct {
	Allowed    []string // differences covered by the library's rule
	Rules      []string // the allow entries those differences matched
	Unexpected []string // differences that fail the check
	SizeDelta  float64  // (len(body)-len(ref))/len(ref)
}

// Err reports unexpected differences or a body size outside SizeTolerance.
func (c RequestCheck) Err() error {
	var errs []string
	if c.SizeDelta > SizeTolerance || c.SizeDelta < -SizeTolerance {
		errs = append(errs, fmt.Sprintf("body size %+.2f%% (tolerance ±%.0f%%)", 100*c.SizeDelta, 100*SizeTolerance))
	}
	if len(c.Unexpected) > 0 {
		errs = append(errs, "unexpected differences: "+strings.Join(c.Unexpected, "; "))
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(errs, "; "))
}

// CheckRequest compares body, sent by l, with ref, fantasy v2's request
// for the same API and conversation.
func CheckRequest(l libs.Lib, ref, body []byte) (RequestCheck, error) {
	var x, y map[string]any
	if err := json.Unmarshal(ref, &x); err != nil {
		return RequestCheck{}, fmt.Errorf("reference: %w", err)
	}
	if err := json.Unmarshal(body, &y); err != nil {
		return RequestCheck{}, err
	}
	r := rules[l.Key()]
	if r.normalize != nil {
		r.normalize(y)
	}
	canonical(l.API, x)
	canonical(l.API, y)
	c := RequestCheck{SizeDelta: float64(len(body)-len(ref)) / float64(len(ref))}
	for _, d := range diffValues(x, y) {
		ok := false
		for _, a := range r.allow {
			if strings.HasPrefix(d, a) {
				ok = true
				if !slices.Contains(c.Rules, a) {
					c.Rules = append(c.Rules, a)
				}
				break
			}
		}
		if ok {
			c.Allowed = append(c.Allowed, d)
		} else {
			c.Unexpected = append(c.Unexpected, d)
		}
	}
	return c, nil
}
