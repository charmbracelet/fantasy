package responses

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/internal/cassette"
)

// payloads returns every recorded stream event payload: the cassettes and
// the benchmark fixtures.
func payloads(tb testing.TB) []string {
	var out []string
	var files []string
	for _, pat := range []string{"TestOpenAIResponses*/*/*.json", "TestAzureResponses*/*/*.json", "TestOpenAIWebSearch/*.json", "v2/bedrock-responses*/*.json"} {
		m, _ := filepath.Glob(filepath.Join("../../testdata/cassettes", pat))
		files = append(files, m...)
	}
	for _, p := range files {
		is, err := cassette.Load(p)
		if err != nil {
			tb.Fatal(err)
		}
		for i := range is {
			if !is[i].IsStream() {
				continue
			}
			for chunk := range strings.SplitSeq(string(is[i].ResponseBody()), "\n\n") {
				if _, d, ok := strings.Cut(chunk, "data: "); ok && d != "[DONE]" {
					out = append(out, d)
				}
			}
		}
	}
	for _, s := range []benchfixture.Spec{benchfixture.Tiny(benchfixture.Responses), benchfixture.Long(benchfixture.Responses)} {
		for _, e := range s.Events() {
			out = append(out, e.Data)
		}
	}
	return out
}

// checkFast fails when the fast path accepts data and the jsontext path
// does not decode it to the same event. It reports whether fast accepted.
func checkFast(t *testing.T, data []byte) bool {
	t.Helper()
	var f fast
	var got StreamEvent
	if !f.event(data, &got) {
		return false
	}
	var x eventDecoder
	var want StreamEvent
	if err := x.slow(data, &want); err != nil {
		t.Fatalf("fast path accepted what jsontext rejects (%v):\n%s", err, data)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fast and jsontext disagree on %s\nfast %+v\nslow %+v", data, got, want)
	}
	return true
}

// TestFastRecorded: every recorded payload takes the fast path and
// decodes as jsontext decodes it.
func TestFastRecorded(t *testing.T) {
	ps := payloads(t)
	if len(ps) < 100 {
		t.Fatalf("only %d payloads", len(ps))
	}
	for _, p := range ps {
		if !checkFast(t, []byte(p)) {
			t.Errorf("fast path declined a recorded payload:\n%s", p)
		}
	}
}

// TestFastDeclines: inputs whose decoding the fast path leaves to jsontext.
func TestFastDeclines(t *testing.T) {
	for _, in := range []string{
		``, ` `, `null`, `[]`, `"x"`,
		`{"type":"x"} x`, `{"type":"x"}}`, `{"type":"x"`, `{"type":"x",}`, `{"type" "x"}`,
		`{"delta":"\ud83d\ude00"}`, `{"delta":"\udc00"}`, `{"\u0074ype":"x"}`,
		`{"output_index":1.0}`, `{"output_index":1e2}`, `{"output_index":-}`, `{"output_index":01}`, `{"output_index":1234567890123456789}`,
		`{"output_index":"1"}`, `{"delta":1}`, `{"code":true}`, `{"error":[]}`, `{"response":"x"}`,
		"{\"delta\":\"\xff\"}", "{\"x\":\"\xc3\"}", "{\"delta\":\"a\x01\"}", `{"delta":"\x"}`, `{"delta":"\u12"}`,
		`{"x":nul}`, `{"x":tru}`, `{"x":[1,]}`, `{"x":[1 2]}`, `{"x":1.}`, `{"x":.5}`, `{"x":-01}`, `{"x":1e}`,
		`{"item":{"type":"message","content":{}}}`, `{"item":{"type":"message","summary":{}}}`, `{"item":{"type":"message","summary":[1]}}`,
		`{"item":{"type":7}}`, `{"item":[]}`,
		strings.Repeat(`{"x":`, fastDepth+1) + `1` + strings.Repeat(`}`, fastDepth+1),
	} {
		var f fast
		var e StreamEvent
		if f.event([]byte(in), &e) {
			t.Errorf("fast path accepted %q", in)
		}
	}
}

// TestFastAccepts: shapes the fast path decodes, each checked against
// jsontext.
func TestFastAccepts(t *testing.T) {
	for _, in := range []string{
		`{}`, ` {"type" : "response.output_text.delta" , "delta" : "a\"b\\n\u00e9\/" } `, `{"delta":null,"type":null}`,
		`{"type":"x","type":"y","output_index":-0,"content_index":123456789012345678}`,
		`{"x":{"y":[1,-2.5e+3,true,false,null,"s",{}]},"delta":"é"}`,
		`{"code":-1.5e3,"message":"m"}`, `{"error":"bare"}`, `{"error":null}`, `{"error":{"code":"c","resets_in_seconds":7}}`,
		`{"response":null}`, `{"response":{"id":"r","usage":{"input_tokens":1},"usage":{"output_tokens":2}}}`,
		`{"response":{"incomplete_details":{"reason":"max_output_tokens","x":1},"status":"incomplete","error":{"message":"e"}}}`,
		`{"item":null}`, `{"item":{"type":"web_search_call","action":{"q":[1]},"type":"x"}}`,
		`{"item":{"type":"x","type":"message","content":[null,{"type":"output_text","text":"t","q":1}],"content":"s"}}`,
		`{"item":{"type":"reasoning","summary":[],"encrypted_content":"e","id":"rs"}}`,
		`{"item":{"type":"function_call","output":[{"type":"input_text"}],"summary":null,"call_id":"c","name":"n","arguments":"{}"}}`,
		`{"item":{"role":"user","content":null}}`,
		// Citations: an annotation event, and annotations on a part of an item.
		`{"type":"response.output_text.annotation.added","output_index":3,"content_index":0,"annotation_index":1,"annotation":{"type":"url_citation","end_index":333,"start_index":239,"title":"東京都の統計","url":"https://example.com/?a=1&b=2"}}`,
		`{"type":"response.output_text.annotation.added","annotation":null,"annotation_index":0,"output_index":0}`,
		`{"item":{"type":"message","content":[null,{"type":"output_text","text":"t","annotations":[{"type":"file_citation","file_id":"f","start_index":1.0,"end_index":2},{"type":"new_citation","title":"t","q":[1,2]},{"type":"x","start_index":null}]},{"type":"output_text","text":"u","annotations":[]},{"type":"output_text","text":"v","annotations":null}]}}`,
		`{"item":{"type":"message","content":[{"type":"output_text","text":"t","annotations":"s"}]}}`,
	} {
		if !checkFast(t, []byte(in)) {
			t.Errorf("fast path declined %s", in)
		}
	}
}

// FuzzFastEvent holds the fast path to the jsontext path: whatever it
// accepts must decode identically.
func FuzzFastEvent(f *testing.F) {
	for _, p := range payloads(f) {
		f.Add([]byte(p))
	}
	eventSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		checkFast(t, data)
	})
}

// TestSlowRejectsTrailing: the jsontext path must reject trailing data even
// when it starts with a byte that cannot begin a token (x, }, ~, NUL),
// which PeekKind alone reports as EOF.
func TestSlowRejectsTrailing(t *testing.T) {
	for _, in := range []string{
		`{"type":"x"} x`, `{"type":"x"}}`, `{"type":"x"}~`, "{\"type\":\"x\"}\x00",
		`{"type":"x"} {"type":"y"}`, `{"type":"x"} 1`, `{"type":"x"}null`,
	} {
		var x eventDecoder
		var e StreamEvent
		if err := x.slow([]byte(in), &e); err == nil {
			t.Errorf("slow path accepted trailing data %q", in)
		}
	}
	// A lone value with only trailing whitespace is fine.
	var x eventDecoder
	var e StreamEvent
	if err := x.slow([]byte(`{"type":"x"}  `+"\n"), &e); err != nil {
		t.Errorf("trailing whitespace rejected: %v", err)
	}
}
