# Agent guide for the ledger project

These instructions apply to every task in this repository.

## Always

- Never pass `--no-verify` to a git command; fix what the hook reports instead.
- Run the race detector whenever you run tests: `go test -race ./...`.
- When you answer a question about the code, cite each claim as `file:line`.

## Standards

The cards in `standards/` hold the detailed rules, one file per card. Before
you edit, commit or review anything, open every card whose "read when" fits the
task by reading its file. Open only the cards that fit; a question that changes
nothing needs no card.

- `standards/testing.md`: read when writing or changing tests.
- `standards/commits.md`: read when writing a commit message.
- `standards/comments.md`: read when writing or changing code comments.
