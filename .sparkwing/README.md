# .sparkwing/

This directory holds this repo's [sparkwing](https://sparkwing.dev) pipeline
definitions. Pipelines are Go programs registered in `sparkwing.yaml` and run
via `sparkwing run <name>`.

Add a pipeline:

```
sparkwing pipeline new --pipeline <name>
```

## Layout

```
.sparkwing/
  .gitignore          ignores the cached pipeline binary
  sparkwing.yaml      registry of every pipeline (name -> entrypoint)
  jobs/               Go package holding pipeline definitions; scaffold lands one .go file per pipeline
  main.go             thin entrypoint; delegates to sparkwing.Main
  go.mod / go.sum     module + pinned SDK version
  sparkwing-pipeline  cached compiled binary (gitignored, regenerated)
```

## Pipelines

- **gate** - the pre-commit gate: gofmt, then go vet, go build, `go test -short ./...` and
  golangci-lint, cheapest first. The lint job keeps its cache in
  `.sparkwing/cache/golangci-lint`, keyed by `go.mod`. It runs locally, and the
  `pre_commit` trigger runs it through Sparkwing's git hooks.
- **slow-tests** - the pre-push Go tests. Runs `go test ./...` from the
  repository root, including the process-lifecycle tests, then runs
  `go test -C .sparkwing ./...` for the separate pipeline module.

## Agents

Run `sparkwing info --for-agent` for the current pipeline discovery context.
Do not copy runtime command catalogs into durable instruction files.
