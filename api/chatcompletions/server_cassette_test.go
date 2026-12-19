package chatcompletions

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/cassette"
)

// Pinned losses in the neutral request/client representation. Every entry
// explains why OpenAI-shaped history cannot be represented without changing
// the frozen fantasy or chatcompletions API. Adding a difference, or making
// one disappear without fixing its cause, fails TestServerRequestCassettes.
const (
	lossCache     = "fantasy.Message and ToolCall have Extra neither; adapter hooks, not the neutral request, replay message cache_control"
	lossDetails   = "reasoning_details needs its OpenRouter/Vercel adapter; plain NewRequest cannot replay provider format/index metadata"
	lossPlainText = "reasoning from reasoning_details is deliberately emitted as plain reasoning_content without an adapter"
	lossAlias     = "the Anthropic reasoning alias has no wire field in plain NewRequest; reasoning_content is emitted instead"
)

var serverRequestLosses = map[string]string{
	".cache_control:":     lossCache,
	".reasoning_details:": lossDetails,
	".reasoning_content:": lossPlainText,
	".reasoning:":         lossAlias,
}

func serverRequestLoss(diff string) string {
	for pattern, reason := range serverRequestLosses {
		if strings.Contains(diff, pattern) {
			return reason
		}
	}
	return ""
}

func TestServerRequestCassettes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var total int
	losses := map[string]int{}
	unknown := map[string]int{}
	for _, file := range files {
		interactions, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		for i := range interactions {
			in := &interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) {
				continue
			}
			total++
			req, err := DecodeRequest([]byte(in.Request.Body))
			if err != nil {
				t.Errorf("%s interaction %d: DecodeRequest: %v", file, i, err)
				continue
			}
			wire, err := NewRequest(req, nil)
			if err != nil {
				t.Errorf("%s interaction %d: NewRequest: %v", file, i, err)
				continue
			}
			got, err := appendRequest(nil, wire)
			if err != nil {
				t.Errorf("%s interaction %d: encode: %v", file, i, err)
				continue
			}
			for _, diff := range cassette.BodyDiff(got, []byte(in.Request.Body)) {
				if why := serverRequestLoss(diff); why != "" {
					losses[why]++
				} else {
					unknown[file+" interaction "+fmt.Sprint(i)+": "+diff]++
				}
			}
		}
	}
	if total != 411 {
		t.Fatalf("got %d chat-completions requests, want 411", total)
	}
	for _, diff := range slices.Sorted(maps.Keys(unknown)) {
		t.Errorf("unpinned request difference: %s", diff)
	}
	if !maps.Equal(losses, expectedServerRequestLossCounts) {
		t.Errorf("pinned losses changed:\n got %v\nwant %v", losses, expectedServerRequestLossCounts)
	}
	t.Logf("decoded and re-encoded %d recorded requests", total)
}

// Filled with exact counts as well as reasons; see serverRequestLosses.
var expectedServerRequestLossCounts = map[string]int{
	lossCache:     48,
	lossDetails:   30,
	lossPlainText: 19,
	lossAlias:     6,
}

func TestServerResponseCassettes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var streamed, plain int
	for _, file := range files {
		interactions, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		for i := range interactions {
			in := &interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) || in.Response.Code < 200 || in.Response.Code >= 300 {
				continue
			}
			req, err := DecodeRequest([]byte(in.Request.Body))
			if err != nil {
				t.Fatalf("%s interaction %d: %v", file, i, err)
			}
			name := fmt.Sprintf("%s interaction %d", file, i)
			t.Run(name, func(t *testing.T) {
				events := serverEvents(t, in.ResponseBody(), in.IsStream(), req.Model)
				want := collectServerEvents(t, events)
				if in.IsStream() {
					streamed++
					_, again := serverReencode(t, events, true)
					checkServerResponses(t, want, collectServerEvents(t, again))
					return
				}
				plain++
				encoded, err := EncodeResponse(want)
				if err != nil {
					t.Fatal(err)
				}
				got := collectServerEvents(t, serverEvents(t, encoded, false, req.Model))
				checkServerResponses(t, want, got)
			})
		}
	}
	if streamed != 255 || plain != 144 {
		t.Fatalf("got %d streamed and %d plain responses, want 255 and 144", streamed, plain)
	}
	t.Logf("re-encoded %d streamed and %d plain recorded responses", streamed, plain)
}
