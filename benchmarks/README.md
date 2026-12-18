# fantasy comparison benchmarks

A separate module (so SDK dependencies never reach the core) that runs the
same inputs through fantasy v2, fantasy v1, the official provider SDKs
(openai-go, anthropic-sdk-go, google.golang.org/genai, aws-sdk-go-v2
bedrockruntime) and a net/http floor, per wire API, and writes a results
file. Everything talks to local `httptest` servers or a capturing
RoundTripper; no real API is called.

Publishable numbers: follow [RUN.md](RUN.md). [RESULTS.md](RESULTS.md) is
stale until such a run replaces it. Quick check that everything works:
`go test ./... && go test -run '^$' -bench . -benchtime 100x ./bench`.

- `../internal/benchfixture`: the shared inputs (a 40-turn coding-agent conversation built from real Go source, 20 tools, streams tiled from recorded provider events), also used by the main module's per-package benchmarks.
- `libs/`: one adapter package per library and wire API (convert the conversation to its types, stream, assemble the result); `libs/all` lists them. Benchmark names are `api=<api>/role=<v2|v1|sdk|floor>`.
- `bench/`: the workloads (encode, parse, time to first event, SigV4) and the checks that every library sends the same request and assembles the same stream (`TestRequests`, `TestStreams`).
- `cmd/session/<api>-<role>`: a 30-step agent session, one binary per library, for memory numbers; `agent-v1`/`agent-v2` run each library's own agent loop.
- `cmd/tiny/`: minimal programs (one streaming call per library, small agents) for binary size and dependency counts; `nethttp` is the baseline.
- `cmd/report`: verifies, summarizes benchmark output, runs sessions and size builds, and writes the report.
