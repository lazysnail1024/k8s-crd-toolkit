# Development

Requires the exact Go version in [go.mod](go.mod) and a native C compiler (`GOWORK=off`, `CGO_ENABLED=1`, `GOTOOLCHAIN=local`). All verification and delivery tools live in the standalone standard-library module `tools/devtool`.

## Build, lint, and test

```sh
GOWORK=off CGO_ENABLED=1 go build ./...
go vet ./...
go -C tools/devtool vet ./...
go -C tools/devtool run . lint-repo
go test -race -count=1 ./...
```

## Public consumer, ablations, properties, fuzz, and downstream checks

```sh
# Five-platform native consumer (replace platform with host: linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64)
go -C tools/devtool run . fuzz-seeds --platform linux/amd64
go -C tools/devtool run . native-consumer --expected-platform linux/amd64 --source-commit "$(git rev-parse HEAD)"

# Focused consumer stages, probes, and all 35 registered behavior ablations
go -C tools/devtool run . consumer-stage --stage index --race
go -C tools/devtool run . consumer-stage --stage workspace --race
go -C tools/devtool run . consumer-stage --stage probes
go -C tools/devtool run . ablate

# Offline empty-cache delivery, properties, mutation fuzzing, and pinned downstream LSP verification
go -C tools/devtool run . snapshot --source-commit "$(git rev-parse HEAD)" --output artifacts/snapshot
go -C tools/devtool run . delivery --output artifacts/delivery
go -C tools/devtool run . consumer-stage --stage properties
go -C tools/devtool run . fuzz --seconds 60
go -C tools/devtool run . downstream --verify-controls --output artifacts/downstream
go -C tools/devtool run . formal-tla --output artifacts/formal-tla
```

Public API signatures and invariants are hash-locked in [CONTRACT.md](CONTRACT.md). CI workflow definitions live in [.github/workflows/native.yml](.github/workflows/native.yml); release tags follow [VERSION](VERSION) and [RELEASE_NOTES.md](RELEASE_NOTES.md).
