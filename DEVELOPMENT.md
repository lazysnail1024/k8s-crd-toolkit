# Development and acceptance

This guide is the contributor entry point. [The verification guide](tests/README.md)
contains the maintained suite inventory, CI jobs, evidence checks, and failure
controls. [The architecture](docs/architecture.md) describes runtime ownership;
[CONTRACT.md](CONTRACT.md) defines the public API.

## Build and run a public consumer

Use the exact Go version in [go.mod](go.mod) and a native C compiler. Set
`GOWORK=off` and `CGO_ENABLED=1`; native verification additionally requires
`GOTOOLCHAIN=local`. All repository verification and delivery commands are
implemented in the standalone standard-library Go tool under `tools/devtool`
(keeping the root `go.mod` and `go.sum` strictly focused on runtime packages).

```sh
GOWORK=off CGO_ENABLED=1 go build ./...
go -C tools/devtool run . native-consumer --expected-platform linux/amd64
```

Replace the platform with the actual native host: `linux/amd64`, `linux/arm64`,
`darwin/amd64`, `darwin/arm64`, or `windows/amd64`. `native-consumer` builds an
independent consumer from a content-addressed local module proxy, with no local
`replace`. Add `--source-commit <full-commit-sha>` to require the packaged
runtime inputs (including its contract and grammar notices) to match that
commit byte-for-byte. Working-tree verification without this option does not
establish a committed source identity.

For a focused change, run the affected consumer stage, package race tests, and
registered behavior ablations:

```sh
go -C tools/devtool run . consumer-stage --stage index
go -C tools/devtool run . consumer-stage --stage index --race
go test -race -count=1 ./index
go -C tools/devtool run . ablate index-query-budget index-query-files index-query-scope
```

The complete native workflow also runs offline empty-cache source delivery,
deterministic property relations, mutation fuzzing, and pinned downstream LSP
acceptance. Their commands, output paths, and limits are maintained in
[tests/README.md](tests/README.md). A build failure, missing tool, or stale
report cannot stand in for a detected behavioral defect.

## Maintain a public API or native dependency

Update the implementation, its independent consumer expectations, and the
public contract together when behavior changes. Consumers retain byte-identical
contract snapshots and implementation locks; a documentation edit to
`CONTRACT.md` therefore requires deliberate compatibility handling. The
contract ID and a module version identify different things.

Preserve grammar provenance, license, patch, and all required C
includes/headers. Run `snapshot` and `delivery` checks whenever those inputs or
packaging rules change. A matching Go build alone does not prove that the
published module or vendored consumer contains the same native inputs.

The two Argo LSP servers upgrade independently. Their actual pins are
documented in [the consumer boundary table](docs/architecture.md#downstream-lsp-consumers-and-isolation).
`tests/downstream-pins.json` separately selects immutable test consumers; those
pins are test inputs, not necessarily the latest server release. Candidate
injection into an isolated downstream checkout does not update or publish
either server.

## Repeatable consumer upgrades

1. Compare the consumer's pinned contract with the proposed contract. State the
   behavior or measured benefit that justifies adoption, and define independent
   consumer expectations before implementation changes. Select an immutable
   toolkit commit; the contract ID, module version, and release tag are separate
   identities.
2. Verify that commit from an independent checkout with `GOWORK=off` and no
   local `replace`. Run `native-consumer --source-commit`, `delivery`, and the
   pinned `downstream` verifier below.
3. In each adopting consumer, explicitly update its implementation lock,
   contract snapshot, module sums, and vendor inputs together, including native
   support files. Verify the actual compiler inputs and binary metadata, then
   run that server's pure-Go CLI/LSP E2E suites. Preserve the previous pinned
   combination for rebuilding.
4. Record adoption only against the consumer commit that contains those inputs.
   Host acceptance and publication are separate steps with their own artifact
   identities and authorization.

```sh
go -C tools/devtool run . snapshot --source-commit "$(git rev-parse HEAD)" --output artifacts/upgrade-snapshot
go -C tools/devtool run . downstream --verify-controls --output artifacts/upgrade-downstream
```

The snapshot manifest records runtime-file, contract, and ZIP SHA-256 hashes;
its local content version is explicitly unpublished and does not by itself
prove a Git commit. The downstream runner injects candidate runtime bytes into
an isolated checkout of each pinned LSP repository, verifies compiler inputs
via `go list -mod=vendor -deps -json`, builds the server binary, and executes
its pure-Go `./tests/e2e/...` suite.

Keep four conclusions separate: **library compatibility with fixed consumers**,
**consumer candidate acceptance**, **consumer adoption**, and **publication**.
A downstream report proves only the first within its selected suites.

## CI and publication

`Toolkit required` validates all upstream CI jobs (`consumer` across all five
native platforms, `index_regression`, `delivery_regression`, `properties`,
`fuzz`, and `downstream`) and verifies fresh `report.json` outputs bound to the
exact commit SHA from the same run attempt. See
[the CI guide](tests/README.md#ci-execution-and-evidence-gate).

The publication job runs only after `Toolkit required` succeeds on a `main`
push and checks that the same commit remains `main`. [VERSION](VERSION) selects
the alpha tag and [RELEASE_NOTES.md](RELEASE_NOTES.md) supplies its notes.
Existing releases remain unchanged; an existing tag without a release is
rejected.

Keep current operating documentation and executable fixtures. Do not commit
stage plans, audit snapshots, experiment transcripts, or generated evidence;
reports belong in the ignored `artifacts/` directory. Active machine contracts
(`tests/native-contract.json`, `tests/property-contract.json`, and
`tests/downstream-pins.json`) are explained in the
[documentation index](docs/README.md).
