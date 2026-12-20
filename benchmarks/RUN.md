# Quiet-machine run plan

How to produce publishable numbers: the per-package benchmarks of the main
module, the cross-library comparison (`bench/`), the session memory runs
(`cmd/session/`) and the binary sizes (`cmd/tiny/`). Everything below is
meant to be pasted into **bash** (not zsh: the loops rely on word
splitting) from the repository root. It takes about 75 minutes.

Read "What this measures" below before quoting anything: it says what
the workloads cover and what they leave out. A run is publishable only if
it meets every acceptance criterion at the end of this file. Never mix rounds from different runs, drop rounds, or
rerun single benchmarks into an existing data set: if a criterion fails,
find the noise source and start over.

## 0. One-time setup

```bash
go install golang.org/x/perf/cmd/benchstat@latest
export PATH="$(go env GOPATH)/bin:$PATH"
benchstat -h 2>&1 | head -1   # must print usage, not "command not found"
```

## 1. Prepare the machine

- AC power, never battery. Low Power Mode off.
  - darwin: `pmset -g batt | head -1` must say `'AC Power'`. `pmset -g | grep -E 'lowpowermode|powermode'` must not show low power: newer macOS prints only `powermode` (0 automatic, 1 low power, 2 high power; must not be 1, and 2 is preferred), older releases print `lowpowermode` (must be 0). `pmset -g therm` must report no thermal or performance warning. The report records all three (`hostinfo.Env`).
  - linux laptops: `cat /sys/class/power_supply/A*/online` must print `1` (desktops have no such file).
- Quit everything that is not needed: browsers, editors, chat, Docker/VMs, Spotlight indexing or `updatedb`, backups, other `go` builds. No other benchmark or agent may run during the measurement.
- Let a laptop cool down for a few minutes after heavy work.
- Keep the machine awake: on darwin, prefix the step 4 and 5 commands with `caffeinate -i`, or run `caffeinate -i -w $$ &` in the shell first.

Then check correctness before measuring anything:

```bash
go vet ./... && go test ./...
(cd benchmarks && go vet ./... && go test ./...)   # TestStreams and TestRequests: same inputs, same outputs
```

`TestRequests` fails if any library's request differs from fantasy v2's
outside its commented allowlist of library defaults
(`benchmarks/bench/requests.go`) or its body size is more than ±2% off;
`TestStreams` fails if any library assembles a different result from the
same stream. Do not measure until both pass.

## 2. Environment

```bash
export GOMAXPROCS=4          # every benchmark, session and report process inherits it
export GOFLAGS=              # no stray -race or -tags
OUT=/tmp/fantasy-bench-$(date -u +%Y%m%d-%H%M%S)
mkdir -p "$OUT/bin"

load1() {  # 1-minute load average
  if [ -r /proc/loadavg ]; then cut -d' ' -f1 /proc/loadavg
  else sysctl -n vm.loadavg | tr -d '{}' | awk '{print $1}'; fi
}
```

## 3. Build every benchmark binary up front

Compiling between rounds would disturb the measurement, so all test
binaries are built first. The names encode the package directory.

```bash
PKGS="./adapters/bedrock ./agent ./api/chatcompletions ./api/converse ./api/generatecontent ./api/messages ./api/responses ./internal/gateway ./jsonrepair ./schema ./sse ./transport"
for p in $PKGS; do
  go test -c -o "$OUT/bin/$(echo "${p#./}" | tr / _).test" "$p" || exit 1
done
(cd transport/brotli && go test -c -o "$OUT/bin/transport_brotli.test" .) || exit 1   # root module, in its own directory
(cd benchmarks && go test -c -o "$OUT/bin/comparison.test" ./bench) || exit 1        # separate module
ls "$OUT/bin" | wc -l   # 14
```

## 4. Wait for a quiet machine, then run 10 interleaved rounds

The start gate is load < 1.5. Each round runs every binary once
(`-test.count 1`), in an order rotated by one position per round, so no
package always runs first or last. The comparison binary also gets
`-seed <round>`, which shuffles the library order inside each benchmark.
Per-package and comparison benchmarks are interleaved in the same rounds.

```bash
MAXLOAD=${MAXLOAD:-1.5}   # raise only if the idle floor is higher; recorded below
until awk -v l="$(load1)" -v m="$MAXLOAD" 'BEGIN{exit !(l < m)}'; do echo "load $(load1), waiting"; sleep 30; done
echo "start $(date -u +%FT%TZ) load $(load1) gate $MAXLOAD" | tee "$OUT/load.log"
bg() {  # non-benchmark processes above 25% of a core
  ps -Ao pcpu=,comm= | awk '$1 > 25 && $2 !~ /\.test$|caffeinate/ {print}' | sed "s/^/round $1: /" >> "$OUT/background.log"
}

for r in $(seq 1 10); do
  for t in $(ls "$OUT/bin" | awk -v r="$r" '{a[NR]=$0} END{for(i=0;i<NR;i++) print a[(i+r)%NR+1]}'); do
    name=${t%.test}
    if [ "$name" = comparison ]; then
      (cd benchmarks/bench && "$OUT/bin/$t" -test.run '^$' -test.bench . -test.benchmem -test.count 1 -seed "$r") >> "$OUT/comparison.txt" || exit 1
    else
      (cd "$(echo "$name" | tr _ /)" && "$OUT/bin/$t" -test.run '^$' -test.bench . -test.benchmem -test.count 1) >> "$OUT/packages.txt" || exit 1
    fi
  done
  bg "$r"
  echo "round $r $(date -u +%FT%TZ) load $(load1)" | tee -a "$OUT/load.log"
done
echo "end $(date -u +%FT%TZ) load $(load1)" | tee -a "$OUT/load.log"
```

Benchmark names are `api=<api>/role=<v2|v1|sdk|floor>` in the comparison
(e.g. `BenchmarkParse/api=messages/role=sdk-4`); the `-4` suffix confirms
GOMAXPROCS=4.

## 5. Summarize, run sessions and sizes, write the report

```bash
benchstat "$OUT/packages.txt" > "$OUT/packages.stat"
benchstat -col '/role@(v2 v1 sdk floor)' "$OUT/comparison.txt" > "$OUT/comparison.stat"
cat "$OUT/packages.stat" "$OUT/comparison.stat" > "$OUT/all.stat"

until awk -v l="$(load1)" -v m="$MAXLOAD" 'BEGIN{exit !(l < m + 1)}'; do sleep 30; done   # let the rounds' load settle
cd benchmarks
go run ./cmd/report -maxload "$(awk -v m="$MAXLOAD" 'BEGIN{print m + 1}')" -bench "$OUT/comparison.txt" -benchstat "$OUT/all.stat" \
  -sessions 20 -steps 30 -out "$OUT/RESULTS.md"
cd ..
echo "after report $(date -u +%FT%TZ) load $(load1)" | tee -a "$OUT/load.log"
```

The report:

- re-verifies that every library sends the same request (same allowlist and ±2% size tolerance as `TestRequests`) and assembles the same stream (`## Same inputs, same outputs`); on any failure it still writes the file, marks it NOT PUBLISHABLE and exits 1;
- summarizes the 10 rounds (medians with 95% CIs, ratios against fantasy v2) and includes the benchstat output verbatim;
- runs 20 processes per session binary (`cmd/session/<api>-<role>`, plus `agent-v1`/`agent-v2`), interleaved in a shuffled order per round;
- builds every `cmd/tiny` program for darwin/arm64, linux/amd64 and linux/arm64 (`CGO_ENABLED=0 -trimpath -ldflags='-s -w'`), runs a host build once, and counts dependencies;
- records the source revision, Go version, CPU, GOMAXPROCS, the power source, `pmset` power mode and `pmset -g therm` output, and the load at its start and end. It refuses to start above load 2 (do not pass `-force` for a publishable run) and marks itself NOT PUBLISHABLE if the load was above 2 at either end.

## 6. Acceptance criteria

All must hold; otherwise the run is not publishable.

1. The machine was idle when measuring started: the `start` line in `$OUT/load.log` is below the gate (1.5 by default; `MAXLOAD` raises it on a machine whose idle floor is higher, and the value used is recorded), the report's own idle check passed (no NOT PUBLISHABLE banner), and no other heavy process ran (`$OUT/background.log`, sampled every round, shows no non-benchmark process above 25% of a core). The `round`, `end` and `after report` load lines are recorded but not gated: the benchmarks' own threads, the session processes and the size builds raise the load average by design, so a load ceiling there would fail every run. Noise from outside shows up in criterion 2 instead, which is the real gate.
2. Every benchstat cell is within ±3%, except the B/op and allocs/op
   tables: sec/op, B/s, and every custom metric (sec/delta, sec/event,
   µs-to-first, peak-heap-B, body-bytes, wire-B):

   ```bash
   for f in "$OUT/packages.stat" "$OUT/comparison.stat"; do
     # every table but B/op and allocs/op (unit header lines are the ones with │); ± ∞ counts as a failure
     awk '/│/{t = !/B\/op|allocs\/op/; next} t' "$f" \
       | grep -oE '± *([0-9.]+%|∞)' | sed 's/∞/999/' | tr -d '±% ' \
       | awk -v f="$f" '$1>3{n++} END{printf "%s: %d gated cells wider than ±3%%\n", f, n+0; exit n>0}'
   done
   ```

   Both lines must report 0. The gate covers 111 per-package cells (53
   sec/op, of which 12 are transport/brotli; 26 B/s; 17 sec/delta; 1
   sec/event; 8 body-bytes; 6 wire-B) and 322 comparison cells (172 sec/op,
   44 each of sec/delta, µs-to-first and body-bytes, 16 peak-heap-B, 2
   B/s); if the counts differ, a benchmark was added or lost. peak-heap-B
   depends on GC timing and is the cell most likely to fail; a failure
   there still fails the run. Also read the tables: benchstat footnotes
   any benchmark with fewer than 10 samples, which means a round failed.
3. Same inputs, same outputs: `TestRequests` and `TestStreams` passed (section 1) and the report's verification passed (`go run ./cmd/report` exited 0). The report shows no `MISMATCH` and no `error:` cells (`grep -n 'MISMATCH\|error:' "$OUT/RESULTS.md"` prints nothing), every session binary has 20 samples (`n=20`) and every size program `ran` is `true`.
4. Benchmark names end in `-4` (GOMAXPROCS=4) and `$OUT/comparison.txt` contains 10 samples of each of the 172 comparison benchmarks: `grep -c '^Benchmark' "$OUT/comparison.txt"` prints 1720.

## 7. Publish

Copy `$OUT/RESULTS.md` over `benchmarks/RESULTS.md`, and keep the raw data
(`packages.txt`, `comparison.txt`, `*.stat`, `load.log`) next to it so
every number can be recomputed. Quote times only from a run that passed
section 6. Allocation counts (allocs/op) are stable across load; B/op of
pooled buffers and peak-heap-MB depend on GC timing (when sync.Pools are
emptied and objects swept), so quote them from the same run, never mix
runs.

## What this measures

The report prints the same list (`cmd/report/scope.go`).

- **Encode is a read-heavy request shape.** The 1.8 MB conversation is 40 turns of view calls answered with 40 KB windows of real Go source: tool results are about 88% of the encoded request bytes (98% of its raw text), with a 20 KB system prompt and 20 tool schemas. Edit-heavy sessions (many small messages, large tool-call arguments) are not measured.
- **Streams are tiled from a small set of recordings** (internal/benchfixture/recorded.json lists the sources per API), cycled to 5,000 deltas. The Gemini (generatecontent) reasoning pool is two recordings of one delta each, and the Converse reasoning pool is 16 deltas from two recordings, so their reasoning text repeats far more than real output would.
- **ParseTrickle is loopback-bound**: one write and flush per event, so per-event syscalls and scheduling dominate; it shows what parsing adds under a realistic arrival pattern, not parser speed (Parse is that).
- **EncodeGrowing is warm after 40 iterations**: it cycles through 40 prefixes, so after the first pass pooled buffers already fit; it is the steady state of a long-running process, not a cold start.
- **Allocation counts are stable; pooled bytes are not**: B/op of pooling libraries and peak-heap-MB move with GC timing.
- **Not covered by the comparison:** the gateway adapters (openrouter, vercel, hyper, codex; internal/gateway has per-package benchmarks), Vertex and Azure endpoints and their auth, non-streaming Generate calls, compression (per-package only), and a reasoning-heavy agent session (session replies are text plus one tool call, no reasoning).
- **Smaller asymmetries.** openai-go's chat reasoning goes through ExtraFields plus json.Unmarshal; agent-session requests are not diffed; the v2 tiny agent uses raw schemas while v1's generates them by reflection.

## Sanity check (not publishable)

To check that everything builds and runs, without timing value:

```bash
cd benchmarks
go test -run '^$' -bench . -benchtime 100x ./bench
go run ./cmd/report -force -count 1 -benchtime 100x -sessions 1 -out /tmp/bench-sanity.md
```
