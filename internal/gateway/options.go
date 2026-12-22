package gateway

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/wire"
)

// Reasoning is the body's reasoning object, shared by both gateways.
type Reasoning struct {
	Effort    string
	MaxTokens int
	Exclude   bool
	Enabled   *bool
}

// ReasoningOf maps a fantasy reasoning request: a budget becomes
// max_tokens, an effort the effort level, and neither just enables it.
func ReasoningOf(rc *fantasy.ReasoningConfig) Reasoning {
	effort := wire.OpenAIEffort(rc.Effort)
	switch {
	case rc.Budget > 0:
		return Reasoning{MaxTokens: rc.Budget}
	case effort != "":
		return Reasoning{Effort: effort}
	}
	on := true
	return Reasoning{Enabled: &on}
}

// JSON encodes r.
func (r Reasoning) JSON() jsontext.Value {
	e := jsonw.Enc{}
	o := e.Object(nil)
	o.Bool("enabled", r.Enabled)
	o.Str("effort", r.Effort)
	o.OptInt("max_tokens", int64(r.MaxTokens))
	o.Flag("exclude", r.Exclude)
	o.End()
	return e.B
}

// SetReasoning sends r as the reasoning object in place of
// reasoning_effort, unless chatcompletions.Options.Extra already set it.
func SetReasoning(w *chatcompletions.Request, r Reasoning) {
	w.ReasoningEffort = ""
	SetDefault(w, "reasoning", r.JSON())
}

// ApplyReasoning sends the reasoning object both gateways take: r when the
// request's own Options set one, else what the fantasy request asks for in
// rc; with neither it sends none.
func ApplyReasoning(w *chatcompletions.Request, r *Reasoning, rc *fantasy.ReasoningConfig) {
	switch {
	case r != nil:
		SetReasoning(w, *r)
	case rc != nil:
		SetReasoning(w, ReasoningOf(rc))
	}
}

// SetDefault sets a top-level member unless chatcompletions.Options.Extra
// already did.
func SetDefault(w *chatcompletions.Request, k string, v jsontext.Value) {
	if _, ok := w.Extra[k]; !ok {
		SetExtra(&w.Extra, k, v)
	}
}

// Strings writes a non-empty string array member.
func Strings(o *jsonw.Obj, e *jsonw.Enc, k string, v []string) {
	if len(v) > 0 && o.Name(k) {
		e.List(len(v), func(i int) { e.Str(v[i]) })
	}
}
