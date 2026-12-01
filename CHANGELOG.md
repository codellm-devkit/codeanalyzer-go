# Changelog

## [0.4.0] - 2026-12-01

- Emit repository artifacts and `go.mod` dependencies (`application.artifacts`, `application.dependencies`) at every level. Artifact text is on by default; `--no-artifact-text` turns it off. The Neo4j artifact layer matches the Python and TypeScript analyzers.
- Callable and type ids use the bare member name (`<module>/<Type>/<Method>`), as in the Python and TypeScript analyzers. A method declared in another file than its type gets an id under its declaring file. A second `init()` or `_()` in a file gets `:2`, `:3`, ….
- Add `application.name`, and `start_line` / `end_line` beside every `span`.
- Library callees whose signatures collide get distinct ids.
- `--emit neo4j` streams the push in two passes and batches every transaction. On nats-server the peak drops from 21.2 GB to 6.6 GB.
- In a container, set Go's memory limit to 85 % of the container's. `-v` logs memory per stage.

Regenerate existing analyses, and push existing graphs once with `--eager`: callable and type ids changed.

## [0.3.0] - 2026-10-31

- Add `--namespace` and namespace-qualified application IDs.
- Preserve distinct relationship facts and validate stored ownership before writes.
- Isolate caches and graph scopes by canonical application identity.

Regenerate existing analyses and graphs from source for the new ID roots.
