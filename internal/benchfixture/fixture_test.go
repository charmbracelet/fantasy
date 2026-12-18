package benchfixture

import (
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

// decoded is what an independent decoder reads from a body.
type decoded struct {
	text, reasoning strings.Builder
	calls           []Call
	args            []strings.Builder
}

func (d *decoded) call(id, name string) {
	d.calls = append(d.calls, Call{ID: id, Name: name})
	d.args = append(d.args, strings.Builder{})
}

func (d *decoded) result() Result {
	r := Result{Text: d.text.String(), Reasoning: d.reasoning.String()}
	for i, c := range d.calls {
		c.Args = d.args[i].String()
		r.Calls = append(r.Calls, c)
	}
	return r
}

type anyMap = map[string]any

func get(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(anyMap)
			v = m[k]
		case int:
			a, _ := v.([]any)
			if k >= len(a) {
				return nil
			}
			v = a[k]
		}
	}
	return v
}

func str(v any, path ...any) string { s, _ := get(v, path...).(string); return s }

// decodeBody reads body with encoding/json alone, never with the code
// under test, so it can check the builders.
func decodeBody(t *testing.T, api string, body []byte) Result {
	t.Helper()
	var evs []Event
	switch api {
	case Converse:
		evs = readFrames(t, body)
	case Invoke:
		for _, f := range readFrames(t, body) {
			var m anyMap
			if err := json.Unmarshal([]byte(f.Data), &m); err != nil {
				t.Fatal(err)
			}
			raw, err := base64.StdEncoding.DecodeString(str(m, "bytes"))
			if err != nil {
				t.Fatal(err)
			}
			var e anyMap
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatal(err)
			}
			evs = append(evs, Event{Name: str(e, "type"), Data: string(raw)})
		}
		api = Messages
	default:
		evs = readSSE(string(body))
	}
	var d decoded
	for _, e := range evs {
		var m anyMap
		if err := json.Unmarshal([]byte(e.Data), &m); err != nil {
			t.Fatalf("%s: %v in %q", api, err, e.Data)
		}
		switch api {
		case ChatCompletions:
			delta := get(m, "choices", 0, "delta")
			d.text.WriteString(str(delta, "content"))
			d.reasoning.WriteString(str(delta, "reasoning_content"))
			if tc := get(delta, "tool_calls", 0); tc != nil {
				if id := str(tc, "id"); id != "" {
					d.call(id, str(tc, "function", "name"))
				}
				d.args[len(d.args)-1].WriteString(str(tc, "function", "arguments"))
			}
		case Messages:
			switch str(m, "type") {
			case "content_block_start":
				if str(m, "content_block", "type") == "tool_use" {
					d.call(str(m, "content_block", "id"), str(m, "content_block", "name"))
				}
			case "content_block_delta":
				d.text.WriteString(str(m, "delta", "text"))
				d.reasoning.WriteString(str(m, "delta", "thinking"))
				if pj := str(m, "delta", "partial_json"); pj != "" {
					d.args[len(d.args)-1].WriteString(pj)
				}
			}
		case Responses:
			switch str(m, "type") {
			case "response.output_text.delta":
				d.text.WriteString(str(m, "delta"))
			case "response.reasoning_summary_text.delta":
				d.reasoning.WriteString(str(m, "delta"))
			case "response.output_item.added":
				if str(m, "item", "type") == "function_call" {
					d.call(str(m, "item", "call_id"), str(m, "item", "name"))
				}
			case "response.function_call_arguments.delta":
				d.args[len(d.args)-1].WriteString(str(m, "delta"))
			}
		case GenerateContent:
			for _, p := range get(m, "candidates", 0, "content", "parts").([]any) {
				if fc := get(p, "functionCall"); fc != nil {
					d.call(str(fc, "id"), str(fc, "name"))
					b, _ := json.Marshal(get(fc, "args"))
					d.args[len(d.args)-1].Write(b)
				} else if get(p, "thought") == true {
					d.reasoning.WriteString(str(p, "text"))
				} else {
					d.text.WriteString(str(p, "text"))
				}
			}
		case Converse:
			switch e.Name {
			case "contentBlockStart":
				d.call(str(m, "start", "toolUse", "toolUseId"), str(m, "start", "toolUse", "name"))
			case "contentBlockDelta":
				d.text.WriteString(str(m, "delta", "text"))
				d.reasoning.WriteString(str(m, "delta", "reasoningContent", "text"))
				if in := str(m, "delta", "toolUse", "input"); in != "" {
					d.args[len(d.args)-1].WriteString(in)
				}
			}
		}
	}
	return d.result()
}

func sameJSON(t *testing.T, a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x, json.Deterministic(true))
	ya, _ := json.Marshal(y, json.Deterministic(true))
	return string(xa) == string(ya)
}

func TestStreamsDecode(t *testing.T) {
	for _, api := range APIs {
		for name, s := range map[string]Spec{"long": Long(api), "step": Step(api, 3), "final": Final(api), "tiny": Tiny(api)} {
			got, want := decodeBody(t, api, s.Body()), s.Want()
			if got.Text != want.Text || got.Reasoning != want.Reasoning {
				t.Errorf("%s %s: text %d/%d reasoning %d/%d bytes", api, name, len(got.Text), len(want.Text), len(got.Reasoning), len(want.Reasoning))
			}
			if len(got.Calls) != len(want.Calls) {
				t.Errorf("%s %s: %d calls, want %d", api, name, len(got.Calls), len(want.Calls))
				continue
			}
			for i, c := range got.Calls {
				w := want.Calls[i]
				if c.ID != w.ID || c.Name != w.Name || !sameJSON(t, c.Args, w.Args) {
					t.Errorf("%s %s: call %d = %s %s, want %s %s", api, name, i, c.ID, c.Name, w.ID, w.Name)
				}
			}
		}
	}
}

func TestLongShape(t *testing.T) {
	for _, api := range APIs {
		s := Long(api)
		frames := s.Frames()
		sizes := make([]int, len(frames))
		for i, f := range frames {
			sizes[i] = len(f)
		}
		slices.Sort(sizes)
		escaped := 0
		all := append(append([]string{}, s.Reasoning...), s.Text...)
		for _, c := range s.Calls {
			all = append(all, c.Frags...)
		}
		for _, d := range all {
			if quote(d) != d {
				escaped++
			}
		}
		if s.Deltas() < 4000 {
			t.Errorf("%s: %d deltas", api, s.Deltas())
		}
		t.Logf("%-16s %5d deltas, %7d bytes, median event %d bytes, %.0f%% of deltas need escaping",
			api, s.Deltas(), len(s.Body()), sizes[len(sizes)/2], 100*float64(escaped)/float64(len(all)))
	}
}

func TestBigShape(t *testing.T) {
	c := Big()
	n, special := 0, 0
	for _, m := range c.Messages {
		if m.Result != nil {
			n += len(m.Result.Text)
			special += strings.Count(m.Result.Text, "<") + strings.Count(m.Result.Text, ">") + strings.Count(m.Result.Text, "&")
		}
	}
	if n < 1_500_000 {
		t.Fatalf("tool results are %d bytes", n)
	}
	if FileBody(0) == FileBody(1) {
		t.Fatal("tool results repeat")
	}
	t.Logf("tool results %d bytes, %.2f%% <>&", n, 100*float64(special)/float64(n))
}
