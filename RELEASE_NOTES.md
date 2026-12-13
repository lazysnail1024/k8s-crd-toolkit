# k8s-crd-toolkit v0.0.1

The public release tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This first `0.0.1` release delivers the `toolkit-design-8` public contract (backward compatible with all `toolkit-design-6`, `toolkit-design-7`, and `toolkit-design-8` declarations) after seven alpha iterations and three rounds of formal-verification and concurrency audits. For the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits (`source`, `edit`).
- Fault-tolerant multi-document YAML structure with original source spans and zero-allocation read-only child accessors; direct CST projection for ordinary documents and bounded alias/merge projection with provenance (`yamlview`, `yamlvalue`).
- Single-pass Draft 2020-12 JSON Schema compilation with exact `jsonschema/v6` JSON Pointer `Location`s, optional prefix-indexed inline subtree deduplication, decoded-value compilation (`CompileValue`), and offline Draft 2020-12 fallback (`schemacompile`).
- Zero-allocation JSON Schema validation with cross-branch subtree memoization (`schemavalidate`) and bounded stateless, batched, and incremental cursor queries (`schemaquery`).
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection, and dependency invalidation (`index`).
- Authoritative open buffers, bounded work queues, batched directory discovery, and reconciliation after a complete scan (`workspace`).

## Changes since v0.0.1-alpha.7

### Contract and dependencies

All `toolkit-design-8` public declarations, input/work/depth budgets, cancellation semantics, and module dependencies (`go.mod` / `go.sum`) remain unchanged.

### Formal verification hardening and CI release workflow

- Enforced zero-warning SANY2/TLC execution in `formal/tla/runner.go` by removing `-nowarning`, capturing `Warning:` lines in `TLCResult.Warnings`, failing closed across all models and traces, and adding `TestRunTLCFailsOnWarning`.
- Replaced the branch-guarded `alreadyDone` / `finishFlipViolation` witness in `WorkspaceMembership.tla` with explicit state-history `FinishSingleUseInv` and action property `FinishedAndSupersededImmutable` while retaining all core safety invariants.
- Documented `h.linMu` linearization scope in the concurrent trace harnesses and added unserialized 8-writer + 2-reader `-race` stress subtests (`concurrent_race_stress`) for `Index`, `Documents`, and `WorkQueue`.
- Refreshed the pinned `v1.8.0` `tla2tools.jar` SHA-256 checksum in `.github/workflows/native.yml` and extended the main-branch release job to publish standard semver tags (omitting `--prerelease` for non-prerelease tags like `v0.0.1`).

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64, and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry, or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md).
