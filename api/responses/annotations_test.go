package responses

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// The one annotation shape recorded in testdata is url_citation
// (testdata/cassettes/TestOpenAIWebSearch/stream.json, replayed by
// TestCassettes). The file citations are the examples of the Responses API
// documentation (platform.openai.com/docs/guides/citations), each as the
// API sends it on an output_text part.

// annots are annotation objects by shape.
var annots = map[string]string{
	// As recorded: the member order is the API's.
	"url":       `{"type":"url_citation","end_index":333,"start_index":239,"title":"東京都の統計","url":"https://www.toukei.metro.tokyo.lg.jp/index.htm?utm_source=openai"}`,
	"file":      `{"type":"file_citation","file_id":"file-abc123","filename":"report.pdf","index":3,"start_index":10,"end_index":20}`,
	"container": `{"type":"container_file_citation","container_id":"cntr_123","file_id":"file-abc123","filename":"report.pdf","start_index":0,"end_index":5}`,
	// odd has members of types this version does not expect and a null
	// location: those typed fields stay empty; Raw keeps everything.
	"odd": `{"type":"file_citation","file_id":"file-abc123","title":5,"start_index":null,"end_index":"7","url":"https://example.com/x"}`,
	// future is a type this version does not know: its type and location
	// are typed all the same; file_id, filename and index stay in Raw.
	"future": `{"type":"file_path","file_id":"file-abc123","filename":"a.txt","index":0,"start_index":1,"end_index":2}`,
}

// wantAnnot is what each annot must decode to, written by hand from the
// documented shape, with Raw the bytes of the object. The test adds
// Producer. Start and End are -1 where the shape gives no location.
var wantAnnot = map[string]fantasy.Annotation{
	"url":       {Type: "url_citation", URL: "https://www.toukei.metro.tokyo.lg.jp/index.htm?utm_source=openai", Title: "東京都の統計", Start: 239, End: 333, Raw: jsontext.Value(annots["url"])},
	"file":      {Type: "file_citation", Start: 10, End: 20, Raw: jsontext.Value(annots["file"])},
	"container": {Type: "container_file_citation", Start: 0, End: 5, Raw: jsontext.Value(annots["container"])},
	"odd":       {Type: "file_citation", URL: "https://example.com/x", Start: -1, End: -1, Raw: jsontext.Value(annots["odd"])},
	"future":    {Type: "file_path", Start: 1, End: 2, Raw: jsontext.Value(annots["future"])},
}

// citedItem is one output_text message item at output_index 0, as a
// stream sends it: its text deltas; one output_text.annotation.added per
// name of added, in that order ("null" for a null annotation), sent after
// where deltas (0 before the first); and the annotations of its done item
// (nil: no annotations member; cut: no done event at all).
type citedItem struct {
	deltas []string
	added  []string
	where  int
	final  []string
	cut    bool
}

// events are the item's stream events, between item.added and the end.
func (c citedItem) events() []string {
	evs := []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`,
		`{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`,
	}
	add := func() {
		for i, n := range c.added {
			a := "null"
			if n != "null" {
				a = annots[n]
			}
			evs = append(evs, `{"type":"response.output_text.annotation.added","output_index":0,"content_index":0,"annotation_index":`+strconv.Itoa(i)+`,"item_id":"msg_1","annotation":`+a+`}`)
		}
	}
	for i, d := range c.deltas {
		if i == c.where {
			add()
		}
		evs = append(evs, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":`+strconv.Quote(d)+`}`)
	}
	if c.where >= len(c.deltas) {
		add()
	}
	return evs
}

// item is the item as its done event, and as a whole reply's output,
// carries it: the text, and its annotations member (none when final is
// nil, an empty array when it is empty).
func (c citedItem) item() string {
	var as []string
	for _, n := range c.final {
		as = append(as, annots[n])
	}
	s := `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"` + strings.Join(c.deltas, "") + `"`
	if c.final != nil {
		s += `,"annotations":[` + strings.Join(as, ",") + `]`
	}
	return s + `}]}`
}

// TestAnnotations checks that an output_text part's annotations become
// the text part's Annotations, the same way from a stream and from a
// whole reply: type, location, URL and title typed, the API's object kept
// byte for byte as Raw, and no annotation dropped. The expectations are
// wantAnnot, written by hand from the documented shapes, not from the
// decoder.
func TestAnnotations(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	for _, tc := range []struct {
		name string
		citedItem
		want []string // the shapes the part must carry, in order
	}{
		{"recorded url_citation, added before the text", citedItem{deltas: []string{"Hel", "lo"}, added: []string{"url"}, where: 0, final: []string{"url"}}, []string{"url"}},
		{"file citations, added between the deltas", citedItem{deltas: []string{"Hel", "lo"}, added: []string{"file", "container"}, where: 1, final: []string{"file", "container"}}, []string{"file", "container"}},
		{"the done item is the source of truth", citedItem{deltas: []string{"Hi"}, added: []string{"url"}, where: 1, final: []string{"file", "url"}}, []string{"file", "url"}},
		{"annotation.added stands in for a cut-off item", citedItem{deltas: []string{"Hel"}, added: []string{"url", "file"}, where: 0, cut: true}, []string{"url", "file"}},
		{"a done item without annotations over the events", citedItem{deltas: []string{"Hi"}, added: []string{"url"}, where: 1, final: []string{}}, nil},
		{"a null annotation adds nothing", citedItem{deltas: []string{"Hi"}, added: []string{"null", "url"}, where: 1, final: []string{"url"}}, []string{"url"}},
		{"members of unexpected type", citedItem{deltas: []string{"Hi"}, added: []string{"odd"}, where: 0, final: []string{"odd"}}, []string{"odd"}},
		{"a type this version does not know", citedItem{deltas: []string{"Hi"}, added: []string{"future"}, where: 0, final: []string{"future"}}, []string{"future"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []fantasy.Annotation
			for _, n := range tc.want {
				a := wantAnnot[n]
				a.Producer = producer
				want = append(want, a)
			}
			wantPart := fantasy.Part{Kind: fantasy.PartText, Text: strings.Join(tc.deltas, ""), Annotations: want}

			// The stream.
			events := tc.events()
			if !tc.cut {
				events = append(events, `{"type":"response.output_item.done","output_index":0,"item":`+tc.item()+`}`)
			}
			r, evs, err := run(t, sseBody(evCreated, strings.Join(events, "\n\ndata: "), evCompleted))
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Message.Parts) != 1 {
				t.Fatalf("%d parts, want 1:\n%s", len(r.Message.Parts), mustJSON(r.Message.Parts))
			}
			var ends []fantasy.Part
			for _, ev := range evs {
				if ev.Kind == fantasy.EventPartEnd {
					ends = append(ends, *ev.Part)
				}
			}
			// The whole reply, through the client's reply decoder. A cut-off
			// item has no whole reply: its annotations are the stream's alone.
			var acc fantasy.Accumulator
			if !tc.cut {
				reply := `{"id":"resp_1","model":"m-2025","status":"completed","output":[` + tc.item() + `],"usage":{"input_tokens":10,"output_tokens":7}}`
				whole, err := decodeReply(strings.NewReader(reply), false)
				if err != nil {
					t.Fatal(err)
				}
				s := &stream{model: "m", header: http.Header{}}
				s.replay(whole, func(e fantasy.Event, err error) bool {
					if err != nil {
						t.Fatal(err)
					}
					acc.Add(e)
					return true
				})
			}

			for name, got := range map[string][]fantasy.Part{
				"EventPartEnd": ends, "stream": r.Message.Parts,
			} {
				if len(got) != 1 {
					t.Fatalf("%s: %d parts, want 1:\n%s", name, len(got), mustJSON(got))
				}
				if !reflect.DeepEqual(got[0], wantPart) {
					t.Errorf("%s:\n got %s\nwant %s", name, mustJSON(got[0]), mustJSON(wantPart))
				}
			}
			if !tc.cut {
				if p := acc.Response().Message.Parts; !reflect.DeepEqual(p, []fantasy.Part{wantPart}) {
					t.Errorf("whole reply:\n got %s\nwant %s", mustJSON(p), mustJSON(wantPart))
				}
			}
			for i, a := range wantPart.Annotations {
				// Raw is the object as the API sent it: it decodes back to it.
				var object map[string]jsontext.Value
				if err := json.Unmarshal(a.Raw, &object); err != nil {
					t.Errorf("annotation %d Raw %s: %v", i, a.Raw, err)
				}
				if !a.From(API, "m") || a.From(API, "other") || a.From("messages", "m") {
					t.Errorf("annotation %d From: %+v", i, a)
				}
			}
		})
	}
}

// TestAnnotationsNotReplayed checks that annotations never go back to the
// API: a history holding an annotated reply is sent byte for byte as the
// same history without annotations, whatever produced them.
func TestAnnotationsNotReplayed(t *testing.T) {
	cited := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{{
		Kind: fantasy.PartText, Text: "a", Annotations: []fantasy.Annotation{
			{Producer: fantasy.ProducerOf(API, "m"), Type: "url_citation", URL: "https://example.com", Title: "T", Start: 3, End: 4, Raw: jsontext.Value(annots["url"])},
			{Producer: "messages:claude", Type: "char_location", Title: "D", CitedText: "c", Start: 1, End: 2, Raw: jsontext.Value(`{"type":"char_location","title":"D"}`)},
		},
	}}}
	plain := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("a")}}
	var bodies [][]byte
	for _, m := range []fantasy.Message{cited, plain} {
		w, err := NewRequest(&fantasy.Request{Model: "m", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("q"), m, fantasy.User("r")}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, b)
	}
	if string(bodies[0]) != string(bodies[1]) {
		t.Fatalf("request with annotations %s differs from the one without %s", bodies[0], bodies[1])
	}
	if strings.Contains(string(bodies[0]), "annotations") {
		t.Errorf("request carries annotations: %s", bodies[0])
	}
}

// TestNullAnnotationsMemberKeepsEvents: a server that streams
// annotation.added events and then serialises the item's empty slice as
// null in the done item must not erase what it streamed. A null member is
// the absence of one; an empty array is still the final word.
func TestNullAnnotationsMemberKeepsEvents(t *testing.T) {
	c := citedItem{deltas: []string{"Hi"}, added: []string{"url"}, where: 0, cut: true}
	events := append(c.events(),
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":null}]}}`)
	r, _, err := run(t, sseBody(evCreated, strings.Join(events, "\n\ndata: "), evCompleted))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Message.Parts) != 1 || len(r.Message.Parts[0].Annotations) != 1 || r.Message.Parts[0].Annotations[0].Type != "url_citation" {
		t.Fatalf("annotations: %s", mustJSON(r.Message.Parts))
	}

	events[len(events)-1] = `{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}}`
	r, _, err = run(t, sseBody(evCreated, strings.Join(events, "\n\ndata: "), evCompleted))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Message.Parts) != 1 || len(r.Message.Parts[0].Annotations) != 0 {
		t.Fatalf("an empty array must win over the events: %s", mustJSON(r.Message.Parts))
	}
}
