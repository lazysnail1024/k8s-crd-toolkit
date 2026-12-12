# Formal TLA+ Specifications for k8s-crd-toolkit

This directory contains implementation-faithful TLA+ specifications, TLC model configurations, Go-to-TLA+ NDJSON trace conformance validators, and regression replay tests covering all nine public packages of `k8s-crd-toolkit` (`toolkit-design-8`).

## Toolchain (Installed Outside the Repository)

- Java runtime: OpenJDK 21 installed globally via `mise` (`mise use -g java@temurin-21`).
- TLA+ tools: `tla2tools.jar` and `CommunityModules-deps.jar` cached in `~/.cache/k8s-crd-toolkit-tla/` (override via `TOOLKIT_TLA_CACHE`, `TLA_TOOLS_JAR`, `TLA_COMMUNITY_JAR`, or `JAVA_BIN`).

## Layout

- `common/ToolkitCommon.tla`: shared pure TLA+ sequence, map, bag, and summation helpers.
- `stratum1_concurrency/`: concurrent stateful lifecycle specs (`index`, `workspace`, `yamlview/internal/parser`, `ToolkitCoordinatorE2E`).
- `stratum2_text/`: coordinate algebra and atomic edit specs (`source`, `edit`).
- `stratum3_yaml/`: dual-engine YAML CST and effective-value projection specs (`yamlview`, `yamlvalue`).
- `stratum4_schema/`: JSON Schema compilation, memoized validation, and stateless/prepared query specs (`schemacompile`, `schemavalidate`, `schemaquery`).
- `trace/`: NDJSON trace-validation specs proving real Go executions conform step-by-step to the TLA+ behavioral models.
- `*_BugWitness.cfg`: ablation configs with pre-fix toggles disabled (`Fix* = FALSE`) proving each invariant catches its corresponding bug if ever reintroduced.

## Running Verification

```sh
# Run Go regression replay suite (and TLC if Java is accessible)
GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1 go test -v -race -count=1 ./formal/tla

# Require full SANY + TLC model checking + NDJSON trace validation
TOOLKIT_REQUIRE_TLA=1 GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1 go test -v -race -count=1 ./formal/tla
```

See the root [CONTRACT.md](../../CONTRACT.md) and [DEVELOPMENT.md](../../DEVELOPMENT.md) for repository boundaries and verification rules.
