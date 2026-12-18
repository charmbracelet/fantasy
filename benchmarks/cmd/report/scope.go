package main

// scope is the report's "What this measures" section: the shape of the
// workloads and what they leave out, so no number is read as broader
// than it is. RUN.md carries the same list.
const scope = `## What this measures

- **Encode is a read-heavy request shape.** The 1.8 MB conversation is 40 turns of view calls answered with 40 KB windows of real Go source: tool results are about 88% of the encoded request bytes (98% of its raw text), with a 20 KB system prompt and 20 tool schemas. Edit-heavy sessions (many small messages, large tool-call arguments) are not measured; per-message overhead weighs more there.
- **Streams are tiled from a small set of recordings.** Deltas, event templates and fragment lengths come from cassettes (internal/benchfixture/recorded.json lists the sources per API), cycled to 5,000 deltas. Pools differ in size: the Gemini (generatecontent) reasoning pool is two recordings of one delta each, and the Converse reasoning pool is 16 deltas from two recordings, so their reasoning text repeats far more than real output would.
- **ParseTrickle is loopback-bound.** It writes and flushes one event at a time over loopback HTTP; per-event syscalls and scheduling dominate, so it shows how little parsing adds under a realistic arrival pattern rather than parser speed (see Parse for that).
- **EncodeGrowing is warm after 40 iterations.** It cycles through the 40 session prefixes; once every size has been seen, pooled buffers are already large enough, so it measures the steady state of a long-running process, not a cold start.
- **Allocation counts are stable; pooled bytes are not.** allocs/op does not depend on load. B/op of libraries that pool buffers (fantasy v2 among them) depends on when the GC empties sync.Pools, and peak-heap-MB counts heap objects not yet swept, so both move with GC timing.
- **Not covered by the comparison:** the gateway adapters (openrouter, vercel, hyper, codex; internal/gateway has per-package benchmarks), Vertex and Azure endpoints and their auth, non-streaming Generate calls, compression (transport/brotli has its own per-package benchmarks), and a reasoning-heavy agent session (session replies are text plus one tool call, no reasoning).
- **Smaller asymmetries.** openai-go has no reasoning field on chat completions, so its reasoning deltas go through ExtraFields plus json.Unmarshal; the agent sessions (v1 and v2 agents) do not diff their requests the way the API sessions do; and the v2 tiny agent passes raw tool schemas while v1's generates them by reflection, which counts toward v1's binary size.

`
