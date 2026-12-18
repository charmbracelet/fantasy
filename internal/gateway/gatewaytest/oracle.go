// Package gatewaytest replays v1's recorded chat-completions cassettes
// through an adapter's client and checks the result three ways: against an
// oracle computed from the raw response body with generic JSON decoding,
// against the stream contract (providertest.Check), and the sent request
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
	// Crypto lists each signature ("sig:...") and encrypted element
	// ("enc:<data>|<id>") of reasoning_details, in order.
	Crypto  []string
	Formats map[string]bool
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
			if details, _ := d["reasoning_details"].([]any); len(details) > 0 {
				for _, x := range details {
					x := x.(object)
					e.Reasoning += str(x, "text") + str(x, "summary")
					format := str(x, "format")
					if format == "" {
						format = gateway.FormatUnknown
					}
					e.Formats[format] = true
					if s := str(x, "signature"); s != "" && str(x, "type") != gateway.TypeEncrypted {
						e.Crypto = append(e.Crypto, "sig:"+s)
					}
					if str(x, "type") == gateway.TypeEncrypted && str(x, "data") != "" {
						e.Crypto = append(e.Crypto, "enc:"+str(x, "data")+"|"+str(x, "id"))
					}
				}
			} else {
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
			e.Usage = e.Usage.Merge(fantasy.Usage{InputTokens: p, OutputTokens: comp, ReasoningTokens: r,
				CacheReadTokens: num(pd, "cached_tokens"), CacheWriteTokens: num(pd, "cache_write_tokens"), CostUSD: cost})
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
	var crypto []string
	for i, p := range got.Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			text += p.Text
		case fantasy.PartReasoning:
			r := p.Reasoning
			reasoning += r.Text
			switch {
			case len(r.Encrypted) > 0:
				crypto = append(crypto, "enc:"+string(r.Encrypted)+"|"+string(r.Signature))
			case len(r.Signature) > 0:
				crypto = append(crypto, "sig:"+string(r.Signature))
			}
			f, ok := gateway.FormatOf(gw, model, r.Producer)
			switch {
			case gw == "":
				if r.Producer != fantasy.ProducerOf("chatcompletions", model) {
					t.Errorf("part %d: producer %q", i, r.Producer)
				}
			case !ok || !want.Formats[f] && !(len(want.Formats) == 0 && f == gateway.FormatUnknown):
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
