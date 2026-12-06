# k8s-crd-toolkit v0.0.1-alpha.4

The public alpha tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This tag uses the `toolkit-design-7` contract (backward compatible with all `toolkit-design-6` declarations). This file describes the scope of the tag; for the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits.
- Fault-tolerant multi-document YAML structure with original source spans and zero-allocation read-only child accessors; direct CST projection for ordinary documents and bounded alias/merge projection with provenance.
- High-speed Draft 2020-12 JSON Schema compilation with `$defs` pointer deduplication (`schemacompile`), zero-allocation validation with cross-branch subtree memoization (`schemavalidate`), and bounded incremental/batched editor queries (`schemaquery`).
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection and dependency invalidation.
- Authoritative open buffers, bounded work queues, batched directory discovery and reconciliation after a complete scan.

## Changes since v0.0.1-alpha.3

### Public API additions (`toolkit-design-7`)

All existing `toolkit-design-6` declarations, input/work/depth budgets, cancellation semantics, and module dependencies (`go.mod` / `go.sum`) remain unchanged:

- `yamlview`: added zero-allocation indexed child accessors `MemberCount()`, `MemberAt(int)`, `ElementCount()`, and `ElementAt(int)` on `Node` alongside unchanged slice-copying `Members()` / `Elements()`.
- `schemaquery`: added concurrency-safe read-only graph pre-indexing (`Prepare(root) *Prepared`), immutable incremental stepping (`Cursor` with `Root`, `At`, `StepProperty`, `StepItem`, `AllowsKey`, `Type`, `Properties`, `Nodes`, `Ambiguous`, `Empty`), and single-pass batched property aggregation (`Properties`, `PropertyInfo`).
- `schemacompile` (new public package): added single-pass Draft 2020-12 raw JSON Schema compilation (`Compile`, `Cache`, `NewCache`, `(*Cache).Compile`) with slab allocation, leaf singletons, and intra-/cross-document `$defs` pointer deduplication, falling back transparently to `jsonschema.NewCompiler()`.
- `schemavalidate` (new public package): added zero-allocation boolean validation (`Valid`, `ValidMemo`, `Validate`, `ValidateMemo`) and per-call cross-branch subtree memoization (`Memo`, `NewMemo`, `(*Memo).Reset`), falling back transparently to `(*jsonschema.Schema).Validate`.

### Performance and internal improvements

- `yamlvalue`: replaced the duplicate standalone YAML lexer in `fastproject.go` with direct CST projection from `yamlview.Document` (`fastProjectFromView`) using the new zero-allocation child accessors, and fixed YAML 1.1 plain-integer handling for `-_0` edge cases.
- `schemaquery`:
  - Rewrote multi-branch `SelectShapes` using 64-branch `uint64` bitmask pointer grouping, stack-seeded reusable scratch storage, uniform `Items2020` array shortcuts, and zero-allocation small-integer index formatting (`smallInts`), eliminating repeated traversal of shared `$defs` subtrees (~26x faster on 25-branch auto schemas).
  - Enabled lazy compatibility, finiteness, path-check, and type-mask memoization plus `schemavalidate.ValidMemo` across multi-branch `anyOf`/`oneOf` queries, while keeping single-branch and 2-way `oneOf` paths free of hash-map allocations (`Type`: 0 allocs/op).
  - Added single-branch stack-inline fast paths in `Cursor` (`StepProperty`, `StepItem`, `AllowsKey`, `Type`: 0 allocs/op after shared `$defs` collapse; ~37x faster and ~589x fewer allocations than repeated root `Lookup` on 500-object 25-branch scans).
- Updated `tools/devtool` (`runtimeDirs`) so `schemacompile` and `schemavalidate` are included in content snapshots, offline delivery archives, and AST-enforced domain isolation checks (`lint-repo`).

### Verification

- Verified with Go 1.27.3 across `go vet`, `tools/devtool` unit tests, `lint-repo` (9 public packages), full `-race` unit and consumer suites, pure-Go (`CGO_ENABLED=0` and `-tags purego`) builds, deterministic fuzz seeds, independent `native-consumer` contract inventory, offline `delivery`, Go mutation fuzzing, and all 35 registered behavior ablations.

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64 and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1-alpha.4`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md). This project is still alpha; the public interface is not yet stable.
