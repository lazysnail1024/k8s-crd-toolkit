# Public Consumer Verification Guide

This guide documents all executable verification entry points for
`k8s-crd-toolkit`. Package responsibilities are described in
[docs/architecture.md](../docs/architecture.md) and regression defenses in
[docs/lessons-learned.md](../docs/lessons-learned.md). Run commands from the
repository root. Independent behavioral expectations live in `tests/consumer/*.go`
and are never derived dynamically from the code under test.

## Environment and Native Entry Point

Requirements: Go 1.27.3 (exact version in [`go.mod`](../go.mod)), a native C
compiler (`gcc` or `clang`), and a writable Go build cache. Set `GOWORK=off`,
`CGO_ENABLED=1`, and `GOTOOLCHAIN=local`. All verification, snapshot,
ablation, fuzz, delivery, and downstream drivers are implemented in pure Go in
the standalone standard-library module [`tools/devtool`](../tools/devtool/go.mod).

```sh
go -C tools/devtool run . fuzz-seeds --platform linux/amd64
go -C tools/devtool run . native-consumer --expected-platform linux/amd64 --source-commit "$(git rev-parse HEAD)"
```

Replace the platform with the actual native host: `linux/amd64`, `linux/arm64`,
`darwin/amd64`, `darwin/arm64`, or `windows/amd64`. Cross-compilation is
rejected. `--cc-version` optionally requires a compiler version substring, and
`--source-commit` verifies every packaged runtime file byte-for-byte against
the committed Git tree.

`native-consumer` builds a content-addressed local module proxy, resolves an
independent Go consumer with no `replace` directive, collects license notices,
and executes all 12 stages (`source`, `edit`, `yaml`, `yamlvalue`,
`schemaquery`, `audit`, `budget`, `retention`, `resume`, `resources`, `index`,
`workspace`), validating exact assertion inventories against
[`native-contract.json`](native-contract.json) (including the Windows symlink
privilege alternative).

## Focused Stage and Race Checks

| Stage | Primary Consumer Files | Verified Behavior |
| --- | --- | --- |
| `source`, `edit` | [`consumer/main.go`](consumer/main.go) | UTF-8/UTF-16/CRLF coordinates, sequential edits, base revision, expected-text and overlap checks |
| `yaml`, `audit` | [`consumer/yaml.go`](consumer/yaml.go), [`consumer/audit.go`](consumer/audit.go) | YAML structure, damage recovery, duplicate keys, unexpanded aliases/merges, spans |
| `yamlvalue` | [`consumer/yamlvalue.go`](consumer/yamlvalue.go), [`consumer/yamlvalue_comments.go`](consumer/yamlvalue_comments.go), [`consumer/yamlvalue_keys.go`](consumer/yamlvalue_keys.go) | Strict effective values, origins, shared anchors, tag policy, budgets, trailing comment spans and allocations |
| `schemaquery` | [`consumer/schemaquery.go`](consumer/schemaquery.go) | Compiled `jsonschema/v6` lookup, refs, combinators, sibling constraints, `oneOf`, budgets, unsupported shapes |
| `budget`, `resume` | [`consumer/budget.go`](consumer/budget.go), [`consumer/resume.go`](consumer/resume.go) | Input/document/depth limits, scanner serialization, sliced resume, cancellation |
| `retention`, `resources` | [`consumer/retention.go`](consumer/retention.go), [`consumer/main.go`](consumer/main.go) | Context release after success/error/cancel, native resource cleanup, process RSS growth |
| `index` | [`consumer/index.go`](consumer/index.go), [`consumer/index_context.go`](consumer/index_context.go), [`consumer/index_prefix.go`](consumer/index_prefix.go), [`consumer/relations.go`](consumer/relations.go), [`consumer/reuse.go`](consumer/reuse.go) | Tickets, missing targets, ambiguity, semantic vs location invalidation, prefix filtering, context work budgets, memory ownership |
| `workspace` | [`consumer/workspace.go`](consumer/workspace.go), [`consumer/coordination.go`](consumer/coordination.go), [`consumer/workqueue.go`](consumer/workqueue.go) | Open buffers, disk read tickets, priority fairness, work reservations, scanner promotion, reconciliation |
| `probes` | [`probes/index-query/main.go`](probes/index-query/main.go), [`probes/index-scope/main.go`](probes/index-scope/main.go) | Large-scope bounded query correctness/allocations and pending-file state query invariants |

```sh
go vet ./...
go -C tools/devtool vet ./...
go test -race -count=1 ./index
go -C tools/devtool run . consumer-stage --stage index --race
go -C tools/devtool run . consumer-stage --stage workspace --race
go -C tools/devtool run . consumer-stage --stage probes
```

`consumer-stage` hashes all `.inc`/`.h`/`.c` files under `yamlview/` and
appends `-DTOOLKIT_NATIVE_INPUTS_SHA256=<digest>` to effective `CGO_CFLAGS` so
native include edits always recompile cleanly.

## Registered Behavior Ablations

```sh
go -C tools/devtool run . ablate
go -C tools/devtool run . ablate budget index-query-budget yamlvalue-comment-input
```

`ablate` first runs each affected suite against the unmodified baseline and
requires the named assertion to pass, then applies each of the 35 registered
runtime mutations in an isolated temporary copy of the repository. A variant
counts as killed only when the mutated toolkit compiles cleanly, the consumer
exits `1` without runner errors, and the exact named behavior assertion flips
to `false`.

## Offline Source Snapshot and Empty-Cache Delivery

```sh
go -C tools/devtool run . snapshot --source-commit "$(git rev-parse HEAD)" --output artifacts/module-proxy
go -C tools/devtool run . delivery --output artifacts/delivery
```

`snapshot` builds a deterministic `ZIP_STORED` module archive (`create_system=3`,
mode `0100644`, DOS timestamp `1980-01-01 00:00:00`, sorted POSIX paths) and
writes `manifest.json` with `sourceSHA256`, `contractSHA256`, and `zipSHA256`.

`delivery` seeds transitive dependency downloads in a disposable directory,
builds an offline `file:///` proxy containing only checked-in `go.sum` modules
plus the local snapshot, switches to a fresh empty `GOMODCACHE` with
`GOSUMDB=off` and no `replace`, verifies `go mod tidy`, `go mod verify`, and
all 9 delivery stages, asserts a negative zip-tamper control fails cleanly, and
verifies `go.mod` and `go.sum` remain unchanged.

## Deterministic Properties, Fuzz Seeds, and Mutation Fuzzing

```sh
go -C tools/devtool run . consumer-stage --stage properties
go -C tools/devtool run . fuzz-seeds --platform linux/amd64
go -C tools/devtool run . fuzz --seconds 60
```

- `properties` runs 16 deterministic seeds (12 sequential edits each) in
  [`consumer/properties.go`](consumer/properties.go) and checks exact inventory
  against [`property-contract.json`](property-contract.json).
- `fuzz-seeds` replays all 9 deterministic Go fuzz seeds (`FuzzCoordinates`: 4,
  `FuzzAtomicEdit`: 2, `FuzzParseRecovery`: 3) on the native host.
- `fuzz` runs bounded two-worker Go mutation fuzz campaigns (`-parallel=2`,
  `-fuzzminimizetime=30s`) across `FuzzCoordinates`, `FuzzAtomicEdit`, and
  `FuzzParseRecovery`, requiring exit `0` and strictly positive, monotonically
  increasing execution counts.

## Pinned Downstream LSP Consumers

```sh
go -C tools/devtool run . downstream --verify-controls --output artifacts/downstream
```

[`downstream-pins.json`](downstream-pins.json) pins immutable commits of
`argocd-lsp` and `argo-workflows-lsp`. For each consumer, `downstream` clones
at the exact pinned commit (optionally using `--checkout-cache <dir>` for
offline local clones), replaces `vendor/github.com/lazysnail1024/k8s-crd-toolkit/`
with candidate runtime bytes, checks via `go list -mod=vendor -deps -json` that
all compiler inputs resolve strictly inside `vendor/` and match candidate
SHA-256 digests, builds each server binary, runs `go test -mod=vendor -short
-count=1 ./tests/e2e/...`, and verifies the fresh E2E JSON reports. With
`--verify-controls`, it also verifies that missing or broken candidate files
are rejected.

## CI Execution and Evidence Gate

[`.github/workflows/native.yml`](../.github/workflows/native.yml) runs the full
pure-Go verification matrix:

| Job | Scope |
| --- | --- |
| `consumer` x 5 | Native `fuzz-seeds` + 12-stage `native-consumer` on `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64` |
| `index_regression` | `go vet`, `go test -race -count=1 ./index`, `index --race`, `workspace --race`, `probes`, and all 35 `ablate` mutations |
| `delivery_regression` | `snapshot --source-commit` + offline empty-cache `delivery` + clean `go.mod`/`go.sum` |
| `properties` | 16-seed deterministic property suite validated against `property-contract.json` |
| `fuzz` | Three two-worker mutation fuzz campaigns (`60s` on PR/push, `600s` on weekly schedule) |
| `downstream` | Pinned `argocd-lsp` and `argo-workflows-lsp` pure-Go E2E suites + tamper controls |
| `required` (`Toolkit required`) | Verifies all upstream job conclusions and fresh same-commit `report.json` outputs across all five native platforms and all Linux lanes |
| `release` | Runs only on `main` pushes after `Toolkit required` succeeds; publishes `v<VERSION>` if unused without ever overwriting existing releases |

All generated reports are written under the ignored `artifacts/` directory and
retained as CI workflow artifacts.
