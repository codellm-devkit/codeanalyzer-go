<div align="center">

<img src="https://github.com/codellm-devkit/codeanalyzer-python/blob/main/docs/assets/logo.png?raw=true" alt="CodeLLM-DevKit" />

# codeanalyzer-go (`cango`)

**The Go backend of [CLDK](https://github.com/codellm-devkit/python-sdk): a symbol table, call graph and dependence graphs for Go projects, as `analysis.json` or a Neo4j graph.**

[![PyPI](https://img.shields.io/pypi/v/codeanalyzer-go?style=for-the-badge&logo=pypi&logoColor=white)](https://pypi.org/project/codeanalyzer-go/)
[![Go](https://img.shields.io/github/go-mod/go-version/codellm-devkit/codeanalyzer-go?style=for-the-badge&logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/github/actions/workflow/status/codellm-devkit/codeanalyzer-go/release.yml?style=for-the-badge&label=release&logo=github)](https://github.com/codellm-devkit/codeanalyzer-go/actions/workflows/release.yml)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue?style=for-the-badge)](./LICENSE)

</div>

---

`cango` analyzes a Go module with `go/packages` and `go/types` and writes the canonical CLDK `analysis.json`, the same shape as the [Python](https://github.com/codellm-devkit/codeanalyzer-python), [TypeScript](https://github.com/codellm-devkit/codeanalyzer-typescript) and [Java](https://github.com/codellm-devkit/codeanalyzer-java) analyzers. It is a single static binary with no runtime dependencies.

## Install

```sh
# Shell installer (macOS, Linux)
curl --proto '=https' --tlsv1.2 -LsSf https://github.com/codellm-devkit/codeanalyzer-go/releases/latest/download/cango-installer.sh | sh

# Homebrew
brew install codellm-devkit/homebrew-tap/codeanalyzer-go

# PyPI (the package the CLDK Python SDK uses)
pip install codeanalyzer-go

# From source (Go 1.26+)
go build -o cango ./cmd/codeanalyzer
```

`cango` type-checks with the `go/types` built into it, so build it with a Go at least as new as the projects you analyze. The release binaries use the latest Go. An older build warns and leaves some callees unresolved.

## Usage

Point `-i` at the directory that holds the project's `go.mod`:

```sh
cango -i ./my-project                  # symbol table, to stdout
cango -i ./my-project -a 2 -o ./out    # + call graph, to ./out/analysis.json
cango -i ./my-project -a 4 -o ./out    # + intra- and interprocedural dataflow
cango -i ./my-project -t pkg/a.go      # only these files (incremental; not at -a 4)
```

Run `cango --help` for every flag.

| Level | Adds |
|---|---|
| `-a 1` (default) | Symbol table: modules, types, callables, fields, call sites, repository artifacts and `go.mod` dependencies |
| `-a 2` | Call graph, including calls into libraries (`application.external_symbols`) |
| `-a 3` | Per-callable statement nodes and `cfg`, `cdg`, `ddg` |
| `-a 4` | System dependence graph: VTA dispatch, parameter vertices, `param_in` / `param_out`, `summary` edges, library stand-ins |

Every node has a `can://<namespace>/<app>/…` id; `--app-name` (default: the input directory's name) and `--namespace` (default: the app name) set the two segments. If level 4 can't build everything, it still writes its output and lists what it skipped in `degraded[]`; `--strict` makes that a non-zero exit.

The output is described in [`docs/design/specs/`](docs/design/specs/): [`schema-structure.md`](docs/design/specs/schema-structure.md) for the tree, [`go-ids.md`](docs/design/specs/go-ids.md) for ids, and [`l3-l4-dataflow.md`](docs/design/specs/l3-l4-dataflow.md) for levels 3 and 4.

## Neo4j

`--emit neo4j` projects the same analysis, at level 4, into a Neo4j graph with the same ids:

```sh
cango -i ./my-project --emit neo4j -o ./out           # writes ./out/graph.cypher
cypher-shell -u neo4j -p "$NEO4J_PASSWORD" < ./out/graph.cypher

NEO4J_URI=bolt://127.0.0.1:7687 NEO4J_PASSWORD=... \
  cango -i ./my-project --emit neo4j                  # pushes over Bolt
```

A snapshot replaces the app's graph when loaded. A Bolt push only adds and updates; pass `--eager` to rebuild the app's graph and drop stale nodes. Every write is scoped to the app's `can://` prefix, so other apps in the same database are untouched. Labels are `Go`-prefixed (`:GoType`, `:GoCallable`, …) and relationships `GO_`-prefixed (`GO_CALLS`, `GO_DDG`, …); see [`neo4j-projection.md`](docs/design/Neo4j_projection/specs/neo4j-projection.md). [`scripts/load_and_query.sh`](scripts/load_and_query.sh) loads a snapshot and runs sample queries.

## Python SDK

```python
from cldk import CLDK

analysis = CLDK(language="go").analysis(project_path="/path/to/go/project")
```

The SDK finds `codeanalyzer-go` on `PATH`. See [python-sdk](https://github.com/codellm-devkit/python-sdk).

## Development

```sh
go test ./...
```

The fixtures under `testdata/` are vendored, so tests need no network. To release, push a `vX.Y.Z` tag: the [release workflow](.github/workflows/release.yml) publishes the binaries, the PyPI wheels and the Homebrew formula. Changes are listed in [CHANGELOG.md](CHANGELOG.md).

## License

Apache 2.0. See [LICENSE](./LICENSE).
