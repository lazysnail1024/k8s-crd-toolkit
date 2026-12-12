# Formal TLA+ Specifications for k8s-crd-toolkit

This directory contains implementation-faithful TLA+ specifications, TLC model configurations, `INSTANCE`-bound Go-to-TLA+ NDJSON trace conformance validators, negative-control trace tests, and permanent Go regression replay tests for `k8s-crd-toolkit`.

Formal TLA+ verification is scoped strictly to stateful concurrency protocols, intrusive data-structure lifecycles, atomic edit algebra, and Kleene 3-valued memoized validation semantics. Pure parsing, SWAR coordinate indexing, YAML projection, JSON Schema compilation, and query fast-vs-slow parity are verified directly in Go via deterministic differential/property tests and fuzz campaigns against their reference implementations (`source`, `yamlview`, `yamlvalue`, `schemacompile`, `schemaquery`, `schemavalidate`).

## Toolchain (Installed Outside the Repository)

- Java runtime: OpenJDK 21 installed globally via `mise` (`mise use -g java@temurin-21`).
- TLA+ tools: `tla2tools.jar` and `CommunityModules-deps.jar` cached in `~/.cache/k8s-crd-toolkit-tla/` (override via `TOOLKIT_TLA_CACHE`, `TLA_TOOLS_JAR`, `TLA_COMMUNITY_JAR`, or `JAVA_BIN`).

## Layout (13 TLA+ Modules, 13 TLC Model Configs, 3 Trace Validators)

- `common/ToolkitCommon.tla`: shared pure TLA+ sequence, map, bag, and summation helpers.
- `stratum1_concurrency/` (7 modules, 11 configs):
  - `IndexLifecycle.tla` (`IndexLifecycle.cfg`): ticket admission, cross-scope migration, capacity conservation, semantic equality, `Reuse`, and `Remove` (exports pure `Eval*` operators shared with `IndexTraceValidate`).
  - `IndexSymbolQueryContext.tla` (`IndexSymbolQueryContext.cfg`): batched lock-release snapshot isolation and work-budget bounding under concurrent mutations.
  - `WorkspaceDocuments.tla` (`WorkspaceDocuments.cfg`): overlay authority, single-serial revision allocation, `ReadTicket` lifecycle, multi-step atomic `Change`, and UTF-8/limit rollbacks (exports pure `Eval*` operators shared with `DocumentsTraceValidate`).
  - `WorkspaceQueues.tla` (`WorkspaceQueues.cfg`, `WorkspaceQueues_Fairness.cfg`): 8:4:1 weighted round-robin scheduling across `Current`, `Related`, and `Background`, overflow displacement, single-run URI exclusion, and multi-worker no-lost-wakeup liveness (`WorkspaceQueues_Fairness.cfg` covers 3 URIs across all 3 priority lanes with 2 concurrent workers over unbounded round-robin cycles; exports pure `Eval*` operators shared with `WorkQueueTraceValidate`).
  - `WorkspaceMembership.tla` (`WorkspaceMembership.cfg`): scan pass superseding, explicit state-history single-use `FinishSingleUseInv` plus step-level `FinishedAndSupersededImmutable` immutability property, unauthorized/incomplete/superseded sweep protection, and concurrent watcher observation safety without a-priori scan completeness assumptions.
  - `WorkspaceScanner.tla` (`WorkspaceScanner.cfg`, `WorkspaceScanner_BugWitness.cfg`): exact intrusive doubly-linked list pointer invariants, `Prioritize` preemption, mid-batch `CancelNext`, and `Close`.
  - `ParserWorkerPool.tla` (`ParserWorkerPool.cfg`, `ParserWorkerPool_BugWitness.cfg`, `ParserWorkerPool_FastPath_BugWitness.cfg`): lazy OS-thread worker lifecycle, locked `submit` fast-path cancel/close checks for initial and slice-resubmit paths, worker close-priority guards, and native parser cleanup.
- `stratum2_text/` (1 module, 1 config):
  - `EditPlan.tla` (`EditPlan.cfg`): exact overlap/double-insertion admission parity and proof that single-pass forward stitching equals reverse byte-order sequential `source.Apply`.
- `stratum4_schema/` (1 module, 1 config):
  - `SchemaValidateSemantics.tla` (`SchemaValidateSemantics.cfg`): Kleene 3-valued `AnyOf`/`OneOf` evaluation, pointer+length memo keying, cycle/unsupported fallback cleanliness, and structured `DraftVersion`-based keyword gating (`draft < 2019` `$ref` siblings, `draft < 2020` tuple `items`/`additionalItems` vs Draft 2020-12 `prefixItems`/`items2020`).
- `trace/` (3 modules, 3 configs):
  - `IndexTraceValidate.tla`, `DocumentsTraceValidate.tla`, `WorkQueueTraceValidate.tla`: directly `INSTANCE` `IndexLifecycle`, `WorkspaceDocuments`, and `WorkspaceQueues` to validate real single-threaded and 4-worker lock-linearized concurrent Go executions. In `concurrent_linearized`, the test harness holds `h.linMu` around each write+snapshot step solely to fix a deterministic linearization order and capture consistent post-op counters for TLC replay without adding trace hooks to production packages (while background readers run without `h.linMu`). True unserialized multi-writer write-write contention (8 writers + 2 readers with zero external lock on the production objects) is complementarily verified under `-race` by the sibling `concurrent_race_stress` subtests in each suite. Every `~ev.ok` outcome must satisfy exact failure preconditions and error classes, and each validator has negative-control unit tests confirming TLC rejects corrupted traces (`TraceConformsInv`).

## Deadlock and Zero-Warning Checking Policy

`runner.go` does not globally pass `-deadlock` and does not pass `-nowarning`. Any TLC `Warning:` (or SANY `*** Warnings:`) line is captured in `TLCResult.Warnings`, marks `TLCResult.Passed = false`, and fails both `TestTLCModelSuite` and `runTraceValidator` (including bug-witness and negative-control runs). Every reactive or continuously running model and every NDJSON trace validator explicitly sets `CheckDeadlock: true`. Only finite-step terminating models without a terminal self-loop (`IndexSymbolQueryContext`, `SchemaValidateSemantics`) may set `CheckDeadlock: false`, and `RunTLC` enforces a non-empty `DeadlockSkipReason`.

## Authoritative Upstream Contract Notes (For Downstream Alignment)

Downstream repositories consuming `k8s-crd-toolkit` must align with these authoritative semantics modeled and trace-checked here:

1. **`workspace.Documents` single `serial` allocation**: a single monotonically increasing `serial` counter serves `Open`, `Change`, and `BeginRead`. `BeginRead` allocates its candidate snapshot revision `serial` when the read starts (before I/O) and embeds it in the `ReadTicket`; `PublishRead` consumes the ticket unconditionally (even on `ErrLimit` or invalid UTF-8) and publishes with that pre-allocated `serial`. In `Open` and `Change`, `serial` is allocated before `source.New` UTF-8 validation, so invalid UTF-8 consumes a serial number while rolling back bytes and entries.
2. **`index.Index.Remove(uri)` affected set**: whenever `uri` exists in the index, `Remove(uri)` always includes the removed `uri` itself in `Change.Affected` (alongside any dependent URIs referencing symbols removed from `uri`). `Change.SemanticChanged` is `true` if and only if `uri` had committed facts (`e.data != nil`), and `false` if `uri` was pending-only with no prior committed facts or did not exist (in which case `Affected` is empty and `Generation` does not advance).

## Running Verification

```sh
# Run Go regression replay suite (and TLC if Java is accessible)
GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1 go test -v -race -count=1 ./formal/tla

# Require full SANY + TLC model checking + INSTANCE-bound NDJSON trace validation + negative controls
TOOLKIT_REQUIRE_TLA=1 GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1 go test -v -race -count=1 ./formal/tla

# Run via devtool (enforces >= 13 SANY, >= 13 TLC configs, 3 trace suites, >= 10 negative controls, >= 18 findings)
go -C tools/devtool run . formal-tla --output artifacts/formal-tla
```

See the root [CONTRACT.md](../../CONTRACT.md) and [DEVELOPMENT.md](../../DEVELOPMENT.md) for repository boundaries and verification rules.
