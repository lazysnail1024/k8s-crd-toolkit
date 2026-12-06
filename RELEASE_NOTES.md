# k8s-crd-toolkit v0.0.1-alpha.5

The public alpha tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This tag uses the `toolkit-design-8` contract (backward compatible with all `toolkit-design-6` and `toolkit-design-7` declarations). This file describes the scope of the tag; for the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits.
- Fault-tolerant multi-document YAML structure with original source spans and zero-allocation read-only child accessors; direct CST projection for ordinary documents and bounded alias/merge projection with provenance.
- Single-pass Draft 2020-12 JSON Schema compilation with exact `jsonschema/v6` JSON Pointer `Location`s, optional prefix-indexed inline subtree deduplication, decoded-value compilation (`CompileValue`), and offline Draft 2020-12 fallback (`schemacompile`).
- Zero-allocation JSON Schema validation with cross-branch subtree memoization (`schemavalidate`) and bounded stateless, batched, and incremental cursor queries (`schemaquery`).
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection and dependency invalidation.
- Authoritative open buffers, bounded work queues, batched directory discovery and reconciliation after a complete scan.

## Changes since v0.0.1-alpha.4

### Public API additions (`toolkit-design-8`)

All existing `toolkit-design-6` and `toolkit-design-7` declarations, input/work/depth budgets, cancellation semantics, and module dependencies (`go.mod` / `go.sum`) remain unchanged:

- `schemacompile`:
  - Added `Options{DeduplicateSubtrees bool}`, `CompileWithOptions`, and `(*Cache).CompileWithOptions` to let callers opt into single-pass prefix-indexed inline subtree deduplication on flattened multi-megabyte CRD schemas without `$defs` (retaining first-occurrence JSON Pointer `Location`s and never collapsing distinct extension annotations).
  - Added `CompileValue(url string, doc any)` and `(*Cache).CompileValue(url string, doc any)` to compile caller-decoded JSON Schema values (`bool` or `map[string]any`) directly with exact `jsonschema/v6` JSON Pointer `Location`s.

### Performance and correctness fixes

- `schemacompile`:
  - Replaced multi-pass `scanValue` / `forEachObjectField` scanning with a true single-pass forward-cursor recursive-descent parser and deferred `#/$defs/` reference patching, eliminating `O(depth * N)` re-scanning on deeply nested schemas.
  - Added zero-copy slicing over an immutable source copy for unescaped keys/descriptions, a hand-written RFC 8259 string unescaper (with UTF-16 surrogate pair and invalid UTF-8 handling matching `encoding/json`), direct JSON value parsing for `const`/`default`/`examples`, adaptive slab sizing, single-type and small-integer/small-rational singletons, and a bounded small-enum cache.
  - Added chunked zero-`unsafe` `Location` slab allocation and zero-`net/url` RFC 6901 + RFC 3986 path-segment pointer escaping so default `Compile` and `CompileValue` match `jsonschema.NewCompiler()` `Location` strings byte-for-byte on every reachable node.
  - Configured fallback compilation (`fallbackCompile` / `fallbackCompileValue`) with `DefaultDraft(jsonschema.Draft2020)` and an offline `URLLoader` that rejects all external network and filesystem schema loads.
  - Scoped `Cache` subtree sharing to `$defs` with isolated per-definition string clones on cache miss so cached definitions never pin parent schema buffers.
- `schemaquery`:
  - Fixed multi-branch stateless `Lookup` / `Type` / `AllowsKey` allocation regression by replacing unconditional heap `compatCache`/`finiteCache`/`seen` map allocations with 32-slot stack-inline deduplication buffers and leaf `finite()` fast paths (~142x less memory on 500-object 25-branch stateless lookups; ~552x less memory on separate field completions).
  - Eliminated multi-branch `Cursor` expansion churn by widening stack branch buffers to 32, adding read-only zero-copy `Cursor` slice views, adding a `isPureSingleUnion` fast path that avoids `multiSlab` merging on pure union roots, avoiding unnecessary `compatCache` allocations without nested unions, and eliminating stack-buffer heap escapes in `setRaw`/`setRes` (25-branch small-doc cursor walk reduced from 41 allocs / 9.4 KB to 3 allocs / 1.2 KB).

### Verification

- Verified with Go 1.27.3 across `go vet`, `tools/devtool` unit tests, `lint-repo` (9 public packages, zero `net/*` imports), full `-race` unit and consumer stages, pure-Go (`CGO_ENABLED=0` and `-tags purego`) builds, 5.6M differential `schemacompile` fuzz executions checking exact `Location` and validation equivalence, and all 35 registered behavior ablations.

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64 and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1-alpha.5`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md). This project is still alpha; the public interface is not yet stable.
