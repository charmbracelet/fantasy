package generatecontent

import (
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

// TestUnknownSkipped checks that messages of the zero Role and parts of
// the zero PartKind (what a newer version's names decode to) are dropped,
// never sent as user content.
func TestUnknownSkipped(t *testing.T) {
	odd := fantasy.User("hi")
	odd.Parts = append(odd.Parts, fantasy.Part{Text: "unknown kind"})
	with := &fantasy.Request{Model: "m", MaxTokens: 16, System: []fantasy.Part{{Text: "x"}},
		Messages: []fantasy.Message{{Parts: []fantasy.Part{fantasy.TextPart("unknown role")}}, odd}}
	without := &fantasy.Request{Model: "m", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
	enc := func(r *fantasy.Request) string {
		w, err := NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got, want := enc(with), enc(without); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
