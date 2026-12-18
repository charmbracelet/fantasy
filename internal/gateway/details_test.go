package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in   string
		want []Detail
		err  bool
	}{
		{in: `null`},
		{in: `[]`},
		{in: ` [ {"type":"reasoning.text","text":"a\"b","format":"anthropic-claude-v1","index":2,"signature":"sig","x":{"y":[1]}} ] `,
			want: []Detail{{Type: TypeText, Text: `a"b`, Format: FormatAnthropic, Index: 2, Signature: "sig"}}},
		{in: `[{"type":"reasoning.encrypted","data":"d","id":"rs_1","format":"openai-responses-v1","index":0},{"type":"reasoning.summary","summary":"s"}]`,
			want: []Detail{{Type: TypeEncrypted, Data: "d", ID: "rs_1", Format: FormatOpenAI}, {Type: TypeSummary, Summary: "s"}}},
		{in: `[{"\u0074ype":"reasoning.text","text":null,"index":1.5,"data":7}]`, want: []Detail{{Type: TypeText}}},
		{in: `{}`, err: true},
		{in: `[1]`, err: true},
		{in: `[{"type":"x"}] []`, err: true},
		{in: `[{"type":"x"}`, err: true},
	}
	for _, tt := range tests {
		d := NewDecoder("g", "m")
		got, err := d.Parse([]byte(tt.in), nil, "")
		if (err != nil) != tt.err {
			t.Errorf("%s: err %v", tt.in, err)
			continue
		}
		if !tt.err && !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tt.in, got, tt.want)
		}
	}
}

// pieces runs Member over one delta's reasoning_details.
func pieces(t *testing.T, d *Decoder, details string) []fantasy.Reasoning {
	t.Helper()
	var dl chatcompletions.Delta
	if err := d.Member(&dl, []byte("reasoning_details"), []byte(details)); err != nil {
		t.Fatal(err)
	}
	return dl.ReasoningParts
}

func TestMember(t *testing.T) {
	d := NewDecoder("openrouter", "openai/gpt-5")
	p := "openrouter/openai-responses-v1:openai/gpt-5"
	got := pieces(t, d, `[{"type":"reasoning.summary","summary":"a","id":"rs_1","format":"openai-responses-v1","index":0}]`)
	got = append(got, pieces(t, d, `[{"type":"reasoning.summary","summary":"b","format":"openai-responses-v1","index":1},{"type":"reasoning.encrypted","data":"D","id":"rs_1","format":"openai-responses-v1","index":0}]`)...)
	got = append(got, pieces(t, d, `[{"type":"reasoning.text","text":"t","signature":"S","format":"anthropic-claude-v1"},{"type":"reasoning.text","text":"u"}]`)...)
	want := []fantasy.Reasoning{
		{Text: "a", Producer: p, ID: "rs_1"},
		{Text: "\n\nb", Producer: p},
		{Encrypted: []byte("D"), ID: "rs_1", Producer: p},
		{Text: "t", Signature: []byte("S"), Producer: "openrouter/anthropic-claude-v1:openai/gpt-5"},
		{Text: "u", Producer: "openrouter/unknown:openai/gpt-5"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	// Other members and other objects are ignored.
	var dl chatcompletions.Delta
	if err := d.Member(&dl, []byte("provider"), []byte(`"x"`)); err != nil || dl.ReasoningParts != nil {
		t.Fatal("touched a delta for another member")
	}
	if err := d.Member(&chatcompletions.Chunk{}, []byte("reasoning_details"), []byte(`7`)); err != nil {
		t.Fatal(err)
	}
	if err := d.Member(&dl, []byte("reasoning_details"), []byte(`7`)); err == nil {
		t.Fatal("no error for a malformed array")
	}
}

func TestMemberReusesReasoning(t *testing.T) {
	d := NewDecoder("openrouter", "m")
	dl := chatcompletions.Delta{Reasoning: "same text"}
	if err := d.Member(&dl, []byte("reasoning_details"), []byte(`[{"type":"reasoning.text","text":"same text","format":"unknown"}]`)); err != nil {
		t.Fatal(err)
	}
	if unsafe.StringData(dl.ReasoningParts[0].Text) != unsafe.StringData(dl.Reasoning) {
		t.Fatal("text equal to the delta's reasoning was copied")
	}
}

func TestFormatOf(t *testing.T) {
	for _, tt := range []struct {
		producer, format string
		ok               bool
	}{
		{"openrouter/anthropic-claude-v1:anthropic/claude#tag", FormatAnthropic, true},
		{"openrouter/anthropic-claude-v1:anthropic/other", "", false},
		{"vercel/anthropic-claude-v1:anthropic/claude", "", false},
		{"openrouter/:anthropic/claude", "", false},
		{"chatcompletions:anthropic/claude", "", false},
	} {
		f, ok := FormatOf("openrouter", "anthropic/claude", tt.producer)
		if ok != tt.ok || ok && f != tt.format {
			t.Errorf("FormatOf(%q) = %q %v", tt.producer, f, ok)
		}
	}
}

// replayOne encodes the replay of one part, "" when there is nothing.
func replayOne(r *fantasy.Reasoning, format string) string {
	ds := AppendDetails(nil, r, format)
	if len(ds) == 0 {
		return ""
	}
	return string(EncodeDetails(ds))
}

func TestAppendDetails(t *testing.T) {
	tests := []struct {
		r      fantasy.Reasoning
		format string
		want   string
	}{
		{fantasy.Reasoning{Text: "t", Signature: []byte("S")}, FormatAnthropic,
			`[{"type":"reasoning.text","text":"t","signature":"S","format":"anthropic-claude-v1","index":0}]`},
		{fantasy.Reasoning{Encrypted: []byte("R")}, FormatAnthropic,
			`[{"type":"reasoning.encrypted","data":"R","format":"anthropic-claude-v1","index":0}]`},
		{fantasy.Reasoning{Text: "s", Encrypted: []byte("D"), ID: "rs_1"}, FormatOpenAI,
			`[{"type":"reasoning.summary","summary":"s","format":"openai-responses-v1","index":0},{"type":"reasoning.encrypted","data":"D","id":"rs_1","format":"openai-responses-v1","index":0}]`},
		{fantasy.Reasoning{Encrypted: []byte("G"), ID: "call_1"}, FormatGemini,
			`[{"type":"reasoning.encrypted","data":"G","id":"call_1","format":"google-gemini-v1","index":0}]`},
		{fantasy.Reasoning{Text: "x"}, FormatUnknown,
			`[{"type":"reasoning.text","text":"x","format":"unknown","index":0}]`},
		{fantasy.Reasoning{}, FormatUnknown, ``},
	}
	for _, tt := range tests {
		got := replayOne(&tt.r, tt.format)
		if got != tt.want {
			t.Errorf("%+v:\n got %s\nwant %s", tt.r, got, tt.want)
		}
	}
	// A late signature joins the unsigned text of its block; unknown text
	// and other formats stay apart.
	var ds []Detail
	for _, step := range []struct {
		r      fantasy.Reasoning
		format string
	}{
		{fantasy.Reasoning{Text: "x"}, FormatUnknown},
		{fantasy.Reasoning{Text: "think "}, FormatAnthropic},
		{fantasy.Reasoning{Text: "more"}, FormatAnthropic},
		{fantasy.Reasoning{Signature: []byte("S")}, FormatAnthropic},
		{fantasy.Reasoning{Text: "next"}, FormatAnthropic},
	} {
		ds = AppendDetails(ds, &step.r, step.format)
	}
	want := `[{"type":"reasoning.text","text":"x","format":"unknown","index":0},{"type":"reasoning.text","text":"think more","signature":"S","format":"anthropic-claude-v1","index":0},{"type":"reasoning.text","text":"next","format":"anthropic-claude-v1","index":0}]`
	if got := string(EncodeDetails(ds)); got != want {
		t.Errorf("coalesced\n got %s\nwant %s", got, want)
	}
}

// TestReplayIDs: an item's id goes back once, on its encrypted element if
// any, else on its text or summary; a late signature never joins text of
// another item.
func TestReplayIDs(t *testing.T) {
	d := NewDecoder("openrouter", "openai/gpt-5")
	in := `[{"type":"reasoning.summary","summary":"thinking","id":"rs_1","format":"openai-responses-v1","index":0}]`
	ps := pieces(t, d, in)
	f, _ := FormatOf("openrouter", "openai/gpt-5", ps[0].Producer)
	out := string(EncodeDetails(AppendDetails(nil, &ps[0], f)))
	if want := `[{"type":"reasoning.summary","summary":"thinking","id":"rs_1","format":"openai-responses-v1","index":0}]`; out != want {
		t.Errorf("summary round trip\n got %s\nwant %s", out, want)
	}
	if again := pieces(t, NewDecoder("openrouter", "openai/gpt-5"), out); again[0].ID != "rs_1" || again[0].Text != "thinking" {
		t.Errorf("decoded again: %+v", again[0])
	}
	both := fantasy.Reasoning{Text: "s", Encrypted: []byte("D"), ID: "rs_1"}
	if out := string(EncodeDetails(AppendDetails(nil, &both, FormatOpenAI))); strings.Count(out, `"rs_1"`) != 1 {
		t.Errorf("id sent more than once: %s", out)
	}
	var ds []Detail
	ds = AppendDetails(ds, &fantasy.Reasoning{Text: "one", ID: "a"}, FormatAnthropic)
	ds = AppendDetails(ds, &fantasy.Reasoning{Text: " two"}, FormatAnthropic)
	ds = AppendDetails(ds, &fantasy.Reasoning{Signature: []byte("S"), ID: "b"}, FormatAnthropic)
	want := `[{"type":"reasoning.text","text":"one","id":"a","format":"anthropic-claude-v1","index":0},{"type":"reasoning.text","text":" two","signature":"S","id":"b","format":"anthropic-claude-v1","index":0}]`
	if got := string(EncodeDetails(ds)); got != want {
		t.Errorf("coalescing across ids\n got %s\nwant %s", got, want)
	}
	ds = AppendDetails(nil, &fantasy.Reasoning{Text: "one", ID: "a"}, FormatAnthropic)
	ds = AppendDetails(ds, &fantasy.Reasoning{Signature: []byte("S")}, FormatAnthropic)
	want = `[{"type":"reasoning.text","text":"one","signature":"S","id":"a","format":"anthropic-claude-v1","index":0}]`
	if got := string(EncodeDetails(ds)); got != want {
		t.Errorf("coalescing keeps the id\n got %s\nwant %s", got, want)
	}
}

func TestEncodeIDs(t *testing.T) {
	ds := []Detail{
		{Type: TypeEncrypted, Data: "D1", ID: "x", Format: FormatOpenAI},
		{Type: TypeEncrypted, Data: "D2", ID: "x", Format: FormatOpenAI},
		{Type: TypeSummary, Summary: "s", ID: "x", Format: FormatOpenAI},
		{Type: TypeText, Text: "t", ID: "y", Format: FormatUnknown},
		{Type: TypeText, Text: "u", ID: "y", Format: FormatUnknown},
	}
	want := `[{"type":"reasoning.encrypted","data":"D1","id":"x","format":"openai-responses-v1","index":0},` +
		`{"type":"reasoning.encrypted","data":"D2","id":"x","format":"openai-responses-v1","index":0},` +
		`{"type":"reasoning.summary","summary":"s","format":"openai-responses-v1","index":0},` +
		`{"type":"reasoning.text","text":"t","id":"y","format":"unknown","index":0},` +
		`{"type":"reasoning.text","text":"u","format":"unknown","index":0}]`
	if got := string(EncodeDetails(ds)); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// TestSignedResponses: a signature in a Responses format is not lost in an
// empty summary.
func TestSignedResponses(t *testing.T) {
	for _, r := range []fantasy.Reasoning{{Signature: []byte("S")}, {Text: "t", Signature: []byte("S")}} {
		got := replayOne(&r, FormatOpenAI)
		want := `[{"type":"reasoning.text","text":"` + r.Text + `","signature":"S","format":"openai-responses-v1","index":0}]`
		if got != want {
			t.Errorf("%+v:\n got %s\nwant %s", r, got, want)
		}
	}
}

// TestAbsorb covers when a signed part joins the text before it.
func TestAbsorb(t *testing.T) {
	tests := []struct {
		name   string
		format string
		parts  []fantasy.Reasoning
		want   string
	}{
		{"signed and encrypted, other id: kept apart", FormatAnthropic,
			[]fantasy.Reasoning{{Text: "a", ID: "x"}, {Text: "b", Signature: []byte("S"), Encrypted: []byte("E"), ID: "y"}},
			`[{"type":"reasoning.text","text":"a","id":"x","format":"anthropic-claude-v1","index":0},` +
				`{"type":"reasoning.text","text":"b","signature":"S","format":"anthropic-claude-v1","index":0},` +
				`{"type":"reasoning.encrypted","data":"E","id":"y","format":"anthropic-claude-v1","index":0}]`},
		{"responses summary, same id: one signed text", FormatOpenAI,
			[]fantasy.Reasoning{{Text: "think", ID: "rs_1"}, {Signature: []byte("S"), ID: "rs_1"}},
			`[{"type":"reasoning.text","text":"think","signature":"S","id":"rs_1","format":"openai-responses-v1","index":0}]`},
		{"responses summary, other id: kept apart", FormatOpenAI,
			[]fantasy.Reasoning{{Text: "think", ID: "rs_1"}, {Signature: []byte("S"), ID: "rs_2"}},
			`[{"type":"reasoning.summary","summary":"think","id":"rs_1","format":"openai-responses-v1","index":0},` +
				`{"type":"reasoning.text","text":"","signature":"S","id":"rs_2","format":"openai-responses-v1","index":0}]`},
		{"two signed blocks: kept apart", FormatAnthropic,
			[]fantasy.Reasoning{{Text: "a", Signature: []byte("S1")}, {Text: "b", Signature: []byte("S2")}},
			`[{"type":"reasoning.text","text":"a","signature":"S1","format":"anthropic-claude-v1","index":0},` +
				`{"type":"reasoning.text","text":"b","signature":"S2","format":"anthropic-claude-v1","index":0}]`},
		{"responses summary without id: kept apart", FormatOpenAI,
			[]fantasy.Reasoning{{Text: "think"}, {Signature: []byte("S")}},
			`[{"type":"reasoning.summary","summary":"think","format":"openai-responses-v1","index":0},` +
				`{"type":"reasoning.text","text":"","signature":"S","format":"openai-responses-v1","index":0}]`},
	}
	for _, tt := range tests {
		var ds []Detail
		for i := range tt.parts {
			ds = AppendDetails(ds, &tt.parts[i], tt.format)
		}
		if got := string(EncodeDetails(ds)); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.want)
		}
	}
}

func TestReasoningOf(t *testing.T) {
	for rc, want := range map[fantasy.ReasoningConfig]string{
		{}:                                       `{"enabled":true}`,
		{Effort: fantasy.EffortMedium}:           `{"effort":"medium"}`,
		{Effort: fantasy.EffortHigh}:             `{"effort":"high"}`,
		{Effort: fantasy.EffortXHigh}:            `{"effort":"xhigh"}`,
		{Effort: fantasy.EffortMax}:              `{"effort":"xhigh"}`,
		{Effort: fantasy.EffortNone}:             `{"effort":"none"}`,
		{Effort: fantasy.EffortLow, Budget: 900}: `{"max_tokens":900}`,
	} {
		if got := string(ReasoningOf(&rc).JSON()); got != want {
			t.Errorf("%+v: %s, want %s", rc, got, want)
		}
	}
}

// FuzzParse holds the hand-written reader to encoding/json/v2: whenever
// reflective decoding accepts the input, Parse must too, with the same
// elements. Their pieces then survive a replay and a second decode.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`[{"type":"reasoning.text","text":"a","format":"anthropic-claude-v1","index":0,"signature":"s"}]`,
		`[{"type":"reasoning.summary","summary":"\u00e9\n","id":"rs","format":"openai-responses-v1","index":3}]`,
		`[{"type":"reasoning.encrypted","data":"gAAA==","id":"x","format":"google-gemini-v1","index":0},{}]`,
		`null`, `[]`, `[{"text":"\ud800"}]`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		d := NewDecoder("gw", "m")
		// Member values pass the chunk scanner, which allows invalid UTF-8
		// and duplicate names; the lexer must take them.
		if jsontext.Value(in).IsValid(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true)) {
			ds, _ := d.parse(in, nil, "")
			for _, x := range ds {
				for _, s := range []string{x.Type, x.Format, x.ID, x.Text, x.Summary, x.Data, x.Signature} {
					if !utf8.ValidString(s) {
						t.Fatalf("invalid UTF-8 %q from %q", s, in)
					}
				}
			}
		}
		got, err := d.Parse(in, nil, "")
		var want []Detail
		if json.Unmarshal(in, &want) != nil {
			return // malformed, or a member type v2 rejects that we read as zero
		}
		if err != nil {
			t.Fatalf("Parse rejects %s: %v", in, err)
		}
		if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("Parse(%s)\n got %+v\nwant %+v", in, got, want)
		}
		// Replay and decode again: text, signatures and data survive.
		var ds []Detail
		var ps []fantasy.Reasoning
		for i := range got {
			ps = append(ps, d.piece(&got[i]))
		}
		for i := range ps {
			f, _ := FormatOf("gw", "m", ps[i].Producer)
			ds = AppendDetails(ds, &ps[i], f)
		}
		if len(ds) == 0 {
			return
		}
		list := EncodeDetails(ds)
		if !list.IsValid() {
			t.Fatalf("replay is not JSON: %s", list)
		}
		again, err := NewDecoder("gw", "m").Parse(list, nil, "")
		if err != nil {
			t.Fatalf("replay does not parse: %v", err)
		}
		// Text, signatures and data survive in order; ids survive as a set
		// (coalescing and the once-per-message rule move them).
		var a, b strings.Builder
		var ida, idb []string
		for _, p := range ps {
			a.WriteString(strings.TrimPrefix(p.Text, "\n\n") + string(p.Signature) + string(p.Encrypted))
			if p.Text != "" || len(p.Signature)+len(p.Encrypted) > 0 {
				ida = append(ida, p.ID) // Member drops empty pieces, ids and all
			}
		}
		d2 := NewDecoder("gw", "m")
		for i := range again {
			p := d2.piece(&again[i])
			b.WriteString(p.Text + string(p.Signature) + string(p.Encrypted))
			idb = append(idb, p.ID)
		}
		set := func(ids []string) []string {
			ids = slices.DeleteFunc(slices.Clone(ids), func(s string) bool { return s == "" })
			slices.Sort(ids)
			return slices.Compact(ids)
		}
		if !slices.Equal(set(ida), set(idb)) {
			t.Fatalf("replay changed ids: %q vs %q", set(ida), set(idb))
		}
		// The decoder joins summary paragraphs with a blank line, so compare
		// without the joiners.
		if strip := func(s string) string { return strings.ReplaceAll(s, "\n\n", "") }; strip(a.String()) != strip(b.String()) {
			t.Fatalf("replay lost content:\n%q\n%q", a.String(), b.String())
		}
	})
}
