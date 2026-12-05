# Documentation Index

This directory documents the current runtime architecture, integration
boundaries, and regression lessons for `k8s-crd-toolkit`.

| Document | Scope |
| --- | --- |
| [Architecture and Isolation Boundaries](architecture.md) | Package ownership, state lifecycles, bounded scheduling, and downstream LSP consumer isolation |
| [Lessons Learned](lessons-learned.md) | Root causes of reproduced issues, active defenses, and regression entry points |
| [Public API Contract](../CONTRACT.md) | Authoritative Go signatures, invariants, error semantics, and resource budgets (byte-verified by consumers) |
| [Development Guide](../DEVELOPMENT.md) | Local builds, targeted verification, dependency upgrades, and release maintenance |
| [Verification Guide](../tests/README.md) | Independent Go consumers, five-platform CI, ablations, fuzzing, and offline delivery checks |
| [Alpha Release Notes](../RELEASE_NOTES.md) | Scope of the release tag named by `VERSION` versus ongoing `main` work |

Installation, compiler requirements, current version, and licensing are in the
repository [README](../README.md). Grammar provenance, patches, and license
notices live in [yamlview/internal/parser/grammar/README.md](../yamlview/internal/parser/grammar/README.md)
and are shipped as part of the module source tree.

Active machine contracts maintained alongside `tools/devtool`:

- [`tests/native-contract.json`](../tests/native-contract.json): exact assertion inventory across all 12 native consumer stages (including Windows symlink privilege alternatives).
- [`tests/property-contract.json`](../tests/property-contract.json): exact assertion inventory for the 16-seed deterministic property suite.
- [`tests/downstream-pins.json`](../tests/downstream-pins.json): immutable pure-Go LSP consumer pins (`argocd-lsp` and `argo-workflows-lsp`) verified against candidate runtime bytes.

Generated reports belong in the ignored `artifacts/` directory and are never
committed.
