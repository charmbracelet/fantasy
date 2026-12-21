package hyper_test

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/hyper"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
)

func client(key string, rt http.RoundTripper) fantasy.Model {
	c := hyper.New(key)
	c.Transport.HTTP = &http.Client{Transport: rt}
	return c
}

// redirect sends recorded requests to the deployment in HYPER_URL, so the
// cassettes keep the production URL and never name another host.
type redirect struct{ to *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host, out.Host = r.to.Scheme, r.to.Host, ""
	return http.DefaultTransport.RoundTrip(out)
}

func upstream(t *testing.T) http.RoundTripper {
	raw := testenv.Lookup("HYPER_URL")
	if !fantasytest.Recording() || raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		t.Fatalf("HYPER_URL is not a URL")
	}
	return redirect{u}
}

// TestConformance replays testdata/cassettes/v2/hyper-*; record with
// go test -tags live -run Conformance ./adapters/hyper. Recording reads
// FANTASY_HYPER_API_KEY, and HYPER_URL to record against another
// deployment.
func TestConformance(t *testing.T) {
	testenv.Live(t)
	up := upstream(t)
	// Checked live, December 2026, on both targets: the requests carry
	// stop and response_format, and Hyper's replies ignore them.
	noMax := "Hyper ignores max_tokens for reasoning models: 8 tokens asked, hundreds returned with finish stop"
	noStop := "Hyper ignores stop: the reply counts on to 10 with finish stop"
	noSchema := "Hyper ignores response_format json_schema: the reply is prose"
	targets := []conformance.Target{
		{
			// Prism routes each request; prism-flash went to qwen3.8-flash.
			Dir: "../../testdata/cassettes/v2/hyper-prism-flash", Model: "prism-flash",
			Reasoning: conformance.ReasoningText, MinTokens: 1024, ReportsCache: true,
			Skip: map[string]string{"max_tokens": noMax, "max_tokens_tool": noMax},
		},
		{
			Dir: "../../testdata/cassettes/v2/hyper-qwen3-next-80b", Model: "qwen3-next-80b-a3b-instruct",
			Skip: map[string]string{"image": "text-only model",
				"max_tokens_tool": "qwen3-next abbreviates the note to 1..12 and closes the call inside 40 tokens"},
		},
	}
	for _, tg := range targets {
		tg.API = chatcompletions.API
		tg.Key = testenv.LiveKey(t, "FANTASY_HYPER_API_KEY")
		tg.New = client
		tg.CheckRequests = wirecheck.Default
		tg.Upstream = up
		tg.UnknownModel = conformance.UnknownModel{Model: "no-such-model", Kind: fantasy.ErrNotFound} // 404 "model not found: no-such-model"
		tg.Skip["stop_sequences"] = noStop
		tg.Skip["structured_output"] = noSchema
		t.Run(filepath.Base(tg.Dir), func(t *testing.T) {
			if !fantasytest.Recording() {
				t.Parallel()
			}
			conformance.Conformance(t, tg)
		})
	}
}

// TestPrismCassette reads the routing headers from a recorded Prism reply.
func TestPrismCassette(t *testing.T) {
	is, err := cassette.Load("../../testdata/cassettes/v2/hyper-prism-flash/text.json")
	if err != nil {
		t.Skip(err)
	}
	c := hyper.New("k")
	c.Transport.HTTP = &http.Client{Transport: cassette.NewReplayer(is)}
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "prism-flash", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	route, ok := hyper.Prism(r.Info)
	if !ok || route.ModelID == "" || route.ModelName == "" || r.Info.Model != "prism-flash" {
		t.Errorf("route %+v ok %v, served %q", route, ok, r.Info.Model)
	}
}

// TestNoKeyInCassettes checks recordings for the Hyper key itself and for
// the host in HYPER_URL, without printing either.
func TestNoKeyInCassettes(t *testing.T) {
	var needles [][]byte
	for _, name := range []string{"FANTASY_HYPER_API_KEY", "HYPER_URL"} {
		if v := testenv.Lookup(name); v != "" {
			if u, err := url.Parse(v); name == "HYPER_URL" && err == nil && u.Host != "" {
				v = u.Host
			}
			needles = append(needles, []byte(v))
		}
	}
	if len(needles) == 0 {
		t.Skip("FANTASY_HYPER_API_KEY and HYPER_URL not set")
	}
	err := filepath.WalkDir("../../testdata/cassettes/v2", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, n := range needles {
			if bytes.Contains(b, n) {
				t.Errorf("%s contains secret %d", path, i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
