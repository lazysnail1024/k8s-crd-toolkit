# Architecture and Isolation Boundaries

`k8s-crd-toolkit` provides immutable text snapshots, fault-tolerant YAML
structure, strict effective YAML values, compiled JSON Schema queries, checked
atomic edits, incremental summary indexing, and bounded workspace scheduling.
Callers supply text, paths, and opaque keys; Argo resource identification,
reference semantics, diagnostics, and LSP protocol handling remain in each
consumer. Exact public signatures and invariants are specified in
[CONTRACT.md](../CONTRACT.md).

## Packages and State Ownership

| Package | Input -> Output | State and Dependencies |
| --- | --- | --- |
| [`source`](../source/snapshot.go) | URI, revision, UTF-8 text -> immutable `Snapshot`; byte offset <-> UTF-16 position | Holds text and line index; performs no filesystem I/O and never interprets URIs |
| [`yamlview`](../yamlview/view.go) | `context.Context`, `Snapshot` -> multi-document `View`, structural nodes, raw spans, syntax issues | Pure Go view; depends on `source` and internal parser; `Node.Raw` may share backing input storage |
| [`yamlview/internal/parser`](../yamlview/internal/parser/parser.go) | Snapshot bytes -> copied Go structural nodes | Lazily starts two OS-thread-pinned workers for process lifetime; each call owns its parser/input and cleans up before returning; links vendored grammar via CGO |
| [`yamlvalue`](../yamlvalue/project.go) | Single-document view, snapshot, budget, tag policy -> strict effective values, origins, shared anchors, caller-selected root field hints | Reuses `yaml.v3` and `sigs.k8s.io/yaml`; temporary graphs discarded on return; depends on `source` and `yamlview` |
| [`schemaquery`](../schemaquery/query.go) | Compiled `jsonschema/v6` graph, path, current value, budget -> metadata, types, finite candidates, or explicit unsupported error | Stateless; caller owns compiled schema and immutable values |
| [`edit`](../edit/plan.go) | Base snapshot, next revision, replacement plan -> verified new `Snapshot` | Stateless; depends on `source`; never writes files on disk |
| [`index`](../index/index.go) | URI, scope, revision, `Facts` -> query results and directly affected URIs | Per-file entries, scope state, definitions, reverse dependencies, capacity counters; never retains full source text or YAML trees |
| [`workspace.Documents`](../workspace/documents.go) | Accepted editor text or ticketed disk reads -> `Snapshot` | Open buffers, read tickets, internal revisions, `OpenBytes`; closed files are never cached |
| [`workspace.Queue`](../workspace/queue.go) | URI, priority -> pending notifications | Bounded pending set and three priority queues (`Current`, `Related`, `Background`); no execution tracking after `Pop` |
| [`workspace.WorkQueue`](../workspace/workqueue.go) | URI, priority -> `WorkTicket` -> completion | Tracks ready, overflow, running, and in-flight follow-up notifications; spawns no worker goroutines |
| [`workspace.Membership`](../workspace/membership.go) | Scan pass, file observations -> missing-file deletion eligibility | Current pass state only; consumers retain the file table and per-entry `Observation` values |
| [`workspace.Scanner`](../workspace/scanner.go) | Roots, filter policy, work budget -> candidate paths, issues, completion status | Pending directories, seen directory identities, active and paused cursors; serial caller; never reads file contents |

`Index`, `Documents`, `Queue`, `WorkQueue`, and `Membership` synchronize their
own internal state; consumers still synchronize multi-component transitions.
`Scanner` is driven serially by a single owner. Beyond the two internal native
parser workers, the toolkit starts no background analysis workers, file
watchers, retry timers, config loaders, or Kubernetes clients.

## Text, YAML, Schema Queries, and Edits

### `source`: Coordinates and Revisions

`Span` is a half-open UTF-8 byte interval within a single snapshot. `Position`
uses zero-based lines and UTF-16 code-unit columns. Conversions reject interior
UTF-8 bytes, split UTF-16 surrogate pairs, and mid-CRLF offsets, while keeping
BOM bytes intact. `Snapshot.Apply` applies sequential `Change` items atomically
against the evolving text and rejects invalid revisions or ranges without
mutating the base snapshot. `source.Revision` is an internal monotonic input
identity separate from LSP client document versions.

### `yamlview`: Fault-Tolerant Structure

[`View`](../yamlview/view.go) records document boundaries, ordered mapping
members (preserving duplicate keys), sequences, scalars, unexpanded aliases,
damage flags, and syntax issues. Top-level `---` markers act as recovery
boundaries. Hard limits bound inputs to 5 MiB, nesting depth to 256, and
documents to 2,000.

The internal parser runs native Tree-sitter parsing in 10 ms slices across two
reused OS-thread-pinned workers, resetting and checking the thread-local
scanner serialization budget on every slice. Cancellation before admission
avoids native work; admitted calls finish per-call native cleanup before
returning, and idle workers retain no caller text or contexts.

`Document.ContentSpan(snapshot)` trims confirmed trailing ASCII printable
comments (stopping before semantic tokens, tabs, non-ASCII characters, or
illegal control bytes) while keeping original spans, UTF-16 positions, and
input byte accounting unchanged.

### `yamlvalue`: Effective Values and Provenance

[`yamlvalue/project.go`](../yamlvalue/project.go) projects one parsed document
into strict effective values with bounded alias/merge expansion, recording
`exact`, `derived`, and `ambiguous` value origins alongside shared anchors and
optional caller-selected root field hints. It decodes only `ContentSpan` to
avoid re-scanning large trailing ASCII comments while delegating non-ASCII,
tab-containing, and control-character inputs to the full strict decoder.

### `schemaquery`: Compiled Graph Queries

[`schemaquery/query.go`](../schemaquery/query.go) inspects caller-compiled
`jsonschema/v6` graphs under a bounded work budget (`Lookup`, `Values`,
`AllowsKey`, `Type`, `SelectShapes`). Finite candidates are re-validated
against the compiled validator, `oneOf` preserves exact single-branch rules,
and unsupported dynamic/conditional shapes return `ErrUnsupported` explicitly.

### `edit`: Atomic Same-Snapshot Plans

[`edit/plan.go`](../edit/plan.go) validates base revision, `ExpectedText`,
UTF-8 boundaries, and non-overlap across all replacements before applying them
in a single linear pass. Multiple insertions at the same offset or insertions
inside replacement spans are rejected; boundary insertions are allowed.

## Incremental Indexing (`index`)

[`Facts`](../index/types.go) stores flat `Symbols`, positioned `References`,
position-free `Dependencies`, and a `SemanticDigest`. Files may be
reference-only. `Limits` bounds files, symbols, references+dependencies, and
logical string bytes. `Commit` clones strings and containers so short symbol
names never pin large source buffers in memory.

Ticket lifecycle (`index.go`):
1. `Begin(uri, scope, revision)` immediately withdraws stale navigation
   locations and issues a single-use `Ticket` while retaining the previous
   summary internally for semantic diffing.
2. `Commit(ticket, facts)` accepts only the latest unconsumed ticket for that
   URI and instance, returning sorted, deduplicated `Affected` URIs.
3. Invalid facts or capacity errors leave the ticket unconsumed so callers can
   recover.
4. `Reuse(ticket)` restores the previous same-scope summary without recomputing
   facts when the caller proves input bytes and configuration are unchanged.
5. `Remove(uri)` revokes active tickets and releases summaries and quotas.

`SymbolsWithPrefix` filters by opaque consumer-encoded key prefix before
applying result limits via a bounded heap. Interactive paths use
[`SymbolsWithPrefixContext`](../index/query_context.go), which enforces
separate result and work budgets (releasing the read lock every 128 visits),
checks context cancellation, verifies scope generation stability, and returns
`Complete=false` with empty items on budget exhaustion, cancellation, or
concurrent scope mutation.

## Workspace Input and Scheduling (`workspace`)

- `Documents`: open buffers are authoritative (`Open` invalidates pending disk
  reads and tracks `OpenBytes`). Disk reads require `BeginRead` -> caller I/O
  -> `PublishRead` (or `DiscardRead` on failure/cancellation). `Close` drops
  buffer text without caching disk contents.
- `Queue` and `WorkQueue`: coalesce pending notifications by URI, keep the
  highest priority, and serve `Current`, `Related`, and `Background` queues in
  an `8:4:1` ratio (FIFO within each tier). `WorkQueue` separates ready and
  overflow capacity, enforces single-flight execution per URI via `WorkTicket`,
  and preserves in-flight follow-up notifications.
- `Membership`: authorizes deletion candidates via `pass.Missing(observation)`
  only after a complete, uncancelled, current scan pass finishes cleanly.
- `Scanner`: normalizes roots lazily, enumerates bounded batches (1..4,096 work
  units), prioritizes related directories via `Prioritize` while pausing at
  most one background cursor, refuses symlink traversal, and reports explicit
  completion status.

## Downstream LSP Consumers and Isolation

The two Argo language servers compile `k8s-crd-toolkit` independently into
their own binaries with zero shared runtime processes, caches, or cross-server
dependencies:

| Consumer Repository | Role | Dependency Pin File |
| --- | --- | --- |
| [argocd-lsp](https://github.com/lazysnail1024/argocd-lsp) | Standalone Argo CD CLI and LSP server | [`contracts/toolkit.lock.json`](https://github.com/lazysnail1024/argocd-lsp/blob/main/contracts/toolkit.lock.json) |
| [argo-workflows-lsp](https://github.com/lazysnail1024/argo-workflows-lsp) | Standalone Argo Workflows CLI and LSP server | [`contracts/toolkit.lock.json`](https://github.com/lazysnail1024/argo-workflows-lsp/blob/main/contracts/toolkit.lock.json) |

Their corresponding Zed editor adapters live in independent Rust repositories
([zed-argocd](https://github.com/lazysnail1024/zed-argocd) and
[zed-argo-workflows](https://github.com/lazysnail1024/zed-argo-workflows)).

Each LSP server commits its exact toolkit contract snapshot, SHA-256 lock
manifest, `go.sum`, and vendored runtime + native C/header files. Updating this
repository or publishing a new tag never silently upgrades either LSP server.
Downstream compatibility verification in this repository injects candidate
runtime bytes into isolated checkouts of the immutable commits pinned in
[`tests/downstream-pins.json`](../tests/downstream-pins.json), confirms
compiler inputs resolve strictly inside `vendor/`, builds each server, and runs
its pure-Go `./tests/e2e/...` suite.

## Verification and Alpha Release Gate

This repository delivers Go module source tags (no standalone LSP binary).
`VERSION` names the current alpha release (`0.0.1-alpha.2`, contract
`toolkit-design-6`).

- [`.github/workflows/native.yml`](../.github/workflows/native.yml) runs all
  verification in pure Go (`go -C tools/devtool run . <subcommand>`):
  five-platform native module consumers and fuzz seed replay, plus Linux `go
  vet`, `-race` checks, probes, all 35 buildable behavior ablations, offline
  empty-cache delivery, deterministic properties, Go mutation fuzzing, and
  pinned downstream LSP verification.
- `Toolkit required` checks that all upstream jobs succeeded and validates
  fresh same-commit `report.json` outputs across all five native platforms and
  all Linux lanes.
- The `release` job runs only after `Toolkit required` passes on `main`,
  confirms the commit is still remote `main`, leaves existing releases
  untouched, and refuses to overwrite an existing tag without a release.
