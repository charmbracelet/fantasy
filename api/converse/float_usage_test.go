package converse

import (
	"testing"

	"charm.land/fantasy/v2"
)

func TestStreamFloatUsage(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventMessageStop, `{"stopReason":"end_turn"}`},
		{EventMetadata, `{"usage":{"inputTokens":10.0,"outputTokens":2e0,"totalTokens":12.0,"cacheReadInputTokens":4.0}}`},
	}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	if u := accumulate(evs).Usage; u != (fantasy.Usage{InputTokens: 14, OutputTokens: 2, CacheReadTokens: 4}) {
		t.Fatalf("usage %+v", u)
	}
}

// Converse sends malformed stop reasons without text; the finish carries a
// fixed explanation so a caller can tell them from an unknown reason.
func TestMalformedFinishMessage(t *testing.T) {
	for _, c := range []struct {
		stop string
		want string
	}{
		{StopMalformedToolUse, "the model failed to produce a valid tool call; retry the request"},
		{StopMalformedModelOutput, "the model produced malformed output; retry the request"},
		{StopEndTurn, ""},
		{"something_new", ""},
	} {
		src := &source{evs: []ev{evStart, {EventMessageStop, `{"stopReason":"` + c.stop + `"}`}}}
		evs, err := collect(t, &stream{model: "m"}, src)
		if err != nil {
			t.Fatal(err)
		}
		r := accumulate(evs)
		if r.Info.FinishRaw != c.stop || r.Info.FinishMessage != c.want {
			t.Errorf("%s: raw %q message %q", c.stop, r.Info.FinishRaw, r.Info.FinishMessage)
		}
		if c.want != "" && r.Finish != fantasy.FinishUnknown {
			t.Errorf("%s: finish %v", c.stop, r.Finish)
		}
	}
}
