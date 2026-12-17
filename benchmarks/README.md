# fantasy comparison benchmarks

A separate module (so SDK dependencies never reach the core) that runs the
same inputs through fantasy v2, fantasy v1, openai-go and anthropic-sdk-go
and writes [RESULTS.md](RESULTS.md). Everything talks to local `httptest`
servers or a capturing RoundTripper; no real API is called.

Rerun: `cd benchmarks && go run ./cmd/report` (about 5 minutes; flags `-count`, `-benchtime`, `-steps`, `-sessions`, `-out`). Run it on an idle machine; the report warns when the load average is above 10.

- `fixture/`: the shared conversation (40 tool turns, 20 tools, ~1.8 MB) and stream bodies (5,000 deltas: reasoning, text, two tool calls).
- `libs/`: one small adapter per library: convert the conversation to its types, stream, assemble the result.
- `bench/`: the workloads (encode, parse, time to first event) and the request/result checks.
- `cmd/session/`: a 30-step agent loop, run in its own process per library for memory numbers.
- `cmd/tiny/*/`: one streaming call per library, for binary size and dependency counts.
