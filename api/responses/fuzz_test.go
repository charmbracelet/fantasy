package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/sse"
)

func cassetteBodies(f *testing.F, stream bool) {
	var files []string
	for _, pat := range []string{"TestOpenAIResponses*/*/*.json", "TestAzureResponses*/*/*.json", "TestOpenAIWebSearch/*.json", "v2/bedrock-responses*/*.json"} {
		m, _ := filepath.Glob(filepath.Join("../../testdata/cassettes", pat))
		files = append(files, m...)
	}
	for _, p := range files {
		is, _ := cassette.Load(p)
		for i := range is {
			if is[i].IsStream() == stream && is[i].Response.Code == 200 {
				f.Add(is[i].ResponseBody())
			}
		}
	}
}

// FuzzStream checks the stream contract on arbitrary input: an error ends
// the stream, every PartStart has a PartEnd before Finish, indexes are
// dense, Finish is last, and tool call input is valid JSON.
func FuzzStream(f *testing.F) {
	cassetteBodies(f, true)
	f.Add([]byte(sseBody(evCreated, `{"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","call_id":"c","name":"n"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":3,"delta":"{"}`, `{"type":"response.incomplete","response":{"status":"incomplete"}}`)))
	f.Add([]byte(sseBody(`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","summary":[{"type":"summary_text","text":"x"}]}}`, evCompleted)))
	f.Fuzz(func(t *testing.T, body []byte) {
		s := &stream{model: "m"}
		var evs []fantasy.Event
		var err error
		s.run(sse.NewReader(bytes.NewReader(body)), func(e fantasy.Event, e2 error) bool {
			if err != nil {
				t.Fatal("yield after error")
			}
			if e2 != nil {
				err = e2
				return false
			}
			evs = append(evs, e)
			return true
		})
		if err != nil {
			if _, ok := err.(*fantasy.Error); !ok {
				t.Fatalf("untyped error %T %v", err, err)
			}
		}
		open := map[int]fantasy.PartKind{}
		next, started, finished := 0, false, false
		for _, e := range evs {
			if finished {
				t.Fatal("event after finish")
			}
			if e.Kind == fantasy.EventKeepalive {
				continue
			}
			if !started {
				if e.Kind != fantasy.EventStart {
					t.Fatalf("first event %v", e.Kind)
				}
				started = true
			}
			switch e.Kind {
			case fantasy.EventPartStart:
				if e.Index != next {
					t.Fatalf("index %d, want %d", e.Index, next)
				}
				next++
				open[e.Index] = e.Part.Kind
			case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
				if _, ok := open[e.Index]; !ok {
					t.Fatalf("delta for closed part %d", e.Index)
				}
			case fantasy.EventPartEnd:
				if k, ok := open[e.Index]; !ok || k != e.Part.Kind {
					t.Fatalf("end for part %d not open as %v", e.Index, e.Part.Kind)
				}
				if tc := e.Part.ToolCall; tc != nil && !tc.Input.IsValid() {
					t.Fatalf("tool input %q", tc.Input)
				}
				delete(open, e.Index)
			case fantasy.EventFinish:
				finished = true
				if len(open) > 0 {
					t.Fatalf("finish with open parts %v", open)
				}
			}
		}
		if finished == (err != nil) {
			t.Fatalf("finished=%v err=%v", finished, err)
		}
	})
}

// Reflective twins of the decoded shapes: encoding/json/v2 is the oracle
// for the hand-written decoders.
type (
	refPart struct {
		Type     string `json:"type"`
		Text     string `json:"text,omitzero"`
		Refusal  string `json:"refusal,omitzero"`
		ImageURL string `json:"image_url,omitzero"`
		Detail   string `json:"detail,omitzero"`
		FileID   string `json:"file_id,omitzero"`
		FileData string `json:"file_data,omitzero"`
		FileURL  string `json:"file_url,omitzero"`
		Filename string `json:"filename,omitzero"`
		// Annotations is where the hand decoder keeps a part's annotations.
		Annotations jsontext.Value            `json:"annotations,omitzero"`
		Extra       map[string]jsontext.Value `json:",embed"`
	}
	refItem struct {
		Type             string                    `json:"type,omitzero"`
		ID               string                    `json:"id,omitzero"`
		Role             string                    `json:"role,omitzero"`
		Content          jsontext.Value            `json:"content,omitzero"`
		Status           string                    `json:"status,omitzero"`
		CallID           string                    `json:"call_id,omitzero"`
		Name             string                    `json:"name,omitzero"`
		Arguments        string                    `json:"arguments,omitzero"`
		Output           jsontext.Value            `json:"output,omitzero"`
		Summary          []refPart                 `json:"summary,omitzero"`
		EncryptedContent string                    `json:"encrypted_content,omitzero"`
		Extra            map[string]jsontext.Value `json:",embed"`
	}
	refEvent struct {
		Type         string         `json:"type"`
		OutputIndex  int            `json:"output_index"`
		ContentIndex int            `json:"content_index"`
		SummaryIndex int            `json:"summary_index"`
		Delta        string         `json:"delta"`
		Item         jsontext.Value `json:"item"`
		// Annotation is output_text.annotation.added's, as sent.
		Annotation      jsontext.Value `json:"annotation"`
		AnnotationIndex int            `json:"annotation_index"`
		Response        struct {
			ID                string            `json:"id"`
			Model             string            `json:"model"`
			Status            string            `json:"status"`
			Usage             Usage             `json:"usage"`
			Error             ErrorBody         `json:"error"`
			IncompleteDetails IncompleteDetails `json:"incomplete_details"`
			ServiceTier       string            `json:"service_tier"`
		} `json:"response"`
		Error   ErrorBody `json:"error"`
		Code    string    `json:"code"`
		Message string    `json:"message"`
		Param   string    `json:"param"`
	}
)

// contentRef normalizes a content value the way Content holds it; ok is
// false for values Content rejects.
func contentRef(v jsontext.Value) (any, bool) {
	switch v.Kind() {
	case 0, 'n':
		return nil, true
	case '"':
		var s string
		return s, json.Unmarshal(v, &s) == nil
	case '[':
		var ps []refPart
		return ps, json.Unmarshal(v, &ps) == nil
	}
	return nil, false
}

func contentGot(c Content) any {
	if c.Parts != nil {
		ps := []refPart{}
		for _, p := range c.Parts {
			ps = append(ps, refPart(p))
		}
		return ps
	}
	if c.Text != "" {
		return c.Text
	}
	return nil
}

func canonAny(v any) string {
	b, _ := json.Marshal(v, json.Deterministic(true))
	return string(b)
}

// itemRef decodes v with the oracle; full keeps unknown members.
func itemRef(v jsontext.Value, full bool) (map[string]any, bool) {
	if v.Kind() == 'n' || len(v) == 0 {
		return map[string]any{}, true
	}
	var r refItem
	if json.Unmarshal(v, &r) != nil {
		return nil, false
	}
	if opaque(r.Type) {
		return map[string]any{"type": r.Type, "raw": canonRaw(v)}, true
	}
	c, ok1 := contentRef(r.Content)
	o, ok2 := contentRef(r.Output)
	if !ok1 || !ok2 {
		return nil, false
	}
	if !full {
		r.Extra = nil
		for i := range r.Summary {
			r.Summary[i].Extra = nil
		}
		if ps, ok := c.([]refPart); ok {
			for i := range ps {
				ps[i].Extra = nil
			}
		}
		if ps, ok := o.([]refPart); ok {
			for i := range ps {
				ps[i].Extra = nil
			}
		}
	}
	return prune(map[string]any{"type": r.Type, "id": r.ID, "role": r.Role, "status": r.Status, "call_id": r.CallID, "name": r.Name,
		"arguments": r.Arguments, "summary": r.Summary, "enc": r.EncryptedContent, "content": c, "output": o, "extra": r.Extra}), true
}

func itemGot(it *Item) map[string]any {
	if it.Raw != nil {
		return map[string]any{"type": it.Type, "raw": canonRaw(it.Raw)}
	}
	var sum []refPart
	if it.Summary != nil {
		sum = []refPart{}
		for _, p := range it.Summary {
			sum = append(sum, refPart(p))
		}
	}
	return prune(map[string]any{"type": it.Type, "id": it.ID, "role": it.Role, "status": it.Status, "call_id": it.CallID, "name": it.Name,
		"arguments": it.Arguments, "summary": sum, "enc": it.EncryptedContent, "content": contentGot(it.Content), "output": contentGot(it.Output), "extra": it.Extra})
}

// prune drops zero members, so nil and empty compare equal.
func prune(m map[string]any) map[string]any {
	for k, v := range m {
		switch canonAny(v) {
		case `""`, "null", "[]", "{}":
			delete(m, k)
		}
	}
	return m
}

func canonRaw(v jsontext.Value) string {
	var x any
	_ = json.Unmarshal(v, &x)
	return canonAny(x)
}

func eventSeeds(f *testing.F) {
	cassetteBodies(f, true)
	for _, s := range []string{evCreated, evCompleted,
		`{"type":"error","code":429,"message":"m","param":"p"}`,
		`{"type":"error","error":{"type":"t","code":"c","message":"m"}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"h\u00e9\n","logprobs":[{"token":"x"}]}`,
		`{"type":"response.output_item.done","item":{"type":"message","content":"s","x":null}}`,
		`{"type":"response.output_item.added","item":null}`,
		`{"type":"response.output_text.annotation.added","output_index":1,"content_index":0,"annotation_index":0,"item_id":"msg_1","annotation":{"type":"url_citation","end_index":333,"start_index":239,"title":"東京都の統計","url":"https://www.toukei.metro.tokyo.lg.jp/index.htm?utm_source=openai"}}`,
		`{"type":"response.output_text.annotation.added","annotation":{"type":"file_citation","file_id":"file-abc123","filename":"report.pdf","index":3,"start_index":10,"end_index":20},"output_index":0}`,
		`{"annotation":null,"type":"response.output_text.annotation.added","annotation_index":0,"output_index":0}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":"t","annotations":[{"type":"url_citation","start_index":0,"end_index":1,"url":"https://example.com","title":"T"}]},{"type":"output_text","text":"u","annotations":null},{"type":"output_text","text":"v","annotations":[]}]}}`,
		`{"type":"response.content_part.done","output_index":0,"content_index":0,"part":{"type":"output_text","text":"t","annotations":[{"type":"container_file_citation","container_id":"c","file_id":"f","start_index":0,"end_index":5}]}}`,
	} {
		f.Add([]byte(s))
	}
}

// FuzzStreamEvent compares the stream decoder with reflective decoding.
// decode tries fast.go's scanner first, so this holds the scanner to
// encoding/json too, wherever it accepts; FuzzFastEvent holds it to the
// jsontext path on every input.
func FuzzStreamEvent(f *testing.F) {
	// Seed with the individual payloads of the recorded streams.
	files, _ := filepath.Glob("../../testdata/cassettes/TestOpenAIResponses*/*/*streaming.json")
	for _, p := range files {
		is, _ := cassette.Load(p)
		for i := range is {
			for chunk := range strings.SplitSeq(string(is[i].ResponseBody()), "\n\n") {
				if _, d, ok := strings.Cut(chunk, "data: "); ok {
					f.Add([]byte(d))
				}
			}
		}
	}
	eventSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref refEvent
		if json.Unmarshal(data, &ref) != nil {
			return // the hand decoder is more lenient (duplicates, numeric codes, bare errors)
		}
		var dec eventDecoder
		var got StreamEvent
		if ref.Type != "" && !knownEvent(ref.Type) {
			// The hand decoder skips what follows an unhandled type, so only
			// the type is comparable (members before it are still read).
			if err := dec.decode(data, &got); err != nil || got.Type != ref.Type {
				t.Fatalf("unhandled type: %v, type %q, want %q\n%s", err, got.Type, ref.Type, data)
			}
			return
		}
		wantItem, ok := itemRef(ref.Item, false)
		if !ok {
			return
		}
		if err := dec.decode(data, &got); err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		g := refEvent{Type: got.Type, OutputIndex: got.OutputIndex, ContentIndex: got.ContentIndex, SummaryIndex: got.SummaryIndex, Delta: got.Delta,
			Annotation: got.Annotation, AnnotationIndex: got.AnnotationIndex}
		r := got.Response
		g.Response.ID, g.Response.Model, g.Response.Status, g.Response.Usage = r.ID, r.Model, r.Status, r.Usage
		g.Response.Error, g.Response.IncompleteDetails, g.Response.ServiceTier = r.Error, r.IncompleteDetails, r.ServiceTier
		// Error fields arrive flat or nested; last one wins per field, which
		// reflection cannot express, so compare when only one form is used.
		flat := ref.Code != "" || ref.Message != "" || ref.Param != ""
		if !flat {
			g.Error = got.Error
		} else if ref.Error == (ErrorBody{}) {
			g.Code, g.Message, g.Param = got.Error.Code, got.Error.Message, got.Error.Param
		} else {
			ref.Code, ref.Message, ref.Param, ref.Error = "", "", "", ErrorBody{}
		}
		ref.Item = nil
		if !reflect.DeepEqual(g, ref) {
			t.Fatalf("mismatch on %s\nhand %+v\nref  %+v", data, g, ref)
		}
		if a, b := canonAny(itemGot(&got.Item)), canonAny(wantItem); a != b {
			t.Fatalf("item mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
	})
}

// FuzzResponse compares whole-reply decoding with reflective decoding.
func FuzzResponse(f *testing.F) {
	cassetteBodies(f, false)
	f.Add([]byte(`{"id":"r","output":[null,{"type":"reasoning","summary":null,"content":[{"type":"reasoning_text","text":"t","q":1}]},{"type":"web_search_call","id":"w","action":{}}],"usage":null,"extra":{"a":[1]}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref struct {
			ID                string                    `json:"id"`
			Object            string                    `json:"object,omitzero"`
			Model             string                    `json:"model"`
			Status            string                    `json:"status,omitzero"`
			Output            []jsontext.Value          `json:"output"`
			Usage             Usage                     `json:"usage,omitzero"`
			Error             ErrorBody                 `json:"error,omitzero"`
			IncompleteDetails IncompleteDetails         `json:"incomplete_details,omitzero"`
			ServiceTier       string                    `json:"service_tier,omitzero"`
			Extra             map[string]jsontext.Value `json:",embed"`
		}
		if json.Unmarshal(data, &ref) != nil {
			return
		}
		var wantItems []map[string]any
		if ref.Output != nil {
			wantItems = []map[string]any{}
		}
		for _, v := range ref.Output {
			m, ok := itemRef(v, true)
			if !ok {
				return
			}
			wantItems = append(wantItems, m)
		}
		var got Response
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		var gotItems []map[string]any
		if got.Output != nil {
			gotItems = []map[string]any{}
		}
		for i := range got.Output {
			gotItems = append(gotItems, itemGot(&got.Output[i]))
		}
		if a, b := canonAny(gotItems), canonAny(wantItems); a != b {
			t.Fatalf("output mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
		ref.Output, got.Output = nil, nil
		gref := ref
		gref.ID, gref.Object, gref.Model, gref.Status, gref.Usage = got.ID, got.Object, got.Model, got.Status, got.Usage
		gref.Error, gref.IncompleteDetails, gref.ServiceTier, gref.Extra = got.Error, got.IncompleteDetails, got.ServiceTier, got.Extra
		if a, b := canonAny(gref), canonAny(ref); a != b {
			t.Fatalf("mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
	})
}
