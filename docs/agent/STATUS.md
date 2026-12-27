---
title: Status
nav_order: 20
---

# STATUS

Current state of the work. Rewrite this at the end of every iteration.
Keep it short — it is read cold at the start of the next one.

**Updated:** 2026-12-26

## Most recent iteration: boot and serve leave the command package

Ticket #80. `internal/cli` is now only the cobra tree. Three packages came
out of it:

- `internal/serve` owns the worker, HTTP intake, result readback and the
  moderator-decorator seam. `serve.Serve` is the entry point.
- `internal/boot` owns the assembly `scan` and `serve` had each written out:
  adapter, label check, decorator, audit log, sinks, fetcher, pipeline.
  `Open` returns a `Stack`; `Close` is the one release path. Adapters are
  blank-imported here.
- `internal/jobspec` owns the per-job override rules both entrances apply.

The ticket asked for `internal/serve` alone. The assembly went one level
lower because `scan` needs it too, and importing the worker to run a
one-shot scan would drag the HTTP listeners and the queue in with it.

`devFakeModerator` is gone: it answered "allow" to everything when no adapter
was registered, which stops being unreachable once boot is importable.

`govulncheck` reported 20 advisories, all of them on `main` too. The same PR
clears them: Go 1.26.12, x/net v0.64.0, otel/trace v1.47.0, grpc v1.83.1.

PR #79 merges without conflicts but needs one follow-up: its
`TestCSVMediaTypeInferenceMatchesIntake` reads `videoExts` out of
`internal/cli/scan.go`, and that table is now in `internal/jobspec`. It can
call `jobspec.MediaTypeFor` instead.

## Previous iteration: the in-process boot seam

Paths below are updated for the move to `internal/serve`.

Ticket 8. The eval harness's capture and replay wrappers sit on the
`moderation.Moderator`, so the eval binary has to run the serve stack
in-process — a separately launched `vismod serve` offers nowhere to install
such a wrapper, and billed vendor calls are then uncountable from outside the
process. `internal/serve` is that one seam in shipped code:
`serve.Serve(ctx, cfg, serve.WithModeratorDecorator(fn))`.

The hook landed unusable at first. `newServer` and the option were both
unexported, so `cmd/vismod-eval` and `internal/eval` — the callers the ticket
exists for — could not reach them, and the whole suite passed while the seam
it pinned was reachable by nobody. `Serve` is now the exported entry point,
`newServer` + `run` behind one call so there is no two-call lifecycle to get
wrong; `newServer`, `server`, `run` and `close` stay unexported. `Serve`
installs NO signal handler — a library call claiming SIGINT would fight the
process that owns it — and the cobra path keeps that job. One behavioral
delta on `vismod serve`: `runServe` installs its handler BEFORE boot rather
than after, so a SIGTERM during a slow boot drains instead of killing the
process mid-wiring. A boot failure is wrapped `boot: %w`, because the harness
must tell a stack that never started (a broken run) from one that started and
failed to drain (a scored one with a reported timeout).

Placement is half the design and each half has a test that fails when it
moves. The hook runs AFTER `validateProviderLabelBoot`, which must keep
reading `ProviderLabels()` off the UNWRAPPED adapter — a boot check that
depends on what a wrapper happens to forward is a check that has silently
stopped checking. It runs BEFORE `observe.InstrumentModerator` and
`buildPipeline`: outside the instrumentation a capture would count the
instrumentation's calls rather than the adapter's, and the pipeline would
analyze through the undecorated moderator.

`applyModeratorDecorator` refuses to boot on every way a caller hook can hand
back something the rest of boot would then use wrongly and silently: a nil
hook, a hook returning nil (including a TYPED nil — `isNilModerator` looks
through the interface, since `wrapped == nil` is false for a nil `*T` and the
worker panicked on the first job it had already accepted), and a hook that
DROPS an optional interface the adapter satisfied. The capability arm is the
one that had to be structural rather than documented: a wrapper forwarding
nothing booted clean, stamped `model_version: "unversioned"` on every envelope
and audit record and computed `ConfigHash` over that string, with nothing
errored and nothing logged. That was proven with a probe test on the branch,
not inferred. `ModelVersion()` and `AnalyzeVideo()` are the two that are
assertable; the check is ONE-DIRECTIONAL, requiring forwarding rather than
invention, so a decorator over an adapter that never declared a capability
still boots and may still add one. `Close()` cannot be guarded this way at
all — it is part of `moderation.Moderator`, so every decorator has it and none
can be asserted for; a decorator that implements it without forwarding leaks
the adapter, and that stays a documented contract.

The hook's type is deliberately generic. `internal/serve` is linked into the
shipped binary, so typing it to a concrete capturing moderator or branching on an
`evalMode` flag would invert the dependency and make eval tooling reachable
from the shipped image. `TestCLIHasNoEvalImports` walks the module's own
import graph out of `internal/cli` and fails on any eval/capture/replay
package in it, transitively; `TestVismodCommandSurfaceUnchanged` pins that the
command tree gains no subcommand and no flag. `vismod serve` has no new flag,
no new config key, and nothing new reaching an envelope, a log, or an audit
record.

Worth knowing about the tests: `external_test.go` is `package serve_test`
deliberately, because an in-package test cannot prove reachability — it sees
unexported identifiers and would have passed against the broken version.
`TestVismodCommandSurfaceUnchanged` now visits the `FlagSet` instead of
regex-scraping rendered `FlagUsages()`; that promotes `pflag` from indirect to
direct in `go.mod` (already in the build via cobra, so one line, no new
module). `internal/cli` coverage rose 88.7% -> 93.9%.

## Where things stand

All milestones M0–M6 are landed. Since M6 the following shipped on
`main`: per-job workflow selection, Hamming-distance frame dedup,
per-job dedup threshold override, rate-limiter fixes (retries take
tokens, 429 backoff floor, F0 headroom), the two-stage frame cap
(`max_extract_frames` budget + post-dedup `max_frames` scan cap), UI and
metrics for frame-extraction volume, and structured job logging.

Latest: google and hive schemas re-verified against current vendor docs
(2026-07-29). Google had no drift. Hive's response envelope was correct,
but five class-map keys named heads that do not exist in Hive's taxonomy;
they were replaced with documented heads and the golden fixture now
exercises the corrected names. That pass also caught the hive REQUEST
encoding posting an undocumented JSON `media_b64` body — now a
multipart/form-data `media` upload via `moderate.NewMultipartRequest`,
with a test that parses the outgoing body.

Then the category taxonomy was audited against all three vendors.
microsoft (4 labels) and google (5) are fully mapped with nothing falling
to OTHER. Hive's head list is far larger and had real gaps, so
SchemaVersion is now 1.1.0 with four additive categories:
`ALCOHOL_TOBACCO` (legal vice split out of DRUGS, which now means illicit
only), `GAMBLING`, `OFFENSIVE_GESTURE`, and the `ANIMATED_SYNTHETIC`
provenance carrier. The hive class map grew from 31 to 63 heads. Three
groups stay deliberately unmapped and are documented as decisions in the
MODEL_LIMITATIONS.md coverage table: negative/absence heads, ordinary
apparel (the swimwear over-flagging trap), and child-related heads
(vismod defines no special category — invariant 7).

Latest: per-provider-label thresholds ("advanced" mode). A new optional
`provider_thresholds` section with modes off / hybrid / override. The
mode is resolved away by `Thresholds.Merge` at config load, so runtime
keeps ONE resolution path (`ResolveFor(cat, label)`, precedence label >
category > default, field by field) used by both the flag pass and the
block check. Overrides apply as written including when looser, which is
how a noisy negative head gets quieted; `ConfigHash` covers them so a
tuning stays attributable. Boot refuses override mode with no labels.

Latest: desk research on self-hosted open-weight classifiers, written up
in `docs/self-hosted-classifiers.md`. Recommendation is
`google/shieldgemma-2-4b-it` first — the only candidate emitting a real
`*float64` natively, so it needs no new `ScoreOrigin` and no rollup
change. Llama Guard 4 has the best taxonomy fit (14 MLCommons hazards)
but is label-only, and the write-up found two rollup defects that a
label-only score would expose: `Confidence` is a copy of `MaxScore` so it
would read 1.0 whenever any head fired, and `TopCategory` would be
decided by adapter emission order among tied 1.0s. Both must be settled
before a label-only adapter, so no TASKS entry is filed for Llama Guard.
PerspectiveVision is disqualified — no obtainable weights.

The write-up also resolves the override-mode disarm risk with a
boot-time completeness check (adapter declares its label set; boot
rejects a declared label with no *key* under
`provider_thresholds.labels`), which cannot live in `config.Load` because
`Load` runs before the adapter exists. SECURITY.md now separates the two
URL classes: media-source URLs deny private ranges, provider-endpoint
URLs expect them. MODEL_LIMITATIONS.md records the proposed `label_only`
origin and the fact that a self-hosted `model_version` is only an
operator claim.

Latest: the `shieldgemma` adapter — the first SELF-HOSTED adapter,
speaking OpenAI-compatible chat-completions to an operator-run server
serving `google/shieldgemma-2-4b-it`. One request per enabled policy per
frame; the score is `P(Yes)` renormalized over the Yes/No token pair,
carried as the existing `OriginProbability`, so no new `ScoreOrigin`, no
rollup change and no SchemaVersion bump. Policies map
sexually_explicit→SEXUAL, violence_gore→GORE_GRAPHIC, and
dangerous_content→OTHER by documented decision (one score spanning
weapons/drugs/terrorism/suicide cannot be attributed to one of them).
Construction refuses to boot without a valid endpoint, without an explicit
`model_version`, or under any threshold mode but `override`
(`AdapterConfig` gained `ProviderThresholdMode` to make that checkable).
The endpoint validator implements SECURITY.md's provider-endpoint rules
with a test per rule, and the client's `CheckRedirect` errors.

Two conclusions from `docs/self-hosted-classifiers.md` needed correcting
once written, and both are marked inline in that doc:

1. "Deliberately unarmed = an entry with both fields nil" is not
   expressible: viper drops any yaml key with no scalar leaf, so `x: {}`,
   `x:`, `x: null` and `x: {flag_at: null}` all vanish before decoding.
   The shipped surface is a sibling list,
   `provider_thresholds.unarmed_labels`, folded into `Labels` by
   `config.Load` — so key presence, merged-map presence and `ConfigHash`
   coverage all still hold. It does not satisfy override mode's
   at-least-one-armed-label rule.
2. A lone `Yes` token is NOT scored. Falling back to its raw probability
   would put unnormalized `P(token)` under the same `probability` origin —
   two quantities, one origin. A server reporting only one of the pair
   makes the frame unscorable (error verdict, never allow).

Latest: fixed the instrumented-moderator `ModelVersion()` loss.
`observe.InstrumentModerator` wrapped the Moderator without forwarding the
optional `ModelVersion()` interface, so under `serve` (which instruments
BEFORE `buildPipeline`) every envelope carried
`model_version: "unversioned"` and a `config_hash` computed over that
string, while `scan` (no instrumentation) carried the real one — one audit
question, two answers per command. Fixed by forwarding from the wrapper,
not by reordering the call: `instrumentedVersioned` and
`instrumentedVideoVersioned` join `instrumentedVideo`, selected by which
optional interfaces the underlying Moderator satisfies. Cost is one type
per combination, deliberately paid so the wrapper never declares a method
the inner moderator lacks (that would make the caller's `"unversioned"`
fallback unreachable and stamp an empty string instead). `serve` still
asserts `ProviderLabels()` on the UNWRAPPED moderator — the wrapper does
not forward that one, and the boot check should not depend on what the
wrapper happens to forward.

Envelopes written by `serve` before this fix carry
`model_version: "unversioned"` and a `config_hash` over that string. They
are NOT comparable with envelopes written after it, even from an identical
model and threshold set.

The boot-time label completeness check landed as
`boot.validateProviderLabelBoot`, run after `buildModerator` in both `scan`
and `serve` (it cannot live in `config.Load`, which runs before the
adapter exists). The adapter declares its labels via an optional
`ProviderLabels() []string`, type-asserted like `ModelVersioner`.

Latest: the Docker image was actually built and run (2026-07-31, engine
29.5.3, linux/amd64), settling the oldest UNVERIFIED entry. Image
`sha256:fc19c39a66f8`, 564 MB. Proven in-container: `version` prints,
UID is 10001 (`vismod`, non-root), ffmpeg and ffprobe 5.1.9 both run and
can write to a mounted volume, `HEALTHCHECK` reports `healthy` under
`serve`, `healthcheck` alone exits 2 with nothing listening (fail
closed), `docker stop` drains cleanly in 0.2s and exits 0, and a `scan`
against an unreachable endpoint yields `verdict:"error"` + exit 2 rather
than an allow.

That run found the README's Docker quick-start wrong: both `docker run`
lines omitted a config file, and there is no usable env-only
configuration — `Load` gives viper no defaults, so `AutomaticEnv` has no
key to overlay and even `VISMOD_ADAPTER_NAME` is ignored; boot fails
with `unknown adapter ""`. The VISMOD_* overlay only overrides keys the
yaml already sets (which is all `TestLoadYAMLAndEnvOverlay` ever
claimed). README now mounts a config, and notes that the default
`intake_addr` of `127.0.0.1:8080` is unreachable from a published port.

Not a Docker defect, but observed: `scene-detect` on a constant-colour
clip extracts zero frames, which is correctly an error verdict, not an
allow.

Latest: Docker Compose support. `compose.yaml` at the repo root runs a
local stack — Redis, two `vismod serve` replicas on the redis queue
driver, Prometheus, Grafana — plus `deploy/compose/compose.prod.example.yaml`,
a minimal single-replica production shape (persisted Redis, resource
limits, no published ports). Verified: both replicas boot healthy on the
redis driver; intake `POST /jobs` was accepted and claimed by exactly one
replica; the UI returns 401 unauthenticated and 200 with basic auth;
`SIGTERM` drain logged `drained cleanly` and exited 0; both replicas'
audit chains verified independently (0 vs 1 records, proving the
per-replica audit volumes are isolated); both Prometheus targets report
`up` and `vismod_queue_depth` returns 2 series; all 8 Grafana dashboard
panel queries returned non-zero series counts; the production stack
parsed, ran, and a Redis marker key plus `dbsize` survived `down` then
`up`. A clean-state re-run of the documented quick start
(`docker compose down -v`, `up -d --build`, `ps`) came up healthy on the
first try — no documented command needed correction.

Every job in this environment ends `verdict:"error"` — there is no
vendor credential here, so no compose run has observed a successful
`allow` end to end. That is correct fail-safe behavior, not a compose
defect; recorded in `docs/agent/UNVERIFIED.md`.

Latest: configurable output sinks. `output.sinks` (`config.example.yaml`)
replaces the fixed stdout-only JSONL writer with any combination of
`stdout`, `file`, and `webhook` entries, selected at boot by
`internal/boot.buildSinks`. `config.OutputConfig.Defaults()` seeds one
`{type: stdout}` entry, so an absent `output` block is byte-identical to
every earlier release. `validateOutput` fails closed: a present-but-empty
`sinks` list refuses to boot (viper preserves `output.sinks: []` as a
real empty slice rather than dropping the key, which is what makes that
guard reachable from yaml — verified by probe, see UNVERIFIED.md), and a
sink missing its required field (`file` without `path`, `webhook` without
a valid `url`) is also a boot error.

`result.MultiSink` fans each envelope out to every configured sink and
attempts ALL of them, returning the FIRST error — not fail-fast, so a
webhook outage never suppresses the local JSONL record. The error reaches
the queue's `Retry` disposition and the job redelivers; sinks that already
succeeded no-op on the second pass because `result.FileSink` and
`result.WebhookSink` are each idempotent per `JobID` (`internal/result`'s
existing `dedupe` helper, now shared by both). `WebhookSink` claims a
JobID before sending and releases it on failure so a failed POST is
retried on redelivery rather than silently skipped forever; it delegates
retry classification to the existing `moderate.DoJSON` (429/5xx/timeout
retryable, other 4xx terminal, `Retry-After` honored) so there's one copy
of that policy. `FileSink` opens `O_APPEND` at construction — an
unwritable path is a boot error, not a runtime surprise — and a later
sink failing to construct closes the file handles already opened.
`observe.SinkWriteFailuresTotal{type}` counts failures per sink type.

Docs updated to match: `config.example.yaml` documents the block,
`README.md` and `deploy/README.md` / `deploy/compose/README.md` note that
a `file` sink needs one path per replica (same hazard as the audit log),
and `AGENTS.md` records the `MultiSink` fan-out/claim-release gotcha.

Latest: test coverage 81.9% -> 93.8%, concentrated on the wiring and
failure paths. Two production changes were needed to make the biggest gap
testable at all, both structural rather than behavioral:

1. `scan`'s logic moved out of its cobra `RunE` closure into
   `cli.runScan(ctx, out, args, scanOptions) (exitCode, error)`. `RunE`
   now only maps the code to `os.Exit`, which also means runScan's own
   deferred closes run before the process exits (they did not before).
2. `runServe` split into `cli.newServer(cfg) (*server, error)` — all boot
   wiring and validation, releasing whatever it had already opened on a
   partial failure — and `(*server).run(ctx)`, the blocking loop.
   `runServe` is the thin wrapper adding `signal.NotifyContext`.

Worth knowing: `go tool cover -func` does NOT list func literals, so
`scan.go` read as fully covered while missing 52 statements inside its
`RunE`. Per-package percentages are the honest number for any file whose
logic lives in a closure.

Per package: cli 39.8 -> 91.5, ui 69.1 -> 97.1, queue 83.3 -> 96.3,
pipeline 87.2 -> 96.6, audit 84.3 -> 93.6, frames 85.9 -> 94.8, hive
82.1 -> 96.4, microsoft 84.3 -> 93.1, google 63.2 -> 89.5.

The google adapter now has a bufconn-backed fake Vision gRPC service, so
the REQUEST it sends is pinned (exactly `SAFE_SEARCH_DETECTION`, bytes
inline, never an image `source` URI for the vendor to fetch) — goldens
could not check that, since they are built from responses this repo
authored. That promoted `google.golang.org/api`, `google.golang.org/grpc`
and `genproto/googleapis/rpc` from indirect to direct in `go.mod`; no new
modules, same versions. `prometheus/client_golang/prometheus/testutil` was
deliberately NOT used — it pulls in `kylelemons/godebug`.

Latest: the `kind:"url"` media source (`feat/url-source-kind`, PR #40).
New `internal/fetch` downloads an allow-listed `https` asset to a
job-scoped temp file, the pipeline scans it exactly as a local file, and
the download is deleted before ack. It is ON by default: there is no
`enabled` flag, and an empty `source.url.allow_hosts` permits any host,
so an evaluator can POST a public URL against a stock config. Operators
narrow with `allow_hosts`; non-public address space needs the separate
`allow_private_hosts`, which relaxes the address policy (and permits
`http`) for exactly the hostnames it names while keeping the
instance-metadata ranges denied. Two independent checks by
design — a parse-time host allow-list and a per-dial address deny-list
(the only DNS-rebinding defense). A presigned URL's query string is
treated as a credential: `Source.Ref` records scheme+host+path and the
new `Source.RefDigest` carries SHA-256 of the full URL, bumping
SchemaVersion to 1.2.0. Documentation landed with it: `SECURITY.md` now
describes three URL trust classes (its old text, claiming media-source
URLs are disabled, was wrong on this branch), plus a new
`docs/rest-api.md`, the `source:` block in `config.example.yaml`, and
three AGENTS.md gotchas (two `Source` values per url job, the typed-nil
`*Fetcher`, allow-list vs deny-list).

Latest: caller pass-through metadata. An optional, opaque JSON object
now rides a job from intake to result: `queue.Job.Metadata
json.RawMessage`, validated and compacted by `queue.ValidateMetadata`
(object-only, ≤ `queue.MaxMetadataBytes` = 4096 bytes post-compaction,
no depth check) at three independent points — `POST /jobs` (`400` on
invalid), `scan --metadata` (a setup error before any billed vendor
call), and again at `pipeline.ProcessJob` execution time, because a job
can reach Redis without ever passing through HTTP intake. Invalid
metadata at execution is `verdict:"error"` plus dead-letter, never an
allow. Valid metadata is stamped onto `ResultEnvelope.Metadata` at both
envelope construction sites, including the gated empty-video-skip
override, and is omitted (never `null`) when absent. By design it never
reaches the audit log, any log line, the operator UI, or a threshold
decision — it is opaque cargo, not a scoring input. The validator lives
in `internal/queue`, not `internal/cli`, because `internal/cli` imports
`internal/pipeline` and a cli-side validator would have created an
import cycle; noted as a deviation from the design spec.

Latest: a full-repo review pass (2026-08-05) landed four fail-safe
fixes, four hot-path optimizations, and per-replica Redis processing
lists.

Fail-safe: the per-job `dedup_threshold` is now capped at
`frames.dedup.hamming_threshold` — it accepted 0..64, and 64 makes every
frame a near-duplicate of frame 0, so a caller could reduce a whole video
to one benign frame and get `allow` (clamped at intake AND in the
pipeline). Workflow guardrails now validate the template PARSE TREE and
re-check the `-i` count and absolute paths against RENDERED args; the
old text matching saw only bare `{{.X}}`, so `{{printf "-i"}}` plus
`{{printf "/etc/%s" "passwd"}}` passed every check and injected a second
input. The audit log gained a head anchor (`<log>.head`) so TAIL
truncation is detectable — deleting the last N records left a chain that
verified perfectly, contradicting SECURITY.md — and `Open` refuses to
append to a truncated log. `audit.VerifyWith` is the new opt-in seam for
checking signatures (`Verify` stays signature-agnostic by design).

Performance, measured: dHash 68ms -> 23ms per 1080p RGBA frame with
allocations 2,073,629 -> 28 (bounded per-cell sampling plus typed
`lumaSampler` fast paths that are bit-identical to the interface path);
workflow render 14.6us -> 2.4us (compiled-template cache plus a literal
fast path); the microsoft adapter builds its body in one right-sized
buffer instead of holding raw + base64 string + marshal copy; ffmpeg
stderr is bounded by a streaming scanner that extracts pts_time as it
arrives instead of buffering one showinfo line per frame.

Leaks: sink claim maps now expire (1h window) and memq keeps a bounded
window of finished job states; both grew for the life of the process.

Redis: the processing list is per-replica with instance heartbeats and a
reaper. It was one shared key that every Start drained, so a scale-up,
rolling deploy, or crashloop re-ran jobs live replicas were processing —
double-billing the vendor. `vismod_processing_depth` is exported so
parked jobs are visible without polluting the autoscaling signal.

User docs were brought in line with that pass on 2026-08-06 (docs-only).
`docs/scaling.md` gained a per-replica claim/heartbeat/reaper section and
a metrics table with a **Consumer** column, so exactly one metric is
marked an autoscaler input and `vismod_processing_depth` cannot be
mistaken for one; a joint depth-gauge reading table names the silent
stranding case. `docs/audit-log.md` states verification as three outcomes
— verified, failed, and **unanchored**, the last being a clean exit with
no `<log>.head`, which the CLI does not distinguish — plus an ordered
restore procedure with a halt condition. `docs/production-checklist.md`
gained the `processing_depth` alert item and the `<log>.head` backup item.
New `docs/upgrading.md` carries the rolling-upgrade window and an explicit
retirement condition tied to the `legacyInstance` constant.

One handoff premise was wrong and is corrected there: payloads in the
pre-upgrade shared `<prefix>:processing` key are **not** stranded —
`registerLegacyIfPresent` adopts the key as a `legacy` pseudo-instance at
`Start` so the reaper ages it out. The real edges are that adoption only
happens at `Start`, the `legacy` entry is never refreshed (so it becomes
reapable ~60s later, possibly while old replicas still hold the work), and
a mid-flight rollback leaves per-instance keys an old binary cannot see.

Latest, landed on `main` since: `raw_sha256` is real. The audit record
claimed to bind a verdict to its inputs by hash and did not — `raw_sha256`
was the empty string on every record any shipped adapter ever produced,
because `evaluateFrame` kept `res.Frames[0]` and dropped the rest of the
adapter's `NormalizedResult`, `Raw` included. Found by reading a live Azure
Content Safety audit log, not a fixture. The evidence now travels as its own
value up to `ProcessJob`, which hashes it into `ResultEnvelope.RawSHA256` and
drops it, so `Raw` never lands on the `NormalizedResult` an envelope carries.
Video hashes a JSON array with one entry per scanned frame in timestamp
order, a failed frame holding `null`; no provider response at all means an
empty digest. No schema bump — envelope serialization is byte-identical.

Then PR #76 (issue #72): reading a job's state and result back over HTTP,
`intake.result_api`, OFF by default. `resultStore` in `internal/serve` is a
bounded LRU + TTL map written from the worker and intake handlers and read
from every request. It is PER-PROCESS, so under `queue.driver: redis` with
more than one replica a `GET` can land on a replica that never processed the
job and answer `404` for a job that succeeded; issue #73 is the Redis-backed
store that closes it.

## Gate status

Green on `feat/58-newserver-moderator-decorator` as of 2026-08-21: `gofmt -l .`
silent, `go build ./...`, `go vet ./...`, `go test ./...` all pass, and
`golangci-lint run ./internal/cli/...` reports 0 issues.

`go test -race` has never run on this box (`CGO_ENABLED=0`, no C toolchain)
and CI is the only data-race gate. Three of PR #77's four commits assert the
change adds no shared state; that is unproven locally
(`docs/agent/UNVERIFIED.md`).

## In flight

PR #77 (`feat/58-newserver-moderator-decorator`) is open. The seam it adds has
no in-repo caller yet — `cmd/vismod-eval` and `internal/eval` do not exist —
so the integration it exists to serve is unproven (`docs/agent/UNVERIFIED.md`).
Ticket 9 in `docs/superpowers/plans/2026-08-16-eval-harness-breakdown.md` is
what consumes it.

## Blocked

Proving the hive adapter end-to-end needs `VISMOD_HIVE_API_TOKEN`; the
docs are currently the only evidence that either direction of the wire
format is right. Proving shieldgemma needs a GPU box — the request shape,
response shape and score derivation are all fixture-only assumptions
(`UNVERIFIED.md`).
