package generatecontent

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// TestPartMembersAtAnyOffset: a part's member name aliases the decoder's
// buffer, so whether functionCall and inlineData survived used to depend on
// where in the body they fell.
func TestPartMembersAtAnyOffset(t *testing.T) {
	for _, c := range []struct {
		name, part string
		ok         func(p *fantasy.Part) bool
	}{
		{"functionCall", `{"functionCall":{"id":"c1","name":"f","args":{"a":1}}}`, func(p *fantasy.Part) bool {
			return p.Kind == fantasy.PartToolCall && p.ToolCall.ID == "c1" && p.ToolCall.Name == "f" && string(p.ToolCall.Input) == `{"a":1}`
		}},
		{"inlineData", `{"inlineData":{"mimeType":"image/png","data":"AQID"}}`, func(p *fantasy.Part) bool {
			return p.Kind == fantasy.PartFile && p.File.MediaType == "image/png" && string(p.File.Data) == "\x01\x02\x03"
		}},
		{"fileData", `{"fileData":{"mimeType":"image/png","fileUri":"gs://b/o"}}`, func(p *fantasy.Part) bool {
			return p.Kind == fantasy.PartFile && p.File.URL == "gs://b/o"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lost, first := 0, -1
			for n := 0; n <= 5000; n++ {
				body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + strings.Repeat("a", n) + `"},` + c.part + `]},"finishReason":"STOP"}]}`
				m := client(t, &server{ctype: "application/json", body: body})
				r, err := generate(t, m, nil)
				if err != nil {
					t.Fatalf("padding %d: %v", n, err)
				}
				if ps := r.Message.Parts; len(ps) == 0 || !c.ok(&ps[len(ps)-1]) {
					if lost++; first < 0 {
						first = n
					}
				}
			}
			if lost > 0 {
				t.Errorf("%s lost at %d of 5001 paddings, first at %d", c.name, lost, first)
			}
		})
	}
}

// TestInvalidCallDelta: the delta of a cut-off or malformed call is the
// arguments as the model wrote them, not the JSON string Input keeps them
// in, which a gateway would encode a second time.
func TestInvalidCallDelta(t *testing.T) {
	for _, c := range []struct{ name, finish, args, want string }{
		{"cut", "MAX_TOKENS", `{"a":1}`, `{"a":1}`},
		{"cut, already a string", "MAX_TOKENS", `"{\"a\":"`, `{"a":`},
		{"not an object", "STOP", `[1]`, `[1]`},
	} {
		body := `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":` + c.args + `}}]},"finishReason":"` + c.finish + `"}]}`
		for _, s := range []*server{{body: sseBody(body)}, {ctype: "application/json", body: body}} {
			var delta string
			var call *fantasy.ToolCall
			stream := client(t, s).Stream(t.Context(), &fantasy.Request{Model: "gemini-x", Messages: []fantasy.Message{fantasy.User("hi")}})
			for ev, err := range fantasytest.CheckStream(t, API, "gemini-x", stream) {
				if err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				switch ev.Kind {
				case fantasy.EventToolInputDelta:
					delta += ev.Delta
				case fantasy.EventPartEnd:
					call = ev.Part.ToolCall
				}
			}
			if delta != c.want || call == nil || !call.Invalid || call.RawInput() != c.want {
				t.Errorf("%s: delta %q call %+v, want %q", c.name, delta, call, c.want)
			}
		}
	}
}
