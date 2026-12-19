package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

// TestScannerIntegers: an integer field takes an int64 or null and nothing
// else. A string, fraction, exponent or overflow used to read as 0 (or a
// truncated fraction), which merged "index":"1" into choice 0 silently.
func TestScannerIntegers(t *testing.T) {
	good := map[string]int64{
		`0`:                    0,
		`7`:                    7,
		`-5`:                   -5,
		`-0`:                   0,
		`null`:                 0,
		`1234567890123456789`:  1234567890123456789, // 19 digits: used to read as 0
		`9223372036854775807`:  1<<63 - 1,
		`-9223372036854775808`: -1 << 63,
	}
	for in, want := range good {
		var d ChunkDecoder
		var c Chunk
		doc := `{"choices":[],"usage":{"prompt_tokens":` + in + `}}`
		if err := d.Decode([]byte(doc), &c); err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got := c.Usage.PromptTokens; got != want {
			t.Errorf("%s decoded as %d, want %d", in, got, want)
		}
		var ref chunkView
		if err := json.Unmarshal([]byte(doc), &ref, lenient...); err != nil || ref.Usage.PromptTokens != want {
			t.Errorf("%s: reference %v %v", in, ref.Usage, err)
		}
	}
	for _, in := range []string{
		`"1"`, `""`, `1.5`, `1.0`, `1e3`, `1E3`, `1e-0`, `-1.5`, `true`, `false`, `{}`, `[]`, `[1]`,
		`9223372036854775808`, `-9223372036854775809`, `10000000000000000000`, `99999999999999999999`, `18446744073709551616`,
	} {
		for _, doc := range []string{
			`{"choices":[],"usage":{"prompt_tokens":` + in + `}}`,
			`{"created":` + in + `}`,
			`{"choices":[{"index":` + in + `,"delta":{"content":"from the wrong choice"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":` + in + `}]}}]}`,
		} {
			var d ChunkDecoder
			var c Chunk
			err := d.Decode([]byte(doc), &c)
			if err == nil {
				t.Errorf("%s accepted as %+v", doc, c)
			}
			var ref chunkView
			if json.Unmarshal([]byte(doc), &ref, lenient...) == nil {
				t.Errorf("%s: the reference accepts it; the scanner would then be stricter than json", doc)
			}
		}
	}
}

// TestDuplicateArrayMembers: with duplicate names allowed, json keeps the
// last array member (slices are reset, not appended to), so does the scanner.
func TestDuplicateArrayMembers(t *testing.T) {
	for _, doc := range []string{
		`{"choices":[{"index":0,"delta":{"content":"A"}}],"choices":[{"index":0,"delta":{"content":"B"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"A"}},{"index":1,"delta":{"content":"C"}}],"choices":[{"index":0,"delta":{"content":"B"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"A"}}],"choices":null}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a"}],"tool_calls":[{"index":0,"id":"b"}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a"},{"index":1,"id":"c"}],"tool_calls":[{"index":0,"id":"b"}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a"}],"tool_calls":null}}]}`,
	} {
		var d ChunkDecoder
		var c Chunk
		if err := d.Decode([]byte(doc), &c); err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		var ref chunkView
		if err := json.Unmarshal([]byte(doc), &ref, lenient...); err != nil {
			t.Fatalf("%s: reference: %v", doc, err)
		}
		if len(c.Choices) != len(ref.Choices) {
			t.Errorf("%s: %d choices, reference %d", doc, len(c.Choices), len(ref.Choices))
			continue
		}
		for i := range c.Choices {
			got, want := c.Choices[i].Delta, ref.Choices[i].Delta
			if got.Content != want.Content || len(got.ToolCalls) != len(want.ToolCalls) {
				t.Errorf("%s: choice %d %+v, reference %+v", doc, i, got, want)
				continue
			}
			for j := range got.ToolCalls {
				if got.ToolCalls[j].ID != want.ToolCalls[j].ID {
					t.Errorf("%s: tool call %d id %q, reference %q", doc, j, got.ToolCalls[j].ID, want.ToolCalls[j].ID)
				}
			}
		}
	}
}

// TestUnmarshalLeniency: json.Unmarshal into a Chunk runs the same scanner,
// so with the options the scanner documents (duplicate names, invalid
// UTF-8) it accepts the same bytes ChunkDecoder does and decodes the same
// values. The decoder's validation options are the caller's: a plain
// json.Unmarshal stays as strict as json is for every other type.
func TestUnmarshalLeniency(t *testing.T) {
	for _, doc := range []string{
		`{"id":"a","id":"b","choices":[]}`,
		"{\"id\":\"a\xffb\",\"choices\":[]}",
		"{\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\xc3\"}}],\"zz\":1,\"zz\":2}",
		`{"choices":[{"index":0,"delta":{"content":"A"}}],"choices":[{"index":0,"delta":{"content":"B"}}]}`,
	} {
		var d ChunkDecoder
		var fast Chunk
		ferr := d.Decode([]byte(doc), &fast)
		var viaJSON Chunk
		jerr := json.Unmarshal([]byte(doc), &viaJSON, lenient...)
		if (ferr == nil) != (jerr == nil) {
			t.Errorf("%q: Decode err %v, Unmarshal err %v", doc, ferr, jerr)
			continue
		}
		if ferr == nil && (fast.ID != viaJSON.ID || len(fast.Choices) != len(viaJSON.Choices) ||
			(len(fast.Choices) > 0 && fast.Choices[0].Delta.Content != viaJSON.Choices[0].Delta.Content)) {
			t.Errorf("%q: Decode %+v, Unmarshal %+v", doc, fast, viaJSON)
		}
	}
}

// TestDepthLimitIsIntentional documents the scanner's nesting cap: 1000,
// a tenth of jsontext's 10000. Past it the chunk fails with errDepth, a
// clear error, never a panic, a truncated value or a wrong one. A real
// chunk nests under ten deep; the cap exists so hostile input cannot grow
// the stack, and raising it would only help hostile input.
func TestDepthLimitIsIntentional(t *testing.T) {
	nest := func(n int) string { // n levels of arrays below the chunk object
		return `{"x":` + strings.Repeat("[", n) + strings.Repeat("]", n) + `}`
	}
	var d ChunkDecoder
	var c Chunk
	if err := d.Decode([]byte(nest(maxDepth-1)), &c); err != nil {
		t.Errorf("depth %d (the limit): %v", maxDepth, err)
	}
	for _, n := range []int{maxDepth, maxDepth + 1, 5000, 10000} {
		err := d.Decode([]byte(nest(n)), &c)
		if !errors.Is(err, errDepth) || !strings.Contains(err.Error(), "too deeply") {
			t.Errorf("depth %d: err = %v, want errDepth", n+1, err)
		}
	}
	// jsontext itself would take it: the limit is ours, deliberately.
	if !jsontext.Value(nest(maxDepth)).IsValid(lenient...) {
		t.Error("jsontext rejects depth 1001; the comparison is moot")
	}
	// The same cap through json.Unmarshal and the stream.
	var u Chunk
	if err := json.Unmarshal([]byte(nest(maxDepth)), &u, lenient...); !errors.Is(err, errDepth) {
		t.Errorf("Unmarshal at depth %d: %v", maxDepth+1, err)
	}
	_, _, err := collect("data: " + nest(maxDepth) + "\n\n")
	if !errors.Is(err, errDepth) {
		t.Errorf("stream at depth %d: %v", maxDepth+1, err)
	}
}
