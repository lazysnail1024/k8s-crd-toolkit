# k8s-crd-toolkit

[![Native public consumer](https://github.com/lazysnail1024/k8s-crd-toolkit/actions/workflows/native.yml/badge.svg)](https://github.com/lazysnail1024/k8s-crd-toolkit/actions/workflows/native.yml)
[![Release](https://img.shields.io/github/v/release/lazysnail1024/k8s-crd-toolkit?include_prereleases)](https://github.com/lazysnail1024/k8s-crd-toolkit/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A reusable Go core library for building static-analysis tools and Language Server Protocol (LSP) servers over Kubernetes CRD YAML.

`k8s-crd-toolkit` provides immutable UTF-8/UTF-16 text snapshots, fault-tolerant Tree-sitter YAML CSTs, strict alias/merge value projection with edit provenance, compiled JSON Schema queries, atomic verified edits, incremental bounded symbol indexing, and resumable workspace discovery—with zero Argo, LSP, editor, or Kubernetes cluster coupling.

## Public Packages

| Package | Input -> Output | Guarantees & Boundaries |
| --- | --- | --- |
| `source` | URI, revision, UTF-8 text -> immutable `Snapshot` | Exact UTF-8 byte spans <-> UTF-16 positions, CRLF/BOM preservation, atomic sequential changes; zero I/O. |
| `yamlview` | `context.Context`, `Snapshot` -> multi-document `View` | Fault-tolerant Tree-sitter YAML CST preserving duplicate keys, aliases, damage flags, and syntax issues, with zero-allocation indexed child accessors (`MemberCount`/`MemberAt`/`ElementCount`/`ElementAt`); 5 MiB / 256 depth / 2,000 doc hard limits; 10 ms cancellable native slices. |
| `yamlvalue` | Single-document `View`, `Snapshot`, budget -> effective values | Direct CST projection for ordinary documents and bounded alias/merge projection classifying every value origin as `exact`, `derived`, or `ambiguous`, plus shared-anchor spans so callers avoid unsafe edits. |
| `schemaquery` | Compiled `jsonschema/v6` graph, path, value -> metadata & candidates | Bounded queries (`Lookup`, `Values`, `AllowsKey`, `Type`, `Properties`, pointer-grouped `SelectShapes`) plus immutable `Prepared` / `Cursor` incremental stepping without re-traversing from root. |
| `schemacompile` | Raw JSON Schema bytes or decoded JSON value -> `*jsonschema.Schema` | Single-pass Draft 2020-12 compiler (`Compile`, `CompileWithOptions`, `CompileValue`, `Cache`) with exact `jsonschema/v6` JSON Pointer `Location`s, optional prefix-indexed inline subtree dedup, and offline Draft 2020-12 fallback. |
| `schemavalidate` | Compiled `*jsonschema.Schema`, value -> bool / error | Zero-allocation fast boolean validation (`Valid`, `ValidMemo`, `Validate`, `ValidateMemo`) with cross-branch subtree memoization (`Memo`) and transparent fallback to `(*jsonschema.Schema).Validate`. |
| `edit` | Base `Snapshot`, next revision, `Plan` -> verified `Snapshot` | Validates base revision, UTF-8 boundaries, `ExpectedText`, and non-overlap before applying replacements in one linear pass; never writes disk. |
| `index` | URI, scope, revision, `Facts` -> queries & affected URIs | Single-use tickets (`Begin`/`Commit`/`Reuse`/`Remove`), cloned strings (no source buffer pinning), and cancellable, lock-releasing, work-bounded `SymbolsWithPrefixContext`. |
| `workspace` | Open buffers, read tickets, roots -> scheduled work & candidates | Authoritative `Documents`, weighted `8:4:1` `Queue`/`WorkQueue`, scan-pass `Membership`, and resumable symlink-safe `Scanner` (read-only directory enumeration). |

## API Showcase

```go
package main

import (
	"context"
	"fmt"

	"github.com/lazysnail1024/k8s-crd-toolkit/edit"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
)

func main() {
	snap, err := source.New("file:///example.yaml", 1, "apiVersion: v1\nkind: ConfigMap\n")
	if err != nil {
		panic(err)
	}
	view, err := yamlview.Parse(context.Background(), snap)
	if err != nil {
		panic(err)
	}
	next, err := edit.Apply(snap, 2, edit.Plan{
		BaseRevision: snap.Revision(),
		Replacements: []edit.Replacement{{
			Span:         source.Span{Start: 21, End: 30},
			ExpectedText: "ConfigMap",
			NewText:      "Secret",
		}},
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("docs=%d issues=%d updated=%q\n", len(view.Documents()), len(view.Issues()), next.Text())
}
```

Requires **Go 1.27.3**, `CGO_ENABLED=1`, and a native C compiler (for the embedded Tree-sitter YAML grammar; a pure-Go fallback builds with `CGO_ENABLED=0` or `-tags purego`). Exact public signatures, cancellation semantics, and budgets are specified in [CONTRACT.md](CONTRACT.md) (current contract `toolkit-design-8`, release `v0.0.1-alpha.6`).

## Design Guarantees

- **Strict library isolation (AST-enforced in CI):** none of the nine public packages import `net/*`, `os/exec`, LSP libraries, or product-specific tokens; no public package calls filesystem-writing OS APIs; only `workspace/scanner*.go` performs read-only directory traversal.
- **Bounded native execution:** `yamlview` lazily starts at most two private OS-thread-pinned parser workers, slices native parsing in 10 ms increments, honors cancellation cleanly, and retains zero caller text or contexts when idle.
- **Verified across 5 native platforms:** CI runs independent native Go module consumers and fuzz seeds on Linux amd64/arm64, macOS amd64/arm64, and Windows amd64, plus Linux `-race` checks, 35 behavior ablations, offline empty-cache delivery, property checks, Go mutation fuzzing, and pinned downstream LSP suites.

## Argo consumers

| Repository | Role |
| --- | --- |
| [`lazysnail1024/argocd-lsp`](https://github.com/lazysnail1024/argocd-lsp) | Standalone Argo CD language server & CLI (pins toolkit in `contracts/toolkit.lock.json`) |
| [`lazysnail1024/argo-workflows-lsp`](https://github.com/lazysnail1024/argo-workflows-lsp) | Standalone Argo Workflows language server & CLI (pins toolkit in `contracts/toolkit.lock.json`) |
| [`lazysnail1024/zed-argocd`](https://github.com/lazysnail1024/zed-argocd) | Zed Rust/WASM extension & installer for Argo CD |
| [`lazysnail1024/zed-argo-workflows`](https://github.com/lazysnail1024/zed-argo-workflows) | Zed Rust/WASM extension & installer for Argo Workflows |

Each consumer pins an immutable module version and hash-checked contract snapshot independently; changes on `main` here never silently upgrade downstream servers.

## Documentation & License

- [Public API contract (`toolkit-design-8`)](CONTRACT.md)
- [Contributor build, lint & test guide](DEVELOPMENT.md)
- [Release notes (`v0.0.1-alpha.6`)](RELEASE_NOTES.md)
- [Formal TLA+ verification suite](formal/tla/README.md)
- [Embedded YAML grammar provenance & bounded-scanner patch](yamlview/internal/parser/grammar/README.md)

First-party code and documentation are licensed under [MIT](LICENSE). Third-party Go dependencies (`go-tree-sitter`, `jsonschema/v6`, `yaml.v3`, `sigs.k8s.io/yaml`) and the embedded `tree-sitter-yaml` grammar retain their upstream licenses.
