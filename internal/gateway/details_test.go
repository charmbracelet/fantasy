package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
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
	got := pieces(t, d, `[{"type":"reasoning.summary","summary":"a","format":"openai-responses-v1","index":0}]`)
	got = append(got, pieces(t, d, `[{"type":"reasoning.summary","summary":"b","format":"openai-responses-v1","index":1},{"type":"reasoning.encrypted","data":"D","id":"rs_1","format":"openai-responses-v1","index":0}]`)...)
	got = append(got, pieces(t, d, `[{"type":"reasoning.text","text":"t","signature":"S","format":"anthropic-claude-v1"},{"type":"reasoning.text","text":"u"}]`)...)
	want := []fantasy.Reasoning{
		{Text: "a", Producer: p},
		{Text: "\n\nb", Producer: p},
		{Encrypted: []byte("D"), Signature: []byte("rs_1"), Producer: p},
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

func TestAppendReplay(t *testing.T) {
	tests := []struct {
		r      fantasy.Reasoning
		format string
		want   string
	}{
		{fantasy.Reasoning{Text: "t", Signature: []byte("S")}, FormatAnthropic,
			`[{"type":"reasoning.text","text":"t","signature":"S","format":"anthropic-claude-v1","index":0}]`},
		{fantasy.Reasoning{Encrypted: []byte("R")}, FormatAnthropic,
			`[{"type":"reasoning.encrypted","data":"R","format":"anthropic-claude-v1","index":0}]`},
		{fantasy.Reasoning{Text: "s", Encrypted: []byte("D"), Signature: []byte("rs_1")}, FormatOpenAI,
			`[{"type":"reasoning.summary","summary":"s","format":"openai-responses-v1","index":0},{"type":"reasoning.encrypted","data":"D","id":"rs_1","format":"openai-responses-v1","index":0}]`},
		{fantasy.Reasoning{Encrypted: []byte("G"), Signature: []byte("call_1")}, FormatGemini,
			`[{"type":"reasoning.encrypted","data":"G","id":"call_1","format":"google-gemini-v1","index":0}]`},
		{fantasy.Reasoning{Text: "x"}, FormatUnknown,
			`[{"type":"reasoning.text","text":"x","format":"unknown","index":0}]`},
		{fantasy.Reasoning{}, FormatUnknown, ``},
	}
	for _, tt := range tests {
		got := AppendReplay(nil, &tt.r, tt.format)
		if string(got) != tt.want {
			t.Errorf("%+v:\n got %s\nwant %s", tt.r, got, tt.want)
		}
	}
	list := AppendReplay(nil, &fantasy.Reasoning{Text: "a"}, FormatUnknown)
	list = AppendReplay(list, &fantasy.Reasoning{Text: "b"}, FormatUnknown)
	if !list.IsValid() || strings.Count(string(list), `"type"`) != 2 {
		t.Fatalf("appended list %s", list)
	}
}

func TestReasoningOf(t *testing.T) {
	for rc, want := range map[fantasy.ReasoningConfig]string{
		{}:                                       `{"enabled":true}`,
		{Effort: fantasy.EffortMedium}:           `{"effort":"medium"}`,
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
		var list jsontext.Value
		var ps []fantasy.Reasoning
		for i := range got {
			ps = append(ps, d.piece(&got[i]))
		}
		for i := range ps {
			f, _ := FormatOf("gw", "m", ps[i].Producer)
			list = AppendReplay(list, &ps[i], f)
		}
		if list == nil {
			return
		}
		if !list.IsValid() {
			t.Fatalf("replay is not JSON: %s", list)
		}
		again, err := NewDecoder("gw", "m").Parse(list, nil, "")
		if err != nil {
			t.Fatalf("replay does not parse: %v", err)
		}
		var a, b strings.Builder
		for _, p := range ps {
			a.WriteString(strings.TrimPrefix(p.Text, "\n\n") + string(p.Signature) + string(p.Encrypted))
		}
		d2 := NewDecoder("gw", "m")
		for i := range again {
			p := d2.piece(&again[i])
			b.WriteString(p.Text + string(p.Signature) + string(p.Encrypted))
		}
		if a.String() != b.String() {
			t.Fatalf("replay lost content:\n%q\n%q", a.String(), b.String())
		}
	})
}
