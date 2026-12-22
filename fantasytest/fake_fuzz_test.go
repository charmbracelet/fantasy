package fantasytest

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

type poolPart struct {
	name string
	part fantasy.Part
	bad  bool // the Fake cannot make it valid and must refuse the turn
}

// fuzzPool covers every way a scripted part can be incomplete or wrong.
func fuzzPool() []poolPart {
	tc := func(c fantasy.ToolCall) fantasy.Part { return fantasy.ToolCallPart(c) }
	reasoning := func(r *fantasy.Reasoning) fantasy.Part {
		return fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r}
	}
	provider := func(p *fantasy.ProviderBlock) fantasy.Part {
		return fantasy.Part{Kind: fantasy.PartProvider, Provider: p}
	}
	return []poolPart{
		{"text", fantasy.TextPart("héllo wörld"), false},
		{"text-empty", fantasy.TextPart(""), false},
		{"text-1rune", fantasy.TextPart("é"), false},
		{"text-badutf8", fantasy.TextPart("\xff\xfe\xfd"), false},
		{"reasoning", reasoning(&fantasy.Reasoning{Text: "think", Signature: []byte("s")}), false},
		{"reasoning-nil", fantasy.Part{Kind: fantasy.PartReasoning}, false},
		{"reasoning-tagged", reasoning(&fantasy.Reasoning{Text: "t", Producer: "fake:m#key1"}), false},
		{"reasoning-foreign", reasoning(&fantasy.Reasoning{Text: "t", Producer: "messages:claude"}), true},
		{"call", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`{"a":1}`)}), false},
		{"call-noinput", tc(fantasy.ToolCall{ID: "c", Name: "n"}), false},
		{"call-noid", tc(fantasy.ToolCall{Name: "n", Input: jsontext.Value(`{}`)}), false},
		{"call-ws-input", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(` {"a": 1} `)}), false},
		{"call-scalar", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`3`)}), false},
		{"call-noname", tc(fantasy.ToolCall{ID: "c"}), true},
		{"call-nilptr", fantasy.Part{Kind: fantasy.PartToolCall}, true},
		{"call-badjson", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`{"a":`)}), true},
		{"call-badutf8", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value("{\"a\":\"\xff\"}")}), true},
		{"invalid-partial", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`{"text":"1,2,`), Invalid: true}), false},
		{"invalid-quoted", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`"{\"text\":"`), Invalid: true}), false},
		{"invalid-empty", tc(fantasy.ToolCall{ID: "c", Name: "n", Invalid: true}), false},
		{"invalid-emptystr", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`""`), Invalid: true}), false},
		{"invalid-openquote", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`"abc`), Invalid: true}), false},
		{"invalid-wsquote", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(` "abc`), Invalid: true}), false},
		{"invalid-badutf8", tc(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value("{\"a\":\"\xff"), Invalid: true}), true},
		{"provider", provider(&fantasy.ProviderBlock{Type: "x", Data: jsontext.Value(`{}`)}), false},
		{"provider-nil", fantasy.Part{Kind: fantasy.PartProvider}, true},
		{"provider-nodata", provider(&fantasy.ProviderBlock{Type: "x"}), true},
		{"provider-notype", provider(&fantasy.ProviderBlock{Data: jsontext.Value(`{}`)}), true},
		{"provider-foreign", provider(&fantasy.ProviderBlock{Type: "x", Data: jsontext.Value(`{}`), Producer: "other:m"}), true},
		{"file", fantasy.FilePart("image/png", []byte{1, 2}), false},
		{"toolresult", fantasy.ToolResultPart(fantasy.ToolResult{CallID: "c"}), false},
		{"zero", fantasy.Part{}, true},
		{"unknown-kind", fantasy.Part{Kind: 99}, true},
	}
}

// FuzzFake builds turns from the pool and checks that every stream the
// Fake returns passes Check, and that it refuses exactly the turns with
// a part it cannot make valid, naming the turn and the first such part.
func FuzzFake(f *testing.F) {
	f.Add([]byte{0, 4, 8, 0x00})
	f.Add([]byte{13, 0x10})
	f.Add([]byte{17, 18, 19, 20, 21, 22, 0x3f})
	f.Add([]byte{0xff})
	pool := fuzzPool()
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		flags, picks := data[len(data)-1], data[:len(data)-1]
		var turn Turn
		firstBad := -1
		var names []string
		for i, b := range picks[:min(len(picks), 6)] {
			p := pool[int(b)%len(pool)]
			turn.Parts = append(turn.Parts, p.part)
			names = append(names, p.name)
			if p.bad && firstBad < 0 {
				firstBad = i
			}
		}
		if flags&1 != 0 {
			turn.Usage = fantasy.Usage{InputTokens: 3}
		}
		turn.Finish = fantasy.FinishReason(flags >> 1 & 3)
		switch flags >> 3 & 3 {
		case 1:
			turn.Err = errors.New("connection reset")
		case 2:
			turn.Err = fmt.Errorf("wrapped: %w", &fantasy.Error{Kind: fantasy.ErrRateLimit})
		}
		stopAt := -1
		if flags&0x20 != 0 {
			stopAt = int(flags>>6) + 1
		}
		fake := &Fake{Turns: []Turn{turn}}
		rec := &tb{TB: t}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var final error
		n := 0
		for _, err := range Check(rec, "fake", fake).Stream(ctx, &fantasy.Request{Model: "m"}) {
			if n++; n == stopAt {
				cancel()
			}
			if err != nil {
				final = err
			}
		}
		if len(rec.errs) > 0 {
			t.Fatalf("parts %v flags %#x: contract violations %q", names, flags, rec.errs)
		}
		refused := fantasy.KindOf(final) == fantasy.ErrInvalidRequest
		if refused != (firstBad >= 0) {
			t.Fatalf("parts %v: refused=%v (%v), want refusal %v", names, refused, final, firstBad >= 0)
		}
		if refused && !strings.Contains(final.Error(), fmt.Sprintf("turn 1 part %d:", firstBad)) {
			t.Fatalf("parts %v: refusal %q does not name part %d", names, final, firstBad)
		}
	})
}
