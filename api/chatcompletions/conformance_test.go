package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/jsonr"
)

// TestScannerIntegers: an integer field takes an int64, written plainly or
// as a float of the same value, or null, and nothing else. A string,
// fraction or overflow used to read as 0 (or a truncated fraction), which
// merged "index":"1" into choice 0 silently.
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
	// Floats that are integers: some proxies send token counts so, and the
	// other APIs read them (jsonr.Int). Reflective decoding does not.
	for in, want := range map[string]int64{
		`1.0`: 1, `10.0`: 10, `1e3`: 1000, `1E3`: 1000, `1e-0`: 1, `-2.0`: -2, `1.5e1`: 15, `0.0`: 0,
		`9007199254740993.0`: 1<<53 + 1, // exact, not through a float64
	} {
		var d ChunkDecoder
		var c Chunk
		doc := `{"choices":[{"index":` + in + `}],"usage":{"prompt_tokens":` + in + `}}`
		if err := d.Decode([]byte(doc), &c); err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if c.Usage.PromptTokens != want || int64(c.Choices[0].Index) != want {
			t.Errorf("%s decoded as %d and %d, want %d", in, c.Usage.PromptTokens, c.Choices[0].Index, want)
		}
	}
	for _, in := range []string{
		`"1"`, `""`, `1.5`, `15e-1`, `1e30`, `9223372036854775808.0`, `-1.5`, `true`, `false`, `{}`, `[]`, `[1]`,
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
			if n := in[0]; strings.HasPrefix(doc, `{"created"`) && (n == '-' || '0' <= n && n <= '9') {
				if err != nil { // a time may have a fraction, and nothing reads it
					t.Errorf("%s: %v", doc, err)
				}
				continue
			}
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

// TestScannerWholeFloats: the scanner reads the same numbers as integers as
// jsonr.Int, which the other APIs use.
func TestScannerWholeFloats(t *testing.T) {
	accepted := 0
	for _, mant := range []string{
		"0", "1", "9", "10", "25", "100", "1200", "123456789", "9007199254740993",
		"922337203685477580", "9223372036854775807", "9223372036854775808", "9223372036854775809",
		"18446744073709551615", "18446744073709551616", "100000000000000000000000", "123456789012345678901234567890",
	} {
		for _, frac := range []string{"", ".0", ".000", ".5", ".50", ".25", ".807", ".0000000001", ".00000000000000000000000"} {
			for _, exp := range []string{"", "e0", "e1", "E+2", "e3", "e-0", "e-1", "e-2", "e10", "e18", "e19", "e-23", "e99999999999999999999", "e-99999999999999999999"} {
				for _, sign := range []string{"", "-"} {
					in := sign + mant + frac + exp
					want, wantErr := jsonr.Int(jsontext.NewDecoder(strings.NewReader(in)), API)
					var s scanner
					s.reset([]byte(in))
					got := s.int()
					if (s.err != nil) != (wantErr != nil) || s.err == nil && got != want {
						t.Errorf("%s: scanner %d, %v; jsonr %d, %v", in, got, s.err, want, wantErr)
					}
					if s.err == nil {
						accepted++
					}
				}
			}
		}
	}
	if accepted < 500 {
		t.Errorf("only %d spellings accepted: the comparison covers too little", accepted)
	}
}
