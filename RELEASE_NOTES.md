# k8s-crd-toolkit v0.0.1-alpha.6

The public alpha tag named by `VERSION` is delivered as a **Go module source dependency**; it contains no standalone executable. This tag keeps the `toolkit-design-8` contract unchanged (100% backward compatible with all `toolkit-design-6`, `toolkit-design-7`, and `toolkit-design-8` declarations). This file describes the scope of the tag; for the current implementation on `main`, see the [README](README.md) and the [public contract](CONTRACT.md).

## Capabilities

- Immutable source snapshots, UTF-8/UTF-16 coordinate conversion, and validated sequential and same-snapshot edits.
- Fault-tolerant multi-document YAML structure with original source spans and zero-allocation read-only child accessors; direct CST projection for ordinary documents and bounded alias/merge projection with provenance.
- Single-pass Draft 2020-12 JSON Schema compilation with exact `jsonschema/v6` JSON Pointer `Location`s, optional prefix-indexed inline subtree deduplication, decoded-value compilation (`CompileValue`), and offline Draft 2020-12 fallback (`schemacompile`).
- Zero-allocation JSON Schema validation with cross-branch subtree memoization (`schemavalidate`) and bounded stateless, batched, and incremental cursor queries (`schemaquery`).
- Incremental definition/reference summaries, cancellable work-bounded symbol queries, stale-result rejection and dependency invalidation.
- Authoritative open buffers, bounded work queues, batched directory discovery and reconciliation after a complete scan.

## Changes since v0.0.1-alpha.5

### Contract and dependencies

All `toolkit-design-8` public declarations, input/work/depth budgets, cancellation semantics, and module dependencies (`go.mod` / `go.sum`) remain unchanged.

### Correctness, concurrency, and semantic-parity fixes (T-01 through T-18)

- `workspace`:
  - Fixed `Scanner.Prioritize` intrusive list corruption (`workspace/scanner.go`) by tracking `queued` membership on `directoryWork` so `MoveToFront` is never invoked on active or paused cursors outside the pending queue.
- `yamlview` and `yamlview/internal/parser`:
  - Changed out-of-range `Node.MemberAt` and `Node.ElementAt` calls (`yamlview/view.go`) to return zero values instead of panicking, matching [CONTRACT.md](CONTRACT.md).
  - Fixed pure-Go fast-path parity (`yamlview/fastparse.go`) by bailing out on over-indented leading blank lines before block scalar content and enforcing `flowMinCol` minimum indentation across multiline flow collections and quoted scalars.
  - Fixed parser worker-pool slice resubmission (`yamlview/internal/parser/parser.go`) to honor caller `ctx` so canceled requests do not block indefinitely under pool saturation.
- `yamlvalue`:
  - Added source-position detection for YAML non-specific `!` tags (`yamlvalue/project.go`) so `RejectExplicitTags: true` rejects `!`-tagged nodes without rejecting quoted `"!"`, and graph-mode scalar values (`! on`, `! 123`) project as strings matching `YAMLToJSONStrict`, while preserving the pinned mapping-key contract (`mapping-key-reject-! on`) and allocation budget.
  - Fixed `strictScalarSlow` (`yamlvalue/fields.go`) to preserve multiline untagged plain scalars verbatim and wrap single-line scalars as mapping values so newlines and document markers (`---` / `...`) are never folded, truncated, or misparsed in graph mode.
  - Aligned `fastProjectFromView` implicit simple-key length limits (`yamlvalue/fastproject.go`) by falling back to `YAMLToJSONStrict` at 1,000+ bytes to enforce the 1,024-byte YAML limit.
- `schemacompile`:
  - Fixed `CompileValue` `float64`-to-`big.Rat` decimal precision (`schemacompile/compile.go`) using shortest decimal formatting (`strconv.FormatFloat(..., 'g', -1, 64)`).
  - Disabled cross-document `$defs` cache reuse when `\u` escapes or bound references are present, validated `%XX` percent-escapes in fast `$id` URI checks, and fell back to `jsonschema/v6` on duplicate `$defs` keys for last-key-wins parity.
- `schemavalidate`:
  - Aligned synthetic `DraftVersion == 0` schema handling (`schemavalidate/validate.go`) for `items` and `additionalItems` with `jsonschema/v6`.
- `schemaquery`:
  - Rejected boolean `false` schemas (including scalar children) in `SelectShapes`, restricted `closedAddl` checks to objects rather than arrays across stateless and `Prepared`/`Cursor` paths, preserved nested pure-union nodes in `Prepared.Lookup`/`Cursor.Nodes()`, pruned dead cyclic branches using finite discriminators before cyclic checks, preserved stateless DFS metadata ordering in `makeBranchSlab`, and enforced `Work`/`Depth` budgets at the entry of `Cursor.StepProperty` and `Cursor.StepItem`.

### Formal verification suite (`formal/tla/`)

- Added a full-codebase TLA+ specification and verification suite in [formal/tla/](formal/tla/README.md) covering all 9 public packages, `yamlview/internal/parser`, and end-to-end workspace/index coordination (19 TLA+ modules, 23 TLC configs including 7 historical `*_BugWitness.cfg` ablations, 3 Go-to-TLA+ NDJSON trace conformance validators, and 18 permanent Go regression tests in `formal/tla/findings_replay_test.go`).
- Standard `go test ./...` executes all 18 Go regression tests without requiring Java or TLA+ JARs; setting `TOOLKIT_REQUIRE_TLA=1` or running `go -C tools/devtool run . formal-tla` enforces full SANY, TLC, and NDJSON trace conformance checks and is wired as a mandatory CI job (`formal_tla`) verified by `Toolkit required`.

### Verification

- Verified with Go 1.27.3 across `go vet ./...`, `tools/devtool` vet and unit tests, `lint-repo` (141 active files), full `go test -race -count=1 ./...`, all 13 `consumer-stage` suites (1,158 assertions including `index --race`, `workspace --race`, `yamlvalue --race`, `schemaquery --race`, and `properties`), 12 affected CI behavior ablations, and the full `TOOLKIT_REQUIRE_TLA=1` TLA+ suite (19/19 SANY, 23/23 TLC configs including 24.88M-state `ToolkitCoordinatorE2E` and `WorkspaceQueues_Fairness`, and 380-step NDJSON trace conformance).

## Integration requirements and boundaries

- Go 1.27.3; full fault-tolerant YAML fallback requires CGO and a C compiler for the target platform (`CGO_ENABLED=1`). Pure-Go builds (`CGO_ENABLED=0` or `-tags purego`) compile without CGO and serve well-formed YAML through the pure-Go fast path.
- Native verification platforms: Linux amd64/arm64, macOS amd64/arm64 and Windows amd64.
- The library provides no standalone LSP, Zed extension, Argo-specific rules, schema registry or cluster access.
- Publishing a tag does not upgrade downstream plugins. Each records its actual implementation commit and contract in `contracts/toolkit.lock.json`; see [Argo consumers](README.md#argo-consumers).
- Vendoring must retain the grammar's tree-sitter headers, the go-tree-sitter native include and source directories, and third-party licenses and provenance.

## Relationship between releases and ongoing development

Published tags and releases keep their original contents. Later changes on `main` do not enter `v0.0.1-alpha.6`, and they do not claim that newer tests were run against this tag. The release workflow creates a release only after full main-branch acceptance, only while the accepted commit is still the remote `main`, and only when the tag is unused; existing releases are never overwritten.

A new version must update `VERSION` and this file explicitly and run the current acceptance process in [DEVELOPMENT.md](DEVELOPMENT.md). This project is still alpha; the public interface is not yet stable.
