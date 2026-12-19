package fantasy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"strings"
	"testing"
)

// cited is a text part carrying one annotation of each producer shape.
func cited() Part {
	return Part{Kind: PartText, Text: "Tokyo has about 14 million residents [1].", Annotations: []Annotation{
		{Producer: ProducerOf("messages", "claude-a"), Type: "web_search_result_location", URL: "https://example.com/tokyo", Title: "Tokyo", CitedText: "14 million", Raw: jsontext.Value(`{"type":"web_search_result_location","url":"https://example.com/tokyo","title":"Tokyo","cited_text":"14 million","encrypted_index":"Eo8B"}`)},
		{Producer: ProducerOf("responses", "gpt-5"), Type: "url_citation", URL: "https://example.com/tokyo", Title: "Tokyo", Start: 27, End: 39, Raw: jsontext.Value(`{"type":"url_citation","url":"https://example.com/tokyo","title":"Tokyo","start_index":27,"end_index":39}`)},
		// No location and nothing typed: Raw alone, as a null entry of an
		// array gives.
		{Producer: ProducerOf("messages", "claude-a") + "#acct", Start: -1, End: -1, Raw: jsontext.Value(`null`)},
	}}
}

// TestAnnotationFrom checks the producer rule is Reasoning's: this API
// and model, any model when none is asked, and a "#tag" ignored.
func TestAnnotationFrom(t *testing.T) {
	a := Annotation{Producer: ProducerOf("messages", "claude-a") + "#acct"}
	for _, tc := range []struct {
		api, model string
		want       bool
	}{
		{"messages", "claude-a", true},
		{"messages", "", true},
		{"messages", "claude-b", false},
		{"responses", "claude-a", false},
		{"", "", false},
	} {
		if got := a.From(tc.api, tc.model); got != tc.want {
			t.Errorf("From(%q, %q) = %v, want %v", tc.api, tc.model, got, tc.want)
		}
	}
}

// TestAnnotationClone checks Request.Clone copies Annotations with their
// Raw bytes: the clone equals the request, and editing either leaves the
// other alone.
func TestAnnotationClone(t *testing.T) {
	req := &Request{Model: "m", System: []Part{cited()}, Messages: []Message{User("q"), {Role: RoleAssistant, Parts: []Part{cited(), TextPart("plain")}}}}
	c := req.Clone()
	if !reflect.DeepEqual(req, c) {
		t.Fatalf("clone differs:\n got %s\nwant %s", mustJSONTest(req), mustJSONTest(c))
	}
	edits := []func(r *Request){
		func(r *Request) { r.System[0].Annotations[0].Title = "edited" },
		func(r *Request) { r.System[0].Annotations[0].URL = "https://edited" },
		func(r *Request) { r.System[0].Annotations[0].Start = 99 },
		func(r *Request) { r.System[0].Annotations[0].Producer = "x:y" },
		func(r *Request) { copy(r.System[0].Annotations[0].Raw, []byte(`{"type":"EDITED"`)) },
		func(r *Request) { copy(r.System[0].Annotations[2].Raw, []byte("true ")) },
		func(r *Request) { r.Messages[1].Parts[0].Annotations = r.Messages[1].Parts[0].Annotations[1:] },
		func(r *Request) { r.Messages[1].Parts[0].Annotations[1].CitedText = "edited" },
	}
	for i, edit := range edits {
		c := req.Clone()
		edit(c)
		if reflect.DeepEqual(req, c) {
			t.Errorf("edit %d shows through to the original", i)
		}
	}
	// And the original edited leaves the clone alone.
	c = req.Clone()
	before := mustJSONTest(c)
	req.Messages[1].Parts[0].Annotations[0].Raw[0] = ' '
	if got := mustJSONTest(c); got != before {
		t.Errorf("clone changed with the original:\n%s\n%s", before, got)
	}
}

// TestAnnotationJSON checks a message with annotations survives being
// persisted by either JSON package and comes back equal: the typed
// fields, the -1 of an absent location, and Raw as the provider's object,
// not re-encoded.
func TestAnnotationJSON(t *testing.T) {
	msg := Message{Role: RoleAssistant, Parts: []Part{cited(), TextPart("plain")}}
	for _, c := range codecs {
		t.Run(c.name, func(t *testing.T) {
			b, err := c.marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			// Raw is written as the JSON object it holds, under its
			// provider's member names, and an absent location as -1.
			for _, want := range []string{`"producer":"messages:claude-a"`, `"type":"web_search_result_location"`, `"start":-1,"end":-1`, `"raw":{"type":"url_citation","url":"https://example.com/tokyo","title":"Tokyo","start_index":27,"end_index":39}`, `"raw":null`, `"cited_text":"14 million"`} {
				if !strings.Contains(string(b), want) {
					t.Errorf("JSON lacks %s:\n%s", want, b)
				}
			}
			var back Message
			if err := c.unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(back, msg) {
				t.Fatalf("round trip:\n got %s\nwant %s", mustJSONTest(back), mustJSONTest(msg))
			}
			// A part without annotations does not gain an empty one.
			if back.Parts[1].Annotations != nil {
				t.Errorf("plain part gained annotations %s", mustJSONTest(back.Parts[1].Annotations))
			}
			pb, err := c.marshal(msg.Parts[0])
			if err != nil {
				t.Fatal(err)
			}
			var p Part
			if err := c.unmarshal(pb, &p); err != nil || !reflect.DeepEqual(p, msg.Parts[0]) {
				t.Errorf("part round trip %s: %v", pb, err)
			}
		})
	}
}

func mustJSONTest(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
