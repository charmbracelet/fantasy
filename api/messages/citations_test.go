package messages

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// The recorded citations in testdata (testdata/cassettes/TestAnthropicWebSearch
// and v2/anthropic/citations.json, replayed by TestCassettes and the
// citations scenario of TestConformance) are all web_search_result_location.
// No recording of a document or search result citation exists in testdata,
// so those below are the examples of Anthropic's citations documentation
// (platform.claude.com/docs/en/build-with-claude/citations), each as the
// API sends it on a text block.

// cites are citation objects by shape.
var cites = map[string]string{
	"char":    `{"type":"char_location","cited_text":"The grass is green. ","document_index":0,"document_title":"Example Document","start_char_index":0,"end_char_index":20}`,
	"charOld": `{"type":"char_location","cited_text":"Older hosts send these.","document_index":1,"document_title":"Old","start_char":3,"end_char":9}`,
	"page":    `{"type":"page_location","cited_text":"Water is essential for life.","document_index":1,"document_title":"PDF Document","start_page_number":5,"end_page_number":6}`,
	"block":   `{"type":"content_block_location","cited_text":"These are important findings.","document_index":2,"document_title":"Custom Content Document","start_block_index":0,"end_block_index":1}`,
	"web":     `{"type":"web_search_result_location","cited_text":"The grass is green. ","url":"https://example.com/grass","title":"Grass","encrypted_index":"Eo8B"}`,
	// search cites a search_result block: which one, and the encrypted
	// index, are members this version does not type.
	"search": `{"type":"search_result_location","search_result_index":1,"source":"web"}`,
	// odd has members of types this version does not expect, and null
	// locations: those fields stay empty; Raw keeps everything.
	"odd": `{"type":"char_location","title":5,"document_title":null,"url":"https://example.com/x","cited_text":"x","start_char_index":null,"end_char_index":7}`,
	// none is the null entry a host may send in the array.
	"none": `null`,
}

// wantCite is what each cite must decode to, written by hand from the
// documented shape, with Raw the bytes of the object. The test adds
// Producer. Start and End are -1 where the shape gives no location.
var wantCite = map[string]fantasy.Annotation{
	"char":    {Type: "char_location", Title: "Example Document", CitedText: "The grass is green. ", Start: 0, End: 20, Raw: jsontext.Value(cites["char"])},
	"charOld": {Type: "char_location", Title: "Old", CitedText: "Older hosts send these.", Start: 3, End: 9, Raw: jsontext.Value(cites["charOld"])},
	"page":    {Type: "page_location", Title: "PDF Document", CitedText: "Water is essential for life.", Start: 5, End: 6, Raw: jsontext.Value(cites["page"])},
	"block":   {Type: "content_block_location", Title: "Custom Content Document", CitedText: "These are important findings.", Start: 0, End: 1, Raw: jsontext.Value(cites["block"])},
	"web":     {Type: "web_search_result_location", URL: "https://example.com/grass", Title: "Grass", CitedText: "The grass is green. ", Start: -1, End: -1, Raw: jsontext.Value(cites["web"])},
	"search":  {Type: "search_result_location", Start: -1, End: -1, Raw: jsontext.Value(cites["search"])},
	"odd":     {Type: "char_location", URL: "https://example.com/x", CitedText: "x", Start: -1, End: 7, Raw: jsontext.Value(cites["odd"])},
	"none":    {Start: -1, End: -1, Raw: jsontext.Value(cites["none"])},
}

// citedBlock is one text block of a reply, as a stream sends it and as a
// whole reply carries it: the citations content_block_start opens with
// ("none" is a null member), those its citations_delta events add, and
// its text. Each citation is a key of cites.
type citedBlock struct {
	start  []string
	deltas []string
	text   string
}

// events are the stream events of the block at index i.
func (b citedBlock) events(i int) []string {
	cb := `{"type":"text","text":""`
	if len(b.start) == 1 && b.start[0] == "none" {
		cb += `,"citations":null`
	} else if len(b.start) > 0 {
		cs := make([]string, len(b.start))
		for j, n := range b.start {
			cs[j] = cites[n]
		}
		cb += `,"citations":[` + strings.Join(cs, ",") + `]`
	}
	idx := strconv.Itoa(i)
	evs := []string{`{"type":"content_block_start","index":` + idx + `,"content_block":` + cb + `}}`}
	for _, n := range b.deltas {
		evs = append(evs, `{"type":"content_block_delta","index":`+idx+`,"delta":{"type":"citations_delta","citation":`+cites[n]+`}}`)
	}
	return append(evs,
		`{"type":"content_block_delta","index":`+idx+`,"delta":{"type":"text_delta","text":`+strconv.Quote(b.text)+`}}`,
		`{"type":"content_block_stop","index":`+idx+`}`)
}

// block is the same block of a whole reply: the citations the API sends
// on it are those of the start followed by those of the deltas.
func (b citedBlock) block() string {
	var cs []string
	if !(len(b.start) == 1 && b.start[0] == "none") {
		for _, n := range b.start {
			cs = append(cs, cites[n])
		}
	}
	for _, n := range b.deltas {
		cs = append(cs, cites[n])
	}
	s := `{"type":"text","text":` + strconv.Quote(b.text)
	switch {
	case len(cs) == 0 && len(b.start) == 1 && b.start[0] == "none":
		s += `,"citations":null`
	case len(cs) > 0:
		s += `,"citations":[` + strings.Join(cs, ",") + `]`
	}
	return s + `}`
}

// annotations are what the block's citations must decode to: every entry
// of the array in order (a null entry kept as Raw alone), for producer. A
// null member is no array, so it gives none.
func (b citedBlock) annotations(producer string) []fantasy.Annotation {
	var out []fantasy.Annotation
	if !(len(b.start) == 1 && b.start[0] == "none") {
		for _, n := range b.start {
			a := wantCite[n]
			a.Producer = producer
			out = append(out, a)
		}
	}
	for _, n := range b.deltas {
		a := wantCite[n]
		a.Producer = producer
		out = append(out, a)
	}
	return out
}

// TestCitations checks that a text block's citations become the part's
// Annotations the same way from a stream and from a whole reply: the
// portable members typed, the provider's object kept byte for byte as
// Raw, and no entry dropped. The expectations are wantCite, written by
// hand from the documented shapes, not from the decoder.
func TestCitations(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	for _, tc := range []struct {
		name   string
		blocks []citedBlock
	}{
		{"on content_block_start", []citedBlock{
			{start: []string{"char"}, text: "a"}}},
		{"as citations_delta", []citedBlock{
			{start: []string{}, deltas: []string{"page", "web"}, text: "a"},
			{deltas: []string{"block"}, text: "b"}}},
		{"older member names, a null member to open", []citedBlock{
			{start: []string{"none"}, deltas: []string{"charOld"}, text: "a"}}},
		{"start then deltas, a null entry kept", []citedBlock{
			{start: []string{"char", "none"}, deltas: []string{"block"}, text: "a"}}},
		{"members of unexpected type", []citedBlock{
			{start: []string{"odd", "search"}, text: "a"}}},
		{"text without citations", []citedBlock{
			{text: "a"}, {text: "b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events, blocks []string
			var want []fantasy.Part
			for i, b := range tc.blocks {
				events = append(events, b.events(i)...)
				blocks = append(blocks, b.block())
				want = append(want, fantasy.Part{Kind: fantasy.PartText, Text: b.text, Annotations: b.annotations(producer)})
			}
			events = append(events, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`, evStop)

			// The stream: its events, and the response they accumulate to.
			var ends []fantasy.Part
			for ev, err := range client(&fake{body: sseBody(events...)}).Stream(t.Context(), &fantasy.Request{Model: "m"}) {
				if err != nil {
					t.Fatal(err)
				}
				if ev.Kind == fantasy.EventPartEnd {
					ends = append(ends, *ev.Part)
				}
			}
			streamed, err := fantasy.Generate(t.Context(), client(&fake{body: sseBody(events...)}), &fantasy.Request{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			// The whole reply.
			reply := `{"id":"msg_1","model":"claude-x","role":"assistant","type":"message","content":[` +
				strings.Join(blocks, ",") + `],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3}}`
			whole, err := fantasy.Generate(t.Context(), client(&fake{ctype: "application/json", body: reply}), &fantasy.Request{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}

			if len(ends) != len(want) {
				t.Fatalf("stream: %d parts ended, want %d", len(ends), len(want))
			}
			for _, got := range [][]fantasy.Part{ends, streamed.Message.Parts, whole.Message.Parts} {
				if len(got) != len(want) {
					t.Fatalf("%d parts, want %d:\n%s", len(got), len(want), mustJSON(got))
				}
				for i := range want {
					if !reflect.DeepEqual(got[i], want[i]) {
						t.Errorf("part %d:\n got %s\nwant %s", i, mustJSON(got[i]), mustJSON(want[i]))
					}
				}
			}
			for i, p := range want {
				for j, a := range p.Annotations {
					if !a.From(API, "m") || a.From(API, "other") || a.From("responses", "m") {
						t.Errorf("part %d annotation %d From: %+v", i, j, a)
					}
					if a.Type == "" {
						continue // a null entry: Raw alone
					}
					// Raw is the object as the API sent it, so it decodes
					// back to that object: nothing was normalised.
					var object map[string]jsontext.Value
					if err := json.Unmarshal(a.Raw, &object); err != nil {
						t.Errorf("part %d annotation %d Raw %s: %v", i, j, a.Raw, err)
					}
				}
			}
		})
	}
}

// TestCitationsNotReplayed checks that annotations never go back to a
// provider: a history holding a cited reply is sent byte for byte as the
// same history without annotations, whatever produced them.
func TestCitationsNotReplayed(t *testing.T) {
	cited := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		{Kind: fantasy.PartText, Text: "a", Annotations: []fantasy.Annotation{{
			Producer: fantasy.ProducerOf(API, "m"), Type: "char_location", Title: "T", CitedText: "c", Start: 1, End: 2, Raw: jsontext.Value(cites["char"]),
		}}},
		{Kind: fantasy.PartText, Text: "b", Annotations: []fantasy.Annotation{{
			Producer: "responses:gpt", Type: "url_citation", URL: "https://example.com", Start: 3, End: 4,
			Raw: jsontext.Value(`{"type":"url_citation","url":"https://example.com","start_index":3,"end_index":4}`),
		}}},
	}}
	plain := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("a"), fantasy.TextPart("b")}}
	var bodies [][]byte
	for _, m := range []fantasy.Message{cited, plain} {
		f := &fake{ctype: "application/json", body: `{"id":"msg_1","model":"claude-x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`}
		if _, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("q"), m, fantasy.User("r")}}); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, f.bodies[0])
	}
	if len(bodies) != 2 || string(bodies[0]) == "" || string(bodies[0]) != string(bodies[1]) {
		t.Fatalf("request with annotations %s differs from the one without %s", bodies[0], bodies[1])
	}
	if strings.Contains(string(bodies[0]), "citations") || strings.Contains(string(bodies[0]), "annotations") {
		t.Errorf("request carries annotations: %s", bodies[0])
	}
}
