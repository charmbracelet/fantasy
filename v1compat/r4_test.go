package v1compat

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	v1 "charm.land/fantasy"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// TestResponseExtraMerges: the Extra of EventFinish is laid over that of
// EventStart for Stream as for Generate, and the model's maps stay as they
// were.
func TestResponseExtraMerges(t *testing.T) {
	raw := func(kv ...string) map[string]jsontext.Value {
		if kv == nil {
			return nil
		}
		m := map[string]jsontext.Value{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = jsontext.Value(kv[i+1])
		}
		return m
	}
	for name, tc := range map[string]struct{ start, finish, want []string }{
		"both":        {[]string{"a", "1", "b", "1"}, []string{"b", "2", "c", "3"}, []string{"a", "1", "b", "2", "c", "3"}},
		"start only":  {[]string{"a", "1"}, nil, []string{"a", "1"}},
		"finish only": {nil, []string{"c", "3"}, []string{"c", "3"}},
	} {
		t.Run(name, func(t *testing.T) {
			start, finish := raw(tc.start...), raw(tc.finish...)
			var got []map[string]jsontext.Value
			lm := LanguageModel(seq(
				v2.Event{Kind: v2.EventStart, Info: &v2.ResponseInfo{Extra: start}},
				v2.Event{Kind: v2.EventFinish, Info: &v2.ResponseInfo{Extra: finish}},
			), WithMetadata(func(i v2.ResponseInfo, _ v2.Usage) { got = append(got, i.Extra) }))
			if _, err := lm.Generate(t.Context(), v1.Call{}); err != nil {
				t.Fatal(err)
			}
			drain(t, lm, v1.Call{})
			if len(got) != 2 {
				t.Fatalf("%d hook calls", len(got))
			}
			for i, extra := range got {
				if !reflect.DeepEqual(extra, raw(tc.want...)) {
					t.Errorf("call %d (generate, then stream): %s", i, extra)
				}
				clear(extra) // the hook's map is its own
			}
			if !maps.EqualFunc(start, raw(tc.start...), sameRaw) || !maps.EqualFunc(finish, raw(tc.finish...), sameRaw) {
				t.Errorf("the model's maps changed: %s %s", start, finish)
			}
		})
	}
}

func sameRaw(a, b jsontext.Value) bool { return string(a) == string(b) }

// TestErrorClassifiedThroughWrappers: the *v2.Error that names the failure
// decides the v1 error, not an unclassified one wrapped around it.
func TestErrorClassifiedThroughWrappers(t *testing.T) {
	limit := &v2.Error{Kind: v2.ErrRateLimit, Status: 429, Message: "slow down"}
	wrapped := &v2.Error{Kind: v2.ErrUnknown, Cause: limit}
	loop := &v2.Error{Message: "loop"}
	loop.Cause = loop
	for name, tc := range map[string]struct {
		err    error
		status int
		msg    string
	}{
		"unknown wrapper": {wrapped, 429, "slow down"},
		"behind fmt":      {fmt.Errorf("mw: %w", wrapped), 429, "slow down"},
		"joined, nil":     {errors.Join((*v2.Error)(nil), limit), 429, "slow down"},
		"nil wrapper":     {&v2.Error{Status: 500, Cause: (*v2.Error)(nil), Message: "outer"}, 500, "outer"},
		"all unknown":     {&v2.Error{Status: 418, Message: "outer", Cause: &v2.Error{Status: 500, Message: "inner"}}, 418, "outer"},
		"loop":            {loop, 0, "loop"},
		"outermost known": {&v2.Error{Kind: v2.ErrAuth, Status: 401, Message: "no", Cause: limit}, 401, "no"},
	} {
		t.Run(name, func(t *testing.T) {
			p, ok := mapErr(tc.err, false).(*v1.ProviderError)
			if !ok {
				t.Fatalf("%#v", mapErr(tc.err, false))
			}
			if p.StatusCode != tc.status || p.Message != tc.msg || p.Cause != tc.err {
				t.Errorf("status %d message %q cause %T", p.StatusCode, p.Message, p.Cause)
			}
		})
	}

	_, err := fake(fantasytest.Turn{Err: wrapped}).Generate(t.Context(), v1.Call{})
	if p, ok := errors.AsType[*v1.ProviderError](err); !ok || p.StatusCode != 429 || !p.IsRetryable() || !errors.Is(err, v2.ErrRateLimit) {
		t.Errorf("generate: %#v", err)
	}
	canceled := &v2.Error{Cause: &v2.Error{Kind: v2.ErrCanceled, Cause: context.Canceled}}
	if got := mapErr(canceled, false); got != context.Canceled {
		t.Errorf("canceled: %#v", got)
	}
	var none error = (*v2.Error)(nil)
	if got := mapErr(none, false); got != none {
		t.Errorf("nil *Error: %#v", got)
	}
	if got := mapErr(fmt.Errorf("mw: %w", v2.ErrNoFinish), false); !reflect.DeepEqual(got, v1.NewIncompleteStreamError()) {
		t.Errorf("no finish: %#v", got)
	}
}

// TestRetryAfterWithoutHeader: a wait the v2 error holds without a header
// reaches v1's retry, which reads only headers.
func TestRetryAfterWithoutHeader(t *testing.T) {
	for name, tc := range map[string]struct {
		after       time.Duration
		header      map[string]string
		secs, milli string
	}{
		"rounded up":    {after: 1500 * time.Millisecond, secs: "2"},
		"under 1s":      {after: time.Nanosecond, secs: "1"},
		"whole":         {after: 3 * time.Second, secs: "3"},
		"none":          {},
		"header wins":   {after: 3 * time.Second, header: map[string]string{"Retry-After": "7"}, secs: "7"},
		"ms header":     {after: 3 * time.Second, header: map[string]string{"Retry-After-Ms": "250"}, milli: "250"},
		"other headers": {after: time.Second, header: map[string]string{"X-Request-Id": "r"}, secs: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			fe := &v2.Error{Kind: v2.ErrRateLimit, RetryAfter: tc.after}
			for k, v := range tc.header {
				if fe.Header == nil {
					fe.Header = map[string][]string{}
				}
				fe.Header.Set(k, v)
			}
			h := mapErr(fe, false).(*v1.ProviderError).ResponseHeaders
			if h["retry-after"] != tc.secs || h["Retry-After"] != tc.secs || h["retry-after-ms"] != tc.milli {
				t.Errorf("%v", h)
			}
		})
	}
}

// TestCitationsBecomeSources: annotations with a URL follow their text as v1
// sources; the rest are dropped.
func TestCitationsBecomeSources(t *testing.T) {
	text := v2.TextPart("cited")
	text.Annotations = []v2.Annotation{
		{Type: "url_citation", URL: "https://a.example", Title: "A", Raw: jsontext.Value(`{}`)},
		{Type: "char_location", Title: "a document", Raw: jsontext.Value(`{}`)},
		{Type: "url_citation", URL: "https://a.example", Title: "A", Raw: jsontext.Value(`{}`)},
	}
	turn := fantasytest.Turn{Parts: []v2.Part{text, v2.TextPart("after")}}

	resp, err := fake(turn).Generate(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []v1.ContentType
	var got []v1.SourceContent
	for _, c := range resp.Content {
		kinds = append(kinds, c.GetType())
		if s, ok := v1.AsContentType[v1.SourceContent](c); ok {
			got = append(got, s)
		}
	}
	if want := []v1.ContentType{v1.ContentTypeText, v1.ContentTypeSource, v1.ContentTypeSource, v1.ContentTypeText}; !slices.Equal(kinds, want) {
		t.Fatalf("generate content: %v", kinds)
	}

	var types []v1.StreamPartType
	for _, p := range drain(t, fake(turn), v1.Call{}) {
		if p.Type == v1.StreamPartTypeTextDelta {
			continue
		}
		types = append(types, p.Type)
		if p.Type == v1.StreamPartTypeSource {
			got = append(got, v1.SourceContent{SourceType: p.SourceType, ID: p.ID, URL: p.URL, Title: p.Title})
		}
	}
	if want := []v1.StreamPartType{
		v1.StreamPartTypeTextStart, v1.StreamPartTypeTextEnd, v1.StreamPartTypeSource, v1.StreamPartTypeSource,
		v1.StreamPartTypeTextStart, v1.StreamPartTypeTextEnd, v1.StreamPartTypeFinish,
	}; !slices.Equal(types, want) {
		t.Fatalf("stream parts: %v", types)
	}

	ids := map[string]bool{}
	for _, s := range got {
		if s.SourceType != v1.SourceTypeURL || s.URL != "https://a.example" || s.Title != "A" || s.ID == "" {
			t.Errorf("source %+v", s)
		}
		ids[s.ID] = true
	}
	if len(ids) != 4 {
		t.Errorf("ids are not unique: %v", ids)
	}

	// A consumer may stop on a source.
	s, err := fake(turn).Stream(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	for p := range s {
		if p.Type == v1.StreamPartTypeSource {
			break
		}
	}
}
