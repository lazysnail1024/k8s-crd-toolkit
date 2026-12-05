# Lessons Learned

This document records root causes of issues observed during development and
fault-injection testing, the defenses currently enforced in code, and their
executable regression entry points. Synthetic thresholds in tests are
reproducible experimental guards, not latency guarantees for arbitrary
workspaces. See [architecture.md](architecture.md) for package ownership and
[tests/README.md](../tests/README.md) for verification commands.

## Small Result Limits Do Not Bound Traversal Work

- **Issue**: Limiting only returned items in `SymbolsWithPrefix` can still scan
  an entire scope under a single read lock without honoring outer request
  cancellation.
- **Root cause**: Result capacity, traversal work, and lock-hold duration are
  distinct limits; low-hit or zero-hit queries still inspect every file and
  symbol.
- **Defense**: `SymbolsWithPrefixContext` bounds result count and file/symbol
  visits separately, releases the read lock every 128 visits, matches and sorts
  outside the lock, checks context cancellation, and rejects results if the
  queried scope generation changes.
- **Regression**: [`tests/consumer/index_context.go`](../tests/consumer/index_context.go),
  `go test -race -count=1 ./index`, and ablations `index-query-budget`,
  `index-query-files`, and `index-query-scope`.

## Reference-Only Files Should Not Require Synthetic Owners

- **Issue**: Requiring every reference to attach to a declared symbol forced
  reference-only YAML files to invent artificial symbols.
- **Root cause**: Coupling domain parent-child structure into the generic index
  blurred ownership boundaries.
- **Defense**: [`index.Facts`](../index/types.go) stores flat symbols and
  references and accepts reference-only files directly.
- **Regression**: reference-only cases in [`tests/consumer/relations.go`](../tests/consumer/relations.go).

## Helper Functions Alone Do Not Eliminate Duplicate Lifecycle State

- **Issue**: With only a pending `Queue`, consumers duplicated running sets,
  overflow queues, scan passes, open-buffer byte counters, and summary reuse
  state.
- **Root cause**: Shared helpers without clear state ownership left lifecycle
  bookkeeping split across callers.
- **Defense**: `WorkQueue` owns execution reservations and follow-up
  notifications, `Membership` owns scan-pass reconciliation state,
  `Documents.OpenBytes` tracks open buffer bytes, and `Index.Reuse` restores
  same-scope summaries without re-copying.
- **Regression**: [`tests/consumer/workqueue.go`](../tests/consumer/workqueue.go),
  [`tests/consumer/reuse.go`](../tests/consumer/reuse.go), and
  [`tests/consumer/workspace.go`](../tests/consumer/workspace.go).

## Simpler Code Can Silently Break Allocation or Priority Bounds

- **Issue**: Collect-all-sort-truncate returns identical top-K results while
  making temporary allocations scale with total matches; a single scanner
  cursor enumerates all files while starving the active directory behind large
  background trees.
- **Root cause**: Output correctness alone does not verify bounded allocations
  or priority fairness.
- **Defense**: Bounded heap in [`index/query.go`](../index/query.go), active
  plus paused cursor in [`workspace/scanner.go`](../workspace/scanner.go), and
  per-tier linked queues in [`workspace/queue.go`](../workspace/queue.go).
- **Regression**: [`tests/consumer/index.go`](../tests/consumer/index.go),
  [`tests/consumer/workspace.go`](../tests/consumer/workspace.go),
  [`tests/consumer/coordination.go`](../tests/consumer/coordination.go), and
  `devtool consumer-stage --stage probes`.

## Native Callback Handles Can Pin Caller Contexts After Close

- **Issue**: `go-tree-sitter` v0.25.0 `ParseWithOptions` progress callbacks can
  retain captured Go contexts even after closing the parser and tree.
- **Root cause**: Native object cleanup and Go callback handle lifetimes differ.
- **Defense**: [`yamlview/internal/parser/parser.go`](../yamlview/internal/parser/parser.go)
  uses plain `Parse` with 10 ms native timeout slices across two OS-thread
  workers, checking cancellation between slices and releasing native resources
  before returning.
- **Regression**: [`tests/consumer/retention.go`](../tests/consumer/retention.go),
  [`tests/consumer/resume.go`](../tests/consumer/resume.go), and ablations
  `retention` and `resources`.

## Fixed Scanner Serialization Buffers Must Check Every Write

- **Issue**: Upstream `tree-sitter-yaml` serialization could write 4 bytes at
  offset 1,022 into the 1,024-byte ABI buffer and trip a Tree-sitter assertion.
- **Root cause**: Checking only the start offset missed multi-byte writes.
- **Defense**: Local LEB128 bounded-scanner patch documented in
  [`yamlview/internal/parser/grammar/README.md`](../yamlview/internal/parser/grammar/README.md),
  paired with the 256-level semantic depth guard.
- **Regression**: [`tests/consumer/budget.go`](../tests/consumer/budget.go) and
  the `budget` ablation.

## Short Substring Summaries Can Pin Full Source Buffers

- **Issue**: Short symbol names sliced from large YAML documents retain the
  entire backing string array in Go memory.
- **Root cause**: String slicing shares underlying memory unless explicitly
  cloned.
- **Defense**: `Index.Begin` and `cloneFacts` in [`index/facts.go`](../index/facts.go)
  clone stored strings and copy mutable slices.
- **Regression**: [`tests/consumer/index.go`](../tests/consumer/index.go) and
  the `index-retention` ablation.

## Local Builds Do Not Prove Reproducible Source Delivery

- **Issue**: Line-ending conversion, ZIP metadata differences, and `go mod
  vendor` omitting C includes/headers cause packaged sources to diverge from
  local working trees.
- **Root cause**: A local build succeeds whenever files happen to exist on disk,
  not when the delivered module archive is self-contained and deterministic.
- **Defense**: `tools/devtool` `snapshot` writes deterministic `ZIP_STORED`
  archives with fixed Unix mode `0100644`, DOS timestamp `1980-01-01 00:00:00`,
  and sorted POSIX paths, verified against Git commit blobs; `delivery` builds
  and executes the consumer from a fresh empty `GOMODCACHE` and offline
  `file:///` proxy with no `replace` and a negative zip-tamper control.
- **Regression**: `devtool snapshot --source-commit HEAD`, `devtool delivery`,
  and `devtool native-consumer`.

## Effective Values Are Not Always Independently Editable

- **Issue**: Values expanded through YAML anchors/aliases or merge keys can be
  semantically valid without pointing to a single independently editable scalar.
- **Root cause**: Effective value evaluation and source edit provenance have
  different invariants.
- **Defense**: `yamlvalue` classifies origins as `exact`, `derived`, or
  `ambiguous` and exposes shared anchor spans so consumers avoid unsafe scalar
  edits.
- **Regression**: [`tests/consumer/yamlvalue.go`](../tests/consumer/yamlvalue.go)
  and the `yamlvalue-origin` ablation.

## Schema Queries Must Reuse the Active Compiled Validator Graph

- **Issue**: Traversing raw JSON Schema independently from the active validator
  diverged on `$ref`, combinators, and candidate acceptance.
- **Root cause**: Two schema interpreters drifted in edge semantics.
- **Defense**: `schemaquery` queries the caller's compiled `jsonschema/v6`
  graph directly and validates finite candidates with the same validator.
- **Regression**: [`tests/consumer/schemaquery.go`](../tests/consumer/schemaquery.go)
  and the `schemaquery-validation` ablation.

## Truncating Before Filtering Drops Relevant Candidates

- **Issue**: Truncating global symbol results before filtering by consumer kind
  or namespace hid relevant targets behind unrelated resources.
- **Root cause**: Applying the result cap prior to prefix filtering.
- **Defense**: `SymbolsWithPrefix` and `SymbolsWithPrefixContext` filter by
  consumer-encoded key prefix before applying the result limit.
- **Regression**: [`tests/consumer/index_prefix.go`](../tests/consumer/index_prefix.go)
  and the `index-prefix` ablation.

## Correct Spans Still Need Bounded Repeated-Decode Cost

- **Issue**: Repeatedly decoding large trailing ASCII comment blocks during
  strict projection wasted allocations even for tiny YAML payloads.
- **Root cause**: Passing the full document span to the strict decoder whenever
  trailing comments were present, while naive trimming risked dropping
  non-ASCII line breaks or invalid tab gaps.
- **Defense**: `Document.ContentSpan` omits only confirmed trailing ASCII
  printable comments with safe gaps and preserves full spans for tabs,
  non-ASCII bytes, and illegal control characters.
- **Regression**: [`tests/consumer/yamlvalue_comments.go`](../tests/consumer/yamlvalue_comments.go)
  and ablations `yamlvalue-comment-input`, `yamlvalue-comment-characters`, and
  `yamlvalue-comment-tabs`.

## Subprocess Failure Alone Does Not Prove Behavioral Detection

- **Issue**: Checking only exit codes can mistake missing tools, build errors,
  stale reports, or malformed JSON for a killed ablation mutation.
- **Root cause**: Weak assertions that fail to verify clean build, strict
  boolean JSON output, and the specific expected assertion turning `false`.
- **Defense**: `tools/devtool` writes an incomplete failure report before
  running, parses strict unique string-to-bool JSON maps, and requires every
  ablation variant to compile cleanly (`buildSucceeded: true`), exit `1`, and
  flip its named behavior assertion from `true` (baseline) to `false` (variant).

## Editing Native C Includes Can Hit a Stale CGO Build Cache

- **Issue**: Modifying `#include`d `.inc` or `.h` files under `yamlview/` did
  not automatically invalidate Go's CGO package cache.
- **Root cause**: Go's build cache action ID did not hash arbitrary C include
  files outside normal Go package tracking.
- **Defense**: `devtool consumer-stage`, `devtool ablate`, and `devtool
  downstream` hash all `.inc`/`.h`/`.c` files under `yamlview/` and append
  `-DTOOLKIT_NATIVE_INPUTS_SHA256=<digest>` to `CGO_CFLAGS` while preserving
  default compiler flags.
- **Regression**: `go -C tools/devtool run . ablate budget`.
