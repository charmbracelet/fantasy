// Package gatewaytest replays v1's recorded chat-completions cassettes
// through an adapter's client and checks the result three ways: against an
// oracle computed from the raw response body with generic JSON decoding,
// against the stream contract (fantasytest.Check), and the sent request
// against the recorded one.
package gatewaytest

import (
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/gateway"
)

// Expected is what a recorded response implies.
type Expected struct {
	Text, Reasoning string
	Calls           []Call
	Finish          fantasy.FinishReason
	Usage           fantasy.Usage
	ID, Model       string
	// Crypto lists each signature with the text of the block it signs
	// ("sig:<signature>|<text>": the reasoning.text of its format since the
	// last signature) and each encrypted element ("enc:<data>|<id>"), in
	// order.
	Crypto  []string
	Formats map[string]bool
	// IDs are the distinct element ids, in order of first appearance.
	IDs []string
}

// Call is a tool call.
type Call struct{ ID, Name, Args string }

type object = map[string]any

func str(m object, k string) string { s, _ := m[k].(string); return s }

func num(m object, k string) int64 { f, _ := m[k].(float64); return int64(f) }

// Oracle computes Expected from a raw body: SSE chunks or one JSON reply.
func Oracle(t testing.TB, body string) Expected {
	t.Helper()
	e := Expected{Formats: map[string]bool{}}
	var finish string
	byIndex := map[float64]int{}
	block := map[string]string{} // unsigned reasoning.text per format
	var chunks []object
	if b := strings.TrimSpace(body); strings.HasPrefix(b, "{") {
		var c object
		if err := json.Unmarshal([]byte(b), &c); err != nil {
			t.Fatalf("oracle: %v", err)
		}
		chunks = append(chunks, c)
	}
	for line := range strings.SplitSeq(body, "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		data = strings.TrimSpace(data)
		if !ok || !strings.HasPrefix(data, "{") {
			continue
		}
		var c object
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatalf("oracle: %v", err)
		}
		chunks = append(chunks, c)
	}
	for _, c := range chunks {
		if e.ID == "" {
			e.ID, e.Model = str(c, "id"), str(c, "model")
		}
		choices, _ := c["choices"].([]any)
		for _, ch := range choices {
			ch := ch.(object)
			if fr := str(ch, "finish_reason"); fr != "" {
				finish = fr
			}
			d, ok := ch["delta"].(object)
			if !ok {
				d, _ = ch["message"].(object)
			}
			details, _ := d["reasoning_details"].([]any)
			// Details without text do not stand in for the plain reasoning.
			detailText := ""
			for _, x := range details {
				detailText += str(x.(object), "text") + str(x.(object), "summary")
			}
			e.Reasoning += detailText
			if len(details) > 0 {
				for _, x := range details {
					x := x.(object)
					format := str(x, "format")
					if format == "" {
						format = gateway.FormatUnknown
					}
					e.Formats[format] = true
					if id := str(x, "id"); id != "" && !slices.Contains(e.IDs, id) {
						e.IDs = append(e.IDs, id)
					}
					if str(x, "type") == gateway.TypeText {
						block[format] += str(x, "text")
						if s := str(x, "signature"); s != "" {
							e.Crypto = append(e.Crypto, "sig:"+s+"|"+block[format])
							delete(block, format)
						}
					}
					if str(x, "type") == gateway.TypeEncrypted && str(x, "data") != "" {
						e.Crypto = append(e.Crypto, "enc:"+str(x, "data")+"|"+str(x, "id"))
					}
				}
			}
			if detailText == "" {
				for _, k := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
					if s := str(d, k); s != "" {
						e.Reasoning += s
						break
					}
				}
			}
			e.Text += str(d, "content")
			tcs, _ := d["tool_calls"].([]any)
			for n, tc := range tcs {
				tc := tc.(object)
				idx, ok := tc["index"].(float64)
				if !ok {
					idx = float64(1000 + n) // whole calls in a JSON reply
				}
				fn, _ := tc["function"].(object)
				if i, ok := byIndex[idx]; ok {
					e.Calls[i].Args += str(fn, "arguments")
					continue
				}
				byIndex[idx] = len(e.Calls)
				e.Calls = append(e.Calls, Call{str(tc, "id"), str(fn, "name"), str(fn, "arguments")})
			}
		}
		if u, ok := c["usage"].(object); ok {
			pd, _ := u["prompt_tokens_details"].(object)
			cd, _ := u["completion_tokens_details"].(object)
			p, comp, total, r := num(u, "prompt_tokens"), num(u, "completion_tokens"), num(u, "total_tokens"), num(cd, "reasoning_tokens")
			if r > 0 && (p+comp+r == total || r > comp) {
				comp += r // reasoning reported outside completion_tokens
			}
			cost, _ := u["cost"].(float64)
			e.Usage = e.Usage.Merge(fantasy.Usage{
				InputTokens: p, OutputTokens: comp, ReasoningTokens: r,
				CacheReadTokens: num(pd, "cached_tokens"), CacheWriteTokens: num(pd, "cache_write_tokens"), CostUSD: cost,
			})
		}
	}
	switch {
	case finish == "tool_calls" || (finish == "stop" || finish == "") && len(e.Calls) > 0:
		e.Finish = fantasy.FinishToolCalls
	case finish == "stop":
		e.Finish = fantasy.FinishStop
	case finish == "length":
		e.Finish = fantasy.FinishLength
	}
	return e
}

// Check compares a collected response for model with the oracle. gw is
// the gateway name in reasoning Producers, "" for plain chat completions.
func Check(t testing.TB, gw, model string, got *fantasy.Response, want Expected) {
	t.Helper()
	var text, reasoning string
	var calls []Call
	var crypto, ids []string
	block := map[string]string{} // unsigned reasoning text per producer
	for i, p := range got.Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			text += p.Text
		case fantasy.PartReasoning:
			r := p.Reasoning
			reasoning += r.Text
			if r.ID != "" && !slices.Contains(ids, r.ID) {
				ids = append(ids, r.ID)
			}
			f, ok := gateway.FormatOf(gw, model, r.Producer)
			if len(r.Signature) > 0 && f != gateway.FormatAnthropic {
				t.Errorf("part %d: Signature %.40q outside an Anthropic block (%s)", i, r.Signature, r.Producer)
			}
			switch {
			case len(r.Encrypted) > 0:
				crypto = append(crypto, "enc:"+string(r.Encrypted)+"|"+r.ID)
			case len(r.Signature) > 0:
				// A signature signs its part's text and any unsigned text
				// of the same producer before it (split by a tool call).
				crypto = append(crypto, "sig:"+string(r.Signature)+"|"+block[r.Producer]+r.Text)
				delete(block, r.Producer)
			default:
				block[r.Producer] += r.Text
			}
			switch {
			case gw == "":
				if r.Producer != fantasy.ProducerOf("chatcompletions", model) {
					t.Errorf("part %d: producer %q", i, r.Producer)
				}
			case !ok || !want.Formats[f] && (len(want.Formats) != 0 || f != gateway.FormatUnknown):
				t.Errorf("part %d: producer %q, want a format in %v", i, r.Producer, want.Formats)
			}
		case fantasy.PartToolCall:
			calls = append(calls, Call{p.ToolCall.ID, p.ToolCall.Name, string(p.ToolCall.Input)})
		}
	}
	if text != want.Text {
		t.Errorf("text:\n got %q\nwant %q", text, want.Text)
	}
	if reasoning != want.Reasoning {
		t.Errorf("reasoning:\n got %q\nwant %q", reasoning, want.Reasoning)
	}
	if !slices.Equal(crypto, want.Crypto) {
		t.Errorf("reasoning crypto:\n got %.200q\nwant %.200q", crypto, want.Crypto)
	}
	if !slices.Equal(ids, want.IDs) {
		t.Errorf("reasoning ids: got %q want %q", ids, want.IDs)
	}
	if len(calls) != len(want.Calls) {
		t.Fatalf("calls: got %v want %v", calls, want.Calls)
	}
	for i := range calls {
		g, w := calls[i], want.Calls[i]
		if g.ID != w.ID || g.Name != w.Name || !SameJSON(g.Args, w.Args) {
			t.Errorf("call %d: got %+v want %+v", i, g, w)
		}
	}
	if got.Finish != want.Finish {
		t.Errorf("finish: got %v want %v", got.Finish, want.Finish)
	}
	if got.Usage != want.Usage {
		t.Errorf("usage: got %+v want %+v", got.Usage, want.Usage)
	}
	if got.Info.ID != want.ID || got.Info.Model != want.Model {
		t.Errorf("info: got %q %q want %q %q", got.Info.ID, got.Info.Model, want.ID, want.Model)
	}
}

// SameJSON reports whether a and b are the same JSON value.
func SameJSON(a, b string) bool {
	if a == b {
		return true
	}
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func short(v any) string {
	if v == nil {
		return "<absent>"
	}
	s := fmt.Sprint(v)
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}
