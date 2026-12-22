package gateway

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/transport"
)

// reasoningOf streams one chunk per delta through a client with the
// gateway hooks and returns the reasoning parts.
func reasoningOf(t *testing.T, deltas ...string) []fantasy.Reasoning {
	t.Helper()
	body := ""
	for i, d := range deltas {
		finish := ""
		if i == len(deltas)-1 {
			finish = `,"finish_reason":"stop"`
		}
		body += `data: {"id":"g","model":"m","choices":[{"index":0,"delta":` + d + finish + `}]}` + "\n\n"
	}
	c := &chatcompletions.Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: &sseRT{body: body}}},
		Adapter:   chatcompletions.Adapter{Hooks: func(req *fantasy.Request) chatcompletions.Hooks { return Hooks("gw", req) }},
	}
	r, err := fantasy.Generate(t.Context(), fantasytest.Check(t, "gw", c), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	var out []fantasy.Reasoning
	for _, p := range r.Message.Parts {
		if p.Reasoning != nil {
			out = append(out, *p.Reasoning)
		}
	}
	return out
}

func summary(text, id, format, index string) string {
	return `{"type":"reasoning.summary","summary":"` + text + `","id":"` + id + `","format":"` + format + `","index":` + index + `}`
}

// TestSummarySeparator: the blank line between summaries joins the
// paragraphs of one item, so the first of the next item has none.
func TestSummarySeparator(t *testing.T) {
	const openai, xai = FormatOpenAI, FormatXAI
	details := func(d string) string { return `{"reasoning_details":[` + d + `]}` }
	for _, c := range []struct {
		name   string
		deltas []string
		want   []string
	}{
		{"two items", []string{details(summary("a", "rs_1", openai, "0")), details(summary("b", "rs_2", openai, "1"))}, []string{"a", "b"}},
		{"two items, one delta", []string{details(summary("a", "rs_1", openai, "0") + "," + summary("b", "rs_2", openai, "1"))}, []string{"a", "b"}},
		{"the second item's own paragraphs", []string{details(summary("a", "rs_1", openai, "0")), details(summary("b", "rs_2", openai, "1")), details(summary("c", "", openai, "2"))}, []string{"a", "b\n\nc"}},
		{"another format", []string{details(summary("a", "", openai, "0")), details(summary("b", "", xai, "1"))}, []string{"a", "b"}},
		{"after a signature", []string{details(summary("a", "", openai, "0") + `,{"type":"reasoning.text","signature":"S","format":"` + openai + `"}`), details(summary("b", "", openai, "1"))}, []string{"a", "b"}},
		{"one item", []string{details(summary("a", "rs_1", openai, "0")), details(summary("b", "rs_1", openai, "1"))}, []string{"a\n\nb"}},
		{"one item, id once", []string{details(summary("a", "rs_1", openai, "0")), details(summary("b", "", openai, "1")), details(summary("c", "rs_1", openai, "2"))}, []string{"a\n\nb\n\nc"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := reasoningOf(t, c.deltas...)
			if len(got) != len(c.want) {
				t.Fatalf("parts %+v, want %q", got, c.want)
			}
			for i := range got {
				if got[i].Text != c.want[i] {
					t.Errorf("part %d: %q, want %q", i, got[i].Text, c.want[i])
				}
			}
		})
	}
}

// TestEncryptedKeepsPlainReasoning: a payload with no text of its own does
// not hide the reasoning text beside it.
func TestEncryptedKeepsPlainReasoning(t *testing.T) {
	got := reasoningOf(t, `{"reasoning":"visible","reasoning_details":[{"type":"reasoning.encrypted","data":"ENC"}]}`)
	var text, enc string
	for _, r := range got {
		text += r.Text
		enc += string(r.Encrypted)
	}
	if text != "visible" || enc != "ENC" {
		t.Fatalf("parts %+v", got)
	}
	got = reasoningOf(t, `{"reasoning":"visible","reasoning_details":[{"type":"reasoning.text","text":"visible"},{"type":"reasoning.encrypted","data":"ENC"}]}`)
	if len(got) != 1 || got[0].Text != "visible" || string(got[0].Encrypted) != "ENC" {
		t.Fatalf("parts %+v", got)
	}
}
