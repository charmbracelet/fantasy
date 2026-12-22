package fantasy

import (
	"encoding/json/v2"
	"reflect"
	"testing"
)

func TestSanitize(t *testing.T) {
	own := ProducerOf("messages", "claude-a")
	signed := func(producer string) Part {
		return Part{Kind: PartReasoning, Reasoning: &Reasoning{Text: "think", Signature: []byte("s"), Encrypted: []byte("e"), ID: "rs_1", Producer: producer}}
	}
	stripped := func(producer string) Part {
		return Part{Kind: PartReasoning, Reasoning: &Reasoning{Text: "think", Producer: producer}}
	}
	provider := func(producer string) Part {
		return Part{Kind: PartProvider, Provider: &ProviderBlock{Producer: producer, Type: "web_search", Data: []byte(`{}`)}}
	}
	redacted := Part{Kind: PartReasoning, Reasoning: &Reasoning{Encrypted: []byte("e"), Producer: "chatcompletions:x"}}
	textOnly := Part{Kind: PartReasoning, Reasoning: &Reasoning{Text: "t", Producer: "chatcompletions:x"}}
	asst := func(parts ...Part) Message { return Message{Role: RoleAssistant, Parts: parts} }
	// annotated is a text part citing with both APIs' shapes, one of them
	// the producer Sanitize is told to keep only.
	annotated := func() Part {
		p := TextPart("x")
		p.Annotations = []Annotation{
			{Producer: "messages:claude-a", Type: "char_location", Title: "T", CitedText: "c", Start: 1, End: 2, Raw: []byte(`{"type":"char_location"}`)},
			{Producer: "responses:gpt", Type: "url_citation", URL: "https://example.com", Start: 3, End: 4, Raw: []byte(`{"type":"url_citation","url":"https://example.com"}`)},
		}
		return p
	}

	for _, tc := range []struct {
		name       string
		api, model string
		in, want   []Message
	}{
		{"own producer kept", "messages", "claude-a",
			[]Message{asst(signed(own), provider(own), TextPart("x"))},
			[]Message{asst(signed(own), provider(own), TextPart("x"))}},
		{"tag ignored", "messages", "claude-a",
			[]Message{asst(signed(own + "#acct"))},
			[]Message{asst(signed(own + "#acct"))}},
		{"empty model matches any", "messages", "",
			[]Message{asst(signed(own))},
			[]Message{asst(signed(own))}},
		{"other model stripped", "messages", "claude-b",
			[]Message{User("q"), asst(signed(own), provider(own), TextPart("x"))},
			[]Message{User("q"), asst(stripped(own), TextPart("x"))}},
		{"other api stripped", "responses", "gpt",
			[]Message{asst(signed(own))},
			[]Message{asst(stripped(own))}},
		{"no text dropped", "messages", "claude-a",
			[]Message{asst(redacted, TextPart("x"))},
			[]Message{asst(TextPart("x"))}},
		{"emptied message dropped", "messages", "claude-a",
			[]Message{User("q"), asst(redacted), User("r")},
			[]Message{User("q"), User("r")}},
		{"text-only foreign untouched", "messages", "claude-a",
			[]Message{asst(textOnly)},
			[]Message{asst(textOnly)}},
		{"annotations kept whatever their producer", "messages", "claude-a",
			[]Message{asst(annotated())},
			[]Message{asst(annotated())}},
		{"annotations kept when the reasoning is stripped", "messages", "claude-b",
			[]Message{User("q"), asst(signed(own), annotated())},
			[]Message{User("q"), asst(stripped(own), annotated())}},
		{"nil", "messages", "claude-a", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := json.Marshal(tc.in)
			got := Sanitize(tc.in, tc.api, tc.model)
			if !reflect.DeepEqual(got, tc.want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(tc.want)
				t.Fatalf("got  %s\nwant %s", g, w)
			}
			if after, _ := json.Marshal(tc.in); string(after) != string(before) {
				t.Fatalf("input mutated:\n%s\n%s", before, after)
			}
		})
	}
}

func TestSanitizeCopyOnWrite(t *testing.T) {
	in := []Message{User("q"), {Role: RoleAssistant, Parts: []Part{TextPart("a")}}}
	if out := Sanitize(in, "messages", "m"); &out[0] != &in[0] {
		t.Fatal("unchanged input was copied")
	}
	if n := testing.AllocsPerRun(100, func() { Sanitize(in, "messages", "m") }); n != 0 {
		t.Fatalf("%v allocs on clean input", n)
	}
	in = append(in, Message{Role: RoleAssistant, Parts: []Part{{Kind: PartProvider, Provider: &ProviderBlock{Producer: "x:y"}}, TextPart("b")}})
	out := Sanitize(in, "messages", "m")
	if &out[0].Parts[0] != &in[0].Parts[0] {
		t.Fatal("unchanged message parts were copied")
	}
	if len(in[2].Parts) != 2 || len(out[2].Parts) != 1 {
		t.Fatalf("in %v out %v", in[2].Parts, out[2].Parts)
	}
}
