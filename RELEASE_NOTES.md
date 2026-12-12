# k8s-crd-toolkit v0.0.1-alpha.7

The public alpha tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This tag keeps the `toolkit-design-8` contract unchanged (100% backward compatible with all `toolkit-design-6`, `toolkit-design-7`, and `toolkit-design-8` declarations). This file describes the scope of the tag; for the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits.
- Fault-tolerant multi-document YAML structure with original source spans and zero-allocation read-only child accessors; direct CST projection for ordinary documents and bounded alias/merge projection with provenance.
- Single-pass Draft 2020-12 JSON Schema compilation with exact `jsonschema/v6` JSON Pointer `Location`s, optional prefix-indexed inline subtree deduplication, decoded-value compilation (`CompileValue`), and offline Draft 2020-12 fallback (`schemacompile`).
- Zero-allocation JSON Schema validation with cross-branch subtree memoization (`schemavalidate`) and bounded stateless, batched, and incremental cursor queries (`schemaquery`).
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection and dependency invalidation.
- Authoritative open buffers, bounded work queues, batched directory discovery and reconciliation after a complete scan.

## Changes since v0.0.1-alpha.6

### Contract and dependencies

All `toolkit-design-8` public declarations, input/work/depth budgets, cancellation semantics, and module dependencies (`go.mod` / `go.sum`) remain unchanged.

### Correctness, concurrency, and budget-parity fixes

- `schemacompile`:
  - Deferred `$ref` binding in `compileObjectAt` (`schemacompile/compile.go`) to object completion so duplicate `"$ref"` keys follow `jsonschema/v6` last-key-wins semantics without stale `pendingRefs` entries overwriting the winning reference.
  - Replaced permissive `hasURIScheme` / `isValidFastID` prefix checks (`schemacompile/compile.go`, used by both `Compile` and `CompileValue`) with strict ASCII URI/authority/port checks that reject control characters, backslashes, malformed ports/IPv6 hosts, leading-colon/colon-in-first-segment relative IDs, and `json-schema.org` metaschema URLs so `jsonschema/v6` handles them authoritatively.
- `yamlview/internal/parser`:
  - Synchronized the `workerPool.submit` fast path (`yamlview/internal/parser/parser.go`) under `p.mu` with explicit `p.closed` and `ctx.Err()` checks before non-blocking handoff to `p.jobs`, and added `<-p.done` priority guards in `runWorker()` so canceled resubmissions and concurrent `Close()` calls never execute slices on a canceled request or closed pool.
- `yamlvalue`:
  - Extended `strictScalarSlow` (`yamlvalue/fields.go`) to detect YAML 1.1 Unicode line breaks (`\u0085`, `\u2028`, `\u2029`) in addition to `\n` and `\r`, preventing structural misparsing when projecting untagged plain scalars through `YAMLToJSONStrict`.
- `schemaquery`:
  - Unified `Cursor.AllowsKey` work accounting (`schemaquery/prepared.go`) between the ultra-fast single-node path (`1 + child.canonHops + len(target.closure)`), the slow path (`w.visit` + `child.canonHops` + `checkZeroPathAllowed`), and stateless `AllowsKey`.

### Formal verification suite refactoring (`formal/tla/`) and Go differential tests

- Pruned 6 tautological lookup-table or over-abstracted TLA+ models (`YAMLViewSemantics`, `YAMLValueSemantics`, `SchemaCompileSemantics`, `SchemaQuerySemantics`, `ToolkitCoordinatorE2E`, `SourceCoordinates`) and replaced their Stratum 2/3/4 coverage with deterministic Go differential/property tests against real implementations (`source`, `yamlview`, `yamlvalue`, `schemacompile`, `schemaquery`, `schemavalidate`), while retaining all 18 regression replay tests in `formal/tla/findings_replay_test.go`.
- Strengthened the 9 retained behavioral TLA+ specs (`IndexLifecycle`, `IndexSymbolQueryContext`, `WorkspaceDocuments`, `WorkspaceQueues`, `WorkspaceMembership`, `WorkspaceScanner`, `ParserWorkerPool`, `EditPlan`, `SchemaValidateSemantics`):
  - Modeled `CancelNext` and `Close` in `WorkspaceScanner`; removed the tautological invariant and a-priori `diskAlive \subseteq scanVisited` assumption in `WorkspaceMembership`; aligned `ParserWorkerPool` with locked fast-path submit/resubmit and added a fast-path bug witness; expanded `WorkspaceQueues_Fairness.cfg` to 3 URIs across all 3 priority queues and 2 concurrent workers; replaced `FixSyntheticDraft0` in `SchemaValidateSemantics` with structured `DraftVersion` keyword gating.
  - Removed silent global `-deadlock` suppression in `formal/tla/runner.go`, requiring `CheckDeadlock: true` on all reactive models and trace validators and an explicit non-empty `DeadlockSkipReason` for finite-step terminating models.
- Bound all 3 NDJSON trace validators (`IndexTraceValidate`, `DocumentsTraceValidate`, `WorkQueueTraceValidate`) directly to Stratum 1 behavioral specs via `INSTANCE`, eliminated blind `~ev.ok` acceptance (enforcing exact failure preconditions, error classes, ticket serials, byte/symbol/use counters, `Change.Affected`/`SemanticChanged`, and `PublishRead` status), added 4-worker lock-linearized concurrent trace tests, and added 10 negative-control unit tests verifying TLC rejects corrupted traces (`TraceConformsInv`).
- Documented authoritative upstream contract invariants (`Documents` single `serial` allocation in `BeginRead`, `Index.Remove` always including removed `uri` in `Affected`) in [formal/tla/README.md](formal/tla/README.md) and aligned `devtool formal-tla` / `verify-ci` acceptance thresholds (13 SANY modules, 13 TLC configs, 3 trace suites, 10 negative controls, 18 finding regressions).

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64 and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1-alpha.7`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md). This project is still alpha; the public interface is not yet stable.
