# Spec: repository artifacts and dependencies (codeanalyzer-go)

> **Cross-repo spec.** Canonical home is `codellm-devkit/.github → docs/design/specs/`,
> beside the coordinating parent issue. Staged locally on `feat/artifacts` until that repo
> is available (same precedent as `v2-l1-emission.md`). This is the design transcript of the
> datamodel loop, linked from the tracking record, not pasted into it.

## Contract-Impact Triage

**Does this change schema v2 output?** Yes. It adds two application-scoped fields
(`artifacts`, `dependencies`), new id shapes for artifact and package nodes, one new CLI flag
(`--artifact-text`), and populates the already-declared Neo4j neutral layer (`:Artifact`,
`:Package`, `HAS_ARTIFACT`, `DECLARES_DEPENDENCY`, `LOCKS`).

| Change type | Analyzers | SDKs | Docs |
| --- | --- | --- | --- |
| Schema v2 evolution (additive) | **codeanalyzer-go** (emit + projector); codeanalyzer-python: none (parity adopted, no id change) | **python-sdk** (Go backend reconstruction of `:Artifact` / `:Package`) | `CLAUDE.md` § Schema decisions, this spec |

Anchor: `codeanalyzer-python` already emits this layer (`PyArtifact`, `PyDependency`,
`PyConfigKey`, `application.artifacts`, `application.dependencies`,
`codeanalyzer/schema/py_schema.py`), and `python-sdk/cldk/analysis/commons/artifacts.py`
rebuilds it from Neo4j, with the neutral labels shared across analyzers.

In Go: `schema.GoArtifact` and `schema.GoDependency` (`internal/schema/schema.go`, the
analyzer model), emitted as `v2.Artifact` and `v2.Dependency` (`internal/schema/v2/schema.go`);
there is no config-key type, because `config_keys` is deferred.

## Problem

The v2 schema and projector declare the neutral repository-artifact layer, but the Go
analyzer never populates it. `go.mod` is read only for `go mod download`. Against the Go
analysis of `microservices-demo/src/frontend`, `MATCH (n:Artifact)` returns 0 rows.

## Design-loop decisions (the transcript)

Each decision was made with the user, one question per decision, in the order below.

### Application placement
- **`application.artifacts`** is a **map keyed by repo-relative path**, as Python does. Stays
  reachable from `application` by containment (keystone rule).
- **`application.dependencies`** is a **list** (Python parity).

### Artifact scope and fields
- **Scope: all non-`.go` project files** (user decision, broader than the recommended manifests-only
  scope). `.go` files are modules, not artifacts. Discovery skips what the Go analysis skips
  (`utils.IsVendored`: `vendor/`, `testdata/`, `.git`), see Resolution 2.
- **Artifact fields** (Python `PyArtifact` parity):
  | field | type | notes |
  | --- | --- | --- |
  | `id` | string | `can://<app>/artifact/<path>` |
  | `kind` | string | `"artifact"` |
  | `path` | string | repo-relative POSIX path (also the map key) |
  | `format` | string | `toml\|yaml\|json\|ini\|properties\|requirements\|dockerfile\|text\|binary`, plus Go's `gomod` / `gosum` (Open items) |
  | `roles` | string[] | `dependency-manifest` for `go.mod`, `lockfile` for `go.sum`; others only when recognized |
  | `size_bytes` | int | always |
  | `sha256` | string | full file hash, always |
  | `source` | string | whole file text, unless `--no-artifact-text`; `""` for a binary file |
  | `extraction` | string | `none` \| `partial` \| `full`; `full` when `source` is set, else `none` |
- **Binary files**: metadata only. `format:"binary"`, `size_bytes` and `sha256` set,
  `source:""` (user decision).
- **`--artifact-text`** (default **on** [user, 2026-11-29]; it was off before): `source`
  carries the whole file text. `--no-artifact-text` keeps the inventory and drops the text.
  The flags and the default are the Python and TypeScript analyzers'.
- **`config_keys`** is **deferred** (user decision): not emitted in this change. No
  `:ConfigKey` rows are written.

### Artifact id
- **`can://<app>/artifact/<path>`** (Python parity, user decision). App-scoped, so the
  projector's `can://<namespace>/<app>/` prefix scoping covers artifact nodes. This changes the
  Go projector's `:Artifact` flag to `CanNode=true`; the current Go schema comment ("neutral,
  not a can:// id") is superseded.

### Package and dependencies
- **Package id: version-less `pkg:golang/<module-path>`** (user decision), for example
  `pkg:golang/github.com/gorilla/mux`. Mirrors Python's `pkg:pypi/<name>`. The version lives
  on the edge and the record, so every dependent app converges on one `:Package`.
- **Dependency records come from every `go.mod` `require`** (user decision). Direct and
  indirect entries alike.
  | field | source |
  | --- | --- |
  | `name` | module path |
  | `ecosystem` | `"golang"` |
  | `spec` | version in `go.mod` (for example `v1.8.0`) |
  | `kind` | `"runtime"` for every entry (`go.mod` has no dev/optional split) |
  | `direct` | `false` when the line carries `// indirect`, else `true` |
  | `locked_version` | version pinned in `go.sum` for that module, when present |
  | `locked_in` | the `go.sum` artifact id that gave `locked_version`, when present (#72) |
  | `replaced_by` | the `go.mod` `replace` target, when one applies: `<path>@<version>`, or a local directory (#68) |
  | `declared_in` | the `go.mod` artifact id |
  | `provides_imports` | import paths in the project that resolve to this module (see below) |
  | `prov` | `["declared"]`, plus `"lockfile"` when `go.sum` supplies `locked_version`, plus `"replace"` when a local directory replaces it |
- **`go.sum`-only entries are not dependencies** (user decision, the non-recommended option
  would have included them; the recommended default is not to, because `go.sum` retains
  entries for pruned modules). `go.sum` contributes only `locked_version` and `prov`.
- **`provides_imports`**: populated by longest-prefix match of each project import path
  against the `go.mod` module paths (user decision, Python parity). Import paths that match
  no requirement are **not** recorded in this change (see Open items). A `-t` run reads the
  import paths of every project package with a light package load (names and imports, no
  types; the full run's build tags and test setting), so it gets the same `provides_imports`
  as a full run (#71) [user, 2026-11-30].
- **`replace` directives** (#68) [user, 2026-11-30]: `go.sum` records what the build uses,
  which is the replacement. A replace applies by Go's rule: one for the required version wins
  over a version-less one. With `replace x => y v1.2.0`, the dependency keeps `name` `x` and
  `spec` (so the code's imports of `x` still match it, and its package is `pkg:golang/x`), gets
  `replaced_by` `y@v1.2.0`, and takes `locked_version` from `y v1.2.0` in `go.sum`. With
  `replace x => ../x`, the build uses a local directory: the dependency is kept, with
  `replaced_by` `../x`, `"replace"` in `prov`, and no `locked_version`.

### Analysis level
- **L1, every level** (user decision). Parse-only facts, identical at `-a 1` through `-a 4`.
  Not gated.

### Neo4j projection (the neutral layer, unchanged labels)
- `:Artifact {id, kind, path, format, roles, size_bytes, sha256, source, extraction}` (keyed
  by `id`, `CanNode=true`), under `HAS_ARTIFACT` from `:GoApplication`. These are the JSON
  artifact's fields; empty values are left out. Python writes the same set, TypeScript the
  same set plus `kind` (#81; the original `{id, path, format}` left the text and hash out).
- `:Package {id, ecosystem, name}` keyed by `id`. The id comes from `v2.PackageID`, the one
  place a package id is built (#72).
- `DECLARES_DEPENDENCY` `(:Artifact)→(:Package)`, `_k = kind` (`runtime`), carrying `spec`,
  `direct`, `prov` and, when a replace applies, `replaced_by` as properties.
- `LOCKS` `(:Artifact)→(:Package)` from the dependency's `locked_in` artifact, carrying
  `version` (the sibling analyzers' name; it was `locked_version` before #72).
- No `:ConfigKey` rows and no `DEFINES_CONFIG` rows in this change.

### Removing artifacts and dependencies that are gone (#70) [user, 2026-11-29]
- `:Artifact` is shared with the sibling analyzers. A Go push never deletes it wholesale: the
  eager whole-app purge skips `:Artifact`.
- **Only an `--eager` full push reconciles** (Python and TypeScript parity). Before the artifact
  rows are upserted, it:
  1. deletes the Go-owned edges on the app's artifacts (`<app>/artifact/` prefix):
     `HAS_ARTIFACT` from `:GoApplication`, incoming `GO_` edges, and `DECLARES_DEPENDENCY` /
     `LOCKS` to `pkg:golang/` packages. The push then writes them again from this run;
  2. releases each artifact of the app that this run does not have: it removes `:GoCanNode`,
     and deletes the node only when no analyzer still has a `HAS_ARTIFACT` edge to it.
- A lazy push and a `-t` push reconcile nothing: a lazy push never deletes. Stale artifact
  and dependency rows stay until the next `--eager` full push.
- `:Package` nodes are never deleted (neutral, shared by every app that depends on them).
- The `graph.cypher` snapshot still wipes the app's artifacts with the rest of its
  subgraph and rebuilds them, as Python's snapshot does. Another analyzer's edges into a
  shared artifact are restored on that analyzer's next push.

## Open items (flagged for review, not asked)

These are defaults I chose while writing the spec. Confirm them during review:

1. **`format` values for go.mod and go.sum.** I used `gomod` and `gosum`, because the Python
   enum has no Go case. The alternative is `text`.
2. **Excluded directories.** `.git/` and `vendor/` are skipped. `vendor/` is third-party
   source, not project configuration.
3. **Imports with no matching requirement.** Not recorded. They are `unresolved_imports` in
   Python. That field is deferred with the repository-provenance field.
4. **`locked_version` when `go.sum` has several lines for one module** (the `h1:` and
   `/go.mod` hashes). Take the version common to both lines; error if they disagree.

## Resolution (implementation, branch `feat/artifacts`)

The open items were resolved with the defaults below. Two are deviations from the wording
above, marked **(deviation)**:

1. **`format`**: `gomod` for `go.mod`, `gosum` for `go.sum`, adopted.
2. **Excluded paths** (revised 2026-11-29 [user], #73, #77, #78):
   - Discovery uses the Go analysis's rule, `utils.IsVendored`: `vendor/`, `testdata/` and
     `.git` are skipped at any depth. `.git` is skipped also when it is a file (a git worktree
     or submodule), so its `gitdir:` host path never reaches the output. `testdata/` is skipped
     because the Go toolchain ignores it; Python and TypeScript keep their test folders.
   - The tool's own outputs, as in Python: the `-o` and `-c` directories are skipped whole when
     they are inside the project. A directory that holds the project root (for example `-o .`)
     is not skipped whole, because that would empty the inventory; only `analysis.json` and
     `graph.cypher` in it are skipped. With `--emit neo4j` and no `-o`, the `graph.cypher` in
     the current directory is skipped. Without this, a run that writes into the project would
     capture the previous run's output.
   - A symlinked file is followed when its target is a regular file inside the project and
     not in a skipped path. It is recorded under the link's path, so a symlinked `go.mod` is
     the artifact its dependencies name. A symlink to a directory, or to anything outside the
     project, is skipped, so discovery never reads a file outside the project.
3. **Unrecorded imports**: an import matching no `go.mod` requirement is not recorded.
4. **Locked version (deviation)**: a requirement is locked only when go.sum has **both** the
   `h1:` and the `/go.mod` line for the exact required version. A version with only one line
   is left unlocked (`locked_version` absent, `prov` without `lockfile`), with no error. A
   disagreement cannot arise, since the lookup is keyed by the required version.
5. **Artifact id root (deviation)**: the code's grammar is `can://<namespace>/<app>/…`, the
   same root every other node uses, so an artifact id is
   `can://<namespace>/<app>/artifact/<path>`. The `can://<app>/artifact/<path>` form in the
   decisions above is shorthand for that root.

Also decided at implementation: `source` is omitted from JSON when empty (`omitempty`), not
written as `""`; only the root `go.mod` contributes dependencies (nested modules are artifacts
only); `dependencies` is absent when there is no root `go.mod`.

## Consumers

- **codeanalyzer-go**: emits the fields; the projector writes the rows above. Tests: a fixture
  with `go.mod` and `go.sum`, a projector test for the new rows, and a `--artifact-text`
  on/off test.
- **python-sdk**: the Go backend reads `:Artifact` / `:Package` through the shared
  `cldk/analysis/commons/artifacts.py` reconstructors. The Go backend needs its artifact getters
  added. Scope of that rung is decided at decomposition.

## Out of scope (deferred)

- Config keys and `DEFINES_CONFIG` (user decision).
- `unresolved_imports`, repository provenance (`repository`), `config_uses`.
- Codeanalyzer-python: no change.
