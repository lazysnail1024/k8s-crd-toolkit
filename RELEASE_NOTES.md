# k8s-crd-toolkit v0.0.1-alpha.3

The public alpha tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This tag uses the `toolkit-design-6` contract. This file describes the scope of the tag; for the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits.
- Fault-tolerant multi-document YAML structure with original source spans; strict effective values with bounded alias/merge projection and provenance.
- Bounded field, type and candidate queries over caller-compiled JSON Schema graphs.
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection and dependency invalidation.
- Authoritative open buffers, bounded work queues, batched directory discovery and reconciliation after a complete scan.

## Changes since v0.0.1-alpha.2

### Performance and architecture

All public declarations, input/work/depth budgets, cancellation semantics and `toolkit-design-6` guarantees remain unchanged:

- `yamlview`: added a single-pass pure-Go YAML CST fast path with flat pointer-free (`noscan`) arena storage, reducing GC pointer scanning and eliminating CGO crossings for well-formed documents while falling back losslessly to Tree-sitter on uncommon syntax or damage.
- `yamlview/internal/parser`: switched Tree-sitter to the native libc allocator, replaced O(N^2) child indexing with O(N) `TreeCursor` traversal, cached field names, reused parsers per worker, added lazy idle-reclaiming worker lifecycle management (`Close` and idle OS-thread expiry), and isolated CGO behind `cgo && !purego` / `!cgo || purego` build tags so callers can also compile pure-Go builds (`CGO_ENABLED=0` or `-tags purego`).
- `yamlvalue`: added a single-pass direct YAML 1.1 projector for ordinary plain-key documents, removing multi-pass re-encoding overhead, and reduced allocations on the anchor/merge graph path.
- `source` and `edit`: compacted line offset tables to 4 bytes per line (`[]uint32`) with SWAR ASCII/newline scanning, O(1) ASCII coordinate lookups, and single-pass pre-sized edit construction.
- `schemaquery`: replaced `panic`/`recover` traversal with stack-based error propagation, added bitset type tables and compatibility caching, and avoided redundant validation-error allocations on mismatched finite branches.
- `index` and `workspace`: eliminated `container/heap` boxing and unnecessary `runtime.Gosched` calls during bounded prefix scans, added URI upper-bound pruning when truncated, and unified `workspace` queues and scanner lists on a generic zero-boxing intrusive list with freelist recycling.
- Added standard `testing.B` benchmarks across all seven public packages (`go test -bench=. -benchmem ./...`) and differential fuzz suites for the `yamlview` and `yamlvalue` fast paths.

### Repository and verification hygiene

- Migrated the verification and delivery harness to the standalone pure-Go `tools/devtool` module with AST-enforced repository invariants (`lint-repo`) and vendorless downstream LSP verification.
- Updated slow-path cancellation and leak tests in `tests/consumer` to exercise both the pure-Go fast path and the native Tree-sitter fallback without weakening any assertion or resource threshold.
- Verified with Go 1.27.3 across `go vet`, `lint-repo`, full `-race` unit and consumer stages, pure-Go (`CGO_ENABLED=0` and `-tags purego`) builds, deterministic fuzz seeds, `native-consumer` contract inventory, and all 35 registered behavior ablations.

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64 and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1-alpha.3`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md). This project is still alpha; the public interface is not yet stable.
