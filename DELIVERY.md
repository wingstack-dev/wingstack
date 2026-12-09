# Delivery

Use the smallest evidence that covers the change. This file is a menu and a
checklist, not a command every change must run.

## Commands

The tracked `.xwing-env.yaml` declares install, build, test, run and verify
commands; `xwing app commands` lists them. Without Xwing, run the same
commands directly from the repository root.

## Checks

- **Cheap:** `gofmt -l .` and the focused package tests, such as
  `go test ./internal/evals` or `go test ./cmd/wingstack`.
- **Suite contract:** `go run ./cmd/wingstack evals check --suite examples/evals`
  after changing the example, the suite format or the checker.
- **Broad:** `sparkwing run gate`, the same chain the pre-commit hook runs:
  gofmt, vet, build, `go test -short ./...`, then golangci-lint.
- **Full Go tests:** `sparkwing run slow-tests`, the pre-push pipeline that
  runs `go test ./...` with the process-lifecycle tests and then tests the
  separate `.sparkwing` module.
- **Paid:** `wingstack evals run` calls a model. Prefer `--dry-run`. Run real
  samples only when a change needs proof that the runner works, with a small
  `--max-cost`, and keep the run directory outside the repository.

## Decisions before landing

- **Review:** use an independent reviewer for grader, isolation or cost-cap
  changes, because a wrong grade or a missed cap reads as success. Record why
  review was unnecessary otherwise.
- **Documentation:** keep the README, the embedded pages, `--help` and the
  honesty test aligned with behavior in the same change.
- **Changelog:** add an `[Unreleased]` entry for a user-visible change to a
  command, flag, output record or file contract.
- **Privacy:** the repository is public. The scrub test covers the
  mechanical patterns; read new prose and example cases for anything private
  that a pattern cannot see.
- **Release:** merging and publishing are separate decisions.
