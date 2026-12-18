package jsonrepair

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

var _ func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool) = Tool

func TestRepair(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"valid unchanged", `{"a": 1}`, `{"a": 1}`},
		{"valid with outer space unchanged", " {\"a\":1}\n", " {\"a\":1}\n"},
		{"fence", "```json\n{\"a\": 1}\n```", `{"a": 1}`},
		{"fence without language", "```\n{\"a\":1,}\n```", `{"a":1}`},
		{"prose around", `Here are the arguments: {"q": "go"} Let me know.`, `{"q": "go"}`},
		{"fence after prose", "Arguments:\n```json\n{\"a\":1}\n```", `{"a":1}`},
		{"prose ending in colon", "Calling the tool with: {\"a\":1}", `{"a":1}`},
		{"prose with apostrophes", "I'll call it now:\n{\"q\": 1}\nThat's all.", `{"q": 1}`},
		{"function name prefix", `search {"q":"x"}`, `{"q":"x"}`},
		{"trailing comma object", `{"a":1,}`, `{"a":1}`},
		{"trailing comma keeps spacing", `{"a":1, }`, `{"a":1 }`},
		{"trailing comma array", `{"a":[1,2,],}`, `{"a":[1,2]}`},
		{"trailing comma nested", `{"a":{"b":1,},}`, `{"a":{"b":1}}`},
		{"single quotes", `{'a': 'b'}`, `{"a": "b"}`},
		{"single quotes with double inside", `{'a': 'say "hi"'}`, `{"a": "say \"hi\""}`},
		{"single quotes escaped quote", `{'a': 'it\'s'}`, `{"a": "it's"}`},
		{"single quotes valid escapes", `{'a': 'x\\y\n\"'}`, `{"a": "x\\y\n\""}`},
		{"apostrophe in double quotes", `{"a": "it's",}`, `{"a": "it's"}`},
		{"unquoted keys", `{a: 1, b_2: "x", $ref: null}`, `{"a": 1, "b_2": "x", "$ref": null}`},
		{"python literals", `{"a": True, "b": False, "c": None}`, `{"a": true, "b": false, "c": null}`},
		{"undefined", `{"a": undefined}`, `{"a": null}`},
		{"raw newline and tab", "{\"code\": \"l1\nl2\tx\r\"}", `{"code": "l1\nl2\tx\r"}`},
		{"raw control", "{\"a\":\"x\x01\x1f\b\f\"}", `{"a":"x\u0001\u001f\b\f"}`},
		{"regex escapes", `{"re": "\d+\.\w"}`, `{"re": "\\d+\\.\\w"}`},
		{"windows path", `{"p": "C:\Users\me\x"}`, `{"p": "C:\\Users\\me\\x"}`},
		{"bad unicode escape", `{"p": "C:\users"}`, `{"p": "C:\\users"}`},
		{"valid escapes byte identical", `{"a": "x\"y\\z\n\u00e9\/\ud83d\ude00", }`, `{"a": "x\"y\\z\n\u00e9\/\ud83d\ude00" }`},
		{"PR 473 strings", `{"a": "val\\", "b": "\\", "\"": "x",}`, `{"a": "val\\", "b": "\\", "\"": "x"}`},
		{"line comment", "{\n  // the query\n  \"q\": \"x\"\n}", "{\n  \n  \"q\": \"x\"\n}"},
		{"block comment", `{"q": /* why */ "x", /* end */}`, `{"q":  "x" }`},
		{"comment markers in string", `{"url": "http://x/*y*/",}`, `{"url": "http://x/*y*/"}`},
		{"trailing comment", `{"a":1} // done`, `{"a":1}`},
		{"double encoded", `"{\"a\":1}"`, `{"a":1}`},
		{"double encoded needing repair", `"{\"a\":1,}"`, `{"a":1}`},
		{"double encoded with space", ` "  {\"a\":1}  " `, `{"a":1}`},
		{"bom", "\ufeff{\"a\":1}", `{"a":1}`},
		{"space then bom", " \ufeff {\"a\":1,}", `{"a":1}`},
		{"numbers exact", `{"n": 9007199254740993, "d": 1234567890.123456789, "f": 9007199254740993.0, "e": 1E+400, "z": -0.0,}`,
			`{"n": 9007199254740993, "d": 1234567890.123456789, "f": 9007199254740993.0, "e": 1E+400, "z": -0.0}`},
		{"empty object", `{,}`, ""},
		{"empty object valid", `{}`, `{}`},
		{"unicode kept", "{'名前': 'ü\U0001F600',}", `{"名前": "ü😀"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Repair([]byte(tt.in))
			if tt.want == "" {
				if ok {
					t.Fatalf("Repair(%q) = %q, want refusal", tt.in, got)
				}
				return
			}
			if !ok || string(got) != tt.want {
				t.Fatalf("Repair(%q) = %q, %v; want %q", tt.in, got, ok, tt.want)
			}
		})
	}
}

func TestRefuse(t *testing.T) {
	tests := []struct{ name, in string }{
		{"empty", ""},
		{"blank", " \n\t"},
		{"bom only", "\ufeff"},
		{"truncated object", `{"a":1`},
		{"truncated after comma", `{"a":1,`},
		{"truncated after colon", `{"a":`},
		{"truncated key", `{"a`},
		{"truncated string", `{"a":"unterminated`},
		{"truncated escape", `{"a":"x\`},
		{"truncated array", `{"a":[1,2`},
		{"truncated nested", `{"a":{"b":1}`},
		{"open brace", `{`},
		{"truncated in fence", "```json\n{\"a\": 1,\n```"},
		{"unterminated block comment", `{"a":1 /* x }`},
		{"concatenated", `{"a":1}{"b":2}`},
		{"concatenated spaced", `{"a":1} {"b":2}`},
		{"concatenated lines", "{\"a\":1}\n{\"b\":2}"},
		{"concatenated comma", `{"a":1},{"b":2}`},
		{"extra close", `{"a":1}}`},
		{"array", `[{"a":1}]`},
		{"array of scalars", `[1,2,]`},
		{"number", `1`},
		{"string", `"x"`},
		{"literal", `true`},
		{"null", `null`},
		{"double encoded array", `"[1]"`},
		{"double encoded string", `"\"x\""`},
		{"double encoded truncated", `"{\"a\":1"`},
		{"double encoded unterminated", `"{\"a\":1}`},
		{"NaN", `{"a": NaN}`},
		{"Infinity", `{"a": Infinity}`},
		{"-Infinity", `{"a": -Infinity}`},
		{"+Infinity", `{"a": +Infinity}`},
		{"+NaN", `{"a": +NaN}`},
		{"plus number", `{"a": +1}`},
		{"hex", `{"a": 0x1F}`},
		{"leading zero", `{"a": 01}`},
		{"leading dot", `{"a": .5}`},
		{"trailing dot", `{"a": 1.}`},
		{"underscore number", `{"a": 1_000}`},
		{"unquoted value", `{"a": hello}`},
		{"unquoted value with spaces", `{"a": hello world}`},
		{"missing comma", `{"a":1 "b":2}`},
		{"missing comma strings", `{"a": 'x' 'y'}`},
		{"missing colon", `{"a" 1}`},
		{"doubled comma", `{"a":1,,"b":2}`},
		{"leading comma", `{,"a":1}`},
		{"array leading comma", `{"a":[,1]}`},
		{"array doubled comma", `{"a":[1,,2]}`},
		{"duplicate keys", `{"a":1,"a":2}`},
		{"duplicate keys repaired", `{a:1,"a":2,}`},
		{"js escaped apostrophe in double quotes", `{"a": "it\'s"}`},
		{"unescaped inner quote", `{"a": "say "hi""}`},
		{"invalid utf8", "{\"a\":\"\xff\",}"},
		{"lone surrogate", `{"a":"\ud800",}`},
		{"members without braces", `"a": 1`},
		{"members then object", `a: 1, b: {"c": 2}`},
		{"key before object", `args: {"a":1}`},
		{"key on its own line", "```json\nargs: {\"a\":1}\n```"},
		{"single quoted key before object", `'args': {"a":1}`},
		{"member after object", "{\"a\":1}\nb: 2"},
		{"quoted key before object", `"args": {"a":1}`},
		{"number before", `1 {"a":1}`},
		{"literal before", `true {"a":1}`},
		{"number after", `{"a":1} 2`},
		{"literal after", `{"a":1} null`},
		{"string after", `{"a":1} "x"`},
		{"member after", `{"a":1}, "b": 2`},
		{"single quoted after", `{"a":1} 'x'`},
		{"quotes in leading prose", `call "search" with {"q":1}`},
		{"single quoted whole", `'{"a":1}'`},
		{"non-identifier key", `{my-key: 1}`},
		{"non-ascii key", `{ключ: 1}`},
		{"raw control outside string", "{\x01\"a\":1}"},
		{"too deep", "{\"a\":" + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + ",}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := Repair([]byte(tt.in)); ok {
				t.Fatalf("Repair(%q) = %q, want refusal", tt.in, got)
			}
		})
	}
}

// corpus holds arguments shaped like real model output: open-weight models
// served through OpenAI-compatible endpoints get these wrong most.
var corpus = []struct {
	name, in, want string
}{
	{
		"kimi fenced with trailing comma",
		"```json\n{\n  \"command\": \"ls -la\",\n  \"timeout\": 30,\n}\n```",
		"{\n  \"command\": \"ls -la\",\n  \"timeout\": 30\n}",
	},
	{
		"glm python dict edit",
		`{'file_path': '/src/main.go', 'old_string': 'fmt.Println("hi")', 'new_string': 'fmt.Println("bye")', 'replace_all': False}`,
		`{"file_path": "/src/main.go", "old_string": "fmt.Println(\"hi\")", "new_string": "fmt.Println(\"bye\")", "replace_all": false}`,
	},
	{
		"qwen write with raw newlines",
		"{\"path\": \"main.py\", \"content\": \"def f(x):\n\tif x:\n\t\treturn 'yes'\n\treturn None\n\"}",
		`{"path": "main.py", "content": "def f(x):\n\tif x:\n\t\treturn 'yes'\n\treturn None\n"}`,
	},
	{
		"llama python literals",
		`{"query": "weather in Paris", "units": None, "verbose": False, "cache": True}`,
		`{"query": "weather in Paris", "units": null, "verbose": false, "cache": true}`,
	},
	{
		"grep regex escapes",
		`{"pattern": "func\s+\w+\(ctx context\.Context", "path": ".", "include": "*.go"}`,
		`{"pattern": "func\\s+\\w+\\(ctx context\\.Context", "path": ".", "include": "*.go"}`,
	},
	{
		"windows path",
		`{"path": "C:\Program Files\app\config.json"}`,
		`{"path": "C:\\Program Files\\app\\config.json"}`,
	},
	{
		"prose then arguments",
		"I'll search for that.\n\n{\"query\": \"golang generics\", \"limit\": 5}",
		`{"query": "golang generics", "limit": 5}`,
	},
	{
		"double encoded by openai-compatible server",
		`"{\"city\": \"Paris\", \"days\": 3}"`,
		`{"city": "Paris", "days": 3}`,
	},
	{
		"js object keys",
		`{city: "Paris", days: 3, include_hourly: true}`,
		`{"city": "Paris", "days": 3, "include_hourly": true}`,
	},
	{
		"json5 comments",
		"{\n  \"todos\": [\n    {\"content\": \"write tests\", \"status\": \"pending\"}, // first\n  ],\n}",
		"{\n  \"todos\": [\n    {\"content\": \"write tests\", \"status\": \"pending\"} \n  ]\n}",
	},
	{
		"bash heredoc with raw newlines and quotes",
		"{\"command\": \"cat <<'EOF' > a.txt\nline \\\"one\\\"\nEOF\", \"description\": \"write file\",}",
		`{"command": "cat <<'EOF' > a.txt\nline \"one\"\nEOF", "description": "write file"}`,
	},
	{
		"sed with backslashes",
		`{'command': 'sed -i "s/\s\+$//" main.go'}`,
		`{"command": "sed -i \"s/\\s\\+$//\" main.go"}`,
	},
	{
		"nested edits with trailing commas",
		`{"edits": [{"old": "a", "new": "b",}, {"old": "c", "new": "d",},],}`,
		`{"edits": [{"old": "a", "new": "b"}, {"old": "c", "new": "d"}]}`,
	},
	{
		"big ids exact",
		`{"issue_id": 18446744073709551617, "price": 0.1000000000000000055511151231257827,}`,
		`{"issue_id": 18446744073709551617, "price": 0.1000000000000000055511151231257827}`,
	},
	// Refusals: guessing would run the wrong tool input.
	{"hufu concatenated objects", `{"path": "a.go"}{"path": "b.go"}`, ""},
	{"truncated at max tokens", "{\"path\": \"main.go\", \"content\": \"package main\n\nfunc main() {", ""},
	{"truncated inside nested", `{"todos": [{"content": "a", "status": "pending"}, {"content": "b"`, ""},
	{"parallel calls as array", `[{"path": "a.go"}, {"path": "b.go"}]`, ""},
	{"unquoted string value", `{"path": main.go}`, ""},
	{"nan from python", `{"threshold": NaN}`, ""},
	{"js escape in double quotes", `{"msg": "don\'t panic"}`, ""},
}

func TestCorpus(t *testing.T) {
	for _, tt := range corpus {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Repair([]byte(tt.in))
			if tt.want == "" {
				if ok {
					t.Fatalf("Repair(%q) = %q, want refusal", tt.in, got)
				}
				return
			}
			if !ok || string(got) != tt.want {
				t.Fatalf("Repair(%q) =\n%s, %v; want\n%s", tt.in, got, ok, tt.want)
			}
		})
	}
}

// quoted is how adapters store arguments that did not parse.
func quoted(s string) jsontext.Value {
	q, err := jsontext.AppendQuote(nil, s)
	if err != nil {
		panic(err)
	}
	return q
}

func TestTool(t *testing.T) {
	tests := []struct {
		name    string
		call    fantasy.ToolCall
		want    string
		invalid bool // want Invalid after the call
		ok      bool
	}{
		{"invalid repaired", fantasy.ToolCall{Input: quoted(`{'a': 1,}`), Invalid: true}, `{"a": 1}`, false, true},
		{"invalid fenced", fantasy.ToolCall{Input: quoted("```json\n{\"a\":1}\n```"), Invalid: true}, `{"a":1}`, false, true},
		{"invalid refused", fantasy.ToolCall{Input: quoted(`{"a": 1`), Invalid: true}, "", true, false},
		{"invalid concatenated refused", fantasy.ToolCall{Input: quoted(`{"a":1}{"b":2}`), Invalid: true}, "", true, false},
		{"invalid raw input", fantasy.ToolCall{Input: jsontext.Value(`{a: 1}`), Invalid: true}, `{"a": 1}`, false, true},
		{"invalid double encoded", fantasy.ToolCall{Input: quoted(`"{\"a\":1}"`), Invalid: true}, `{"a":1}`, false, true},
		{"valid object untouched", fantasy.ToolCall{Input: jsontext.Value(`{"a":1}`)}, "", false, false},
		{"valid array untouched", fantasy.ToolCall{Input: jsontext.Value(`[1]`)}, "", false, false},
		{"double encoded string", fantasy.ToolCall{Input: jsontext.Value(`"{\"a\":1}"`)}, `{"a":1}`, false, true},
		{"plain string refused", fantasy.ToolCall{Input: jsontext.Value(`"hello"`)}, "", false, false},
		{"valid string with prose and object refused", fantasy.ToolCall{Input: jsontext.Value(`"call tool with {\"a\":1}"`)}, "", false, false},
		{"triple encoded refused", fantasy.ToolCall{Input: jsontext.Value(`"\"{\\\"a\\\":1}\""`)}, "", false, false},
		{"bad string refused", fantasy.ToolCall{Input: jsontext.Value(`"\x"`), Invalid: true}, "", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.call.ID, tt.call.Name = "call_1", "tool"
			orig := bytes.Clone(tt.call.Input)
			got, ok := Tool(t.Context(), tt.call, nil)
			if ok != tt.ok || got.Invalid != tt.invalid || got.ID != "call_1" || got.Name != "tool" {
				t.Fatalf("Tool = %+v, %v; want ok=%v invalid=%v", got, ok, tt.ok, tt.invalid)
			}
			if !bytes.Equal(tt.call.Input, orig) {
				t.Fatalf("Tool modified the caller's Input: %q", tt.call.Input)
			}
			if !ok {
				if !bytes.Equal(got.Input, orig) {
					t.Fatalf("refused call changed Input to %q", got.Input)
				}
				return
			}
			if string(got.Input) != tt.want {
				t.Fatalf("Input = %q, want %q", got.Input, tt.want)
			}
		})
	}
}

// validObjects seed the fuzzers and the byte-identity checks.
var validObjects = []string{
	`{}`,
	`{"a":1}`,
	` {"a": [1, 2.5e-3, -0, true, false, null, {"b": {}}]} `,
	`{"s": "x\"y\\z\n\u00e9\/\ud83d\ude00\t", "": ""}`,
	`{"a": "val\\", "b": "\\", "\"": "x"}`,
	`{"n": 9007199254740993, "d": 1234567890.123456789, "e": 1E+400}`,
	"{\n\t\"nested\": {\"deep\": [[[]]]}\n}",
	`{"re": "\\d+", "path": "C:\\Users"}`,
	`{"url": "http://x/*y*/ // z"}`,
}

func TestValidUnchanged(t *testing.T) {
	for _, in := range validObjects {
		got, ok := Repair([]byte(in))
		if !ok || string(got) != in {
			t.Errorf("Repair(%q) = %q, %v; want it unchanged", in, got, ok)
		}
	}
}

// FuzzValidUnchanged checks that a valid object comes back byte for byte,
// for arbitrary inputs and for any valid value nested in an object.
func FuzzValidUnchanged(f *testing.F) {
	for _, s := range validObjects {
		f.Add([]byte(s))
	}
	f.Add([]byte(`"x"`))
	f.Add([]byte(`[1,{"a":null}]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		check := func(in []byte) {
			if v := jsontext.Value(in); v.Kind() != '{' || !v.IsValid() {
				return
			}
			got, ok := Repair(in)
			if !ok || !bytes.Equal(got, in) {
				t.Fatalf("Repair(%q) = %q, %v; want it unchanged", in, got, ok)
			}
		}
		check(b)
		if jsontext.Value(b).IsValid() {
			check(append(append([]byte(`{"k": `), b...), '}'))
		}
	})
}

// FuzzTrailingComma checks that removing an inserted trailing comma gives
// back the original object exactly.
func FuzzTrailingComma(f *testing.F) {
	for _, s := range validObjects {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v := jsontext.Value(bytes.TrimSpace(b))
		if v.Kind() != '{' || !v.IsValid() || len(v) < 3 {
			return
		}
		if len(bytes.TrimSpace(v[1:len(v)-1])) == 0 {
			return // {,} is refused
		}
		in := append(bytes.Clone(v[:len(v)-1]), ',', '}')
		got, ok := Repair(in)
		if !ok || !bytes.Equal(got, v) {
			t.Fatalf("Repair(%q) = %q, %v; want %q", in, got, ok, v)
		}
	})
}

// FuzzRepair checks that Repair never panics, only returns valid objects,
// and is idempotent.
func FuzzRepair(f *testing.F) {
	for _, s := range validObjects {
		f.Add([]byte(s))
	}
	for _, c := range corpus {
		f.Add([]byte(c.in))
	}
	f.Add([]byte("```json\n{'a': True, b: [1,2,], /* c */ \"d\": \"\\d\n\"}\n```"))
	f.Add([]byte(`"{\"a\":1,}"`))
	f.Fuzz(func(t *testing.T, b []byte) {
		in := bytes.Clone(b)
		got, ok := Repair(b)
		if !bytes.Equal(b, in) {
			t.Fatalf("Repair modified its input")
		}
		if !ok {
			return
		}
		if v := jsontext.Value(got); v.Kind() != '{' || !v.IsValid() {
			t.Fatalf("Repair(%q) = %q, not a valid object", b, got)
		}
		again, ok := Repair(got)
		if !ok || !bytes.Equal(again, got) {
			t.Fatalf("not idempotent: Repair(%q) = %q, then %q, %v", b, got, again, ok)
		}
	})
}

// malformed10K is a ~10 KB write-file call with single quotes, raw
// newlines, regex escapes and trailing commas.
func malformed10K() []byte {
	var b bytes.Buffer
	b.WriteString("```json\n{'path': '/src/parse.go', 'content': '")
	for b.Len() < 10<<10-200 {
		b.WriteString("func parse(s string) {\n\tre := regexp.MustCompile(\"\\d+\\.\\w*\")\n\treturn re.FindString(s) // it\\'s fine\n}\n")
	}
	b.WriteString("', overwrite: True, 'tags': ['go', 'regex',],}\n```")
	return b.Bytes()
}

func TestMalformed10K(t *testing.T) {
	in := malformed10K()
	got, ok := Repair(in)
	if !ok || !jsontext.Value(got).IsValid() {
		t.Fatalf("Repair failed on the benchmark input")
	}
}

func BenchmarkRepair10K(b *testing.B) {
	in := malformed10K()
	b.SetBytes(int64(len(in)))
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := Repair(in); !ok {
			b.Fatal("refused")
		}
	}
}

func BenchmarkRepairValid10K(b *testing.B) {
	got, _ := Repair(malformed10K())
	b.SetBytes(int64(len(got)))
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := Repair(got); !ok {
			b.Fatal("refused")
		}
	}
}

func BenchmarkTool10K(b *testing.B) {
	call := fantasy.ToolCall{ID: "c", Name: "write", Input: quoted(string(malformed10K())), Invalid: true}
	b.SetBytes(int64(len(call.Input)))
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := Tool(context.Background(), call, nil); !ok {
			b.Fatal("refused")
		}
	}
}
