# Wingstack

Wingstack is a command-line tool for evaluating agent instructions. Its eval
harness tests how changes to those instructions affect what agents do.

- `cmd/wingstack` and `internal/`: the `wingstack` command-line tool.
- `examples/evals/`: a worked example suite. Every rule, card, case and
  fixture in it is invented.

## Install

Wingstack needs Go 1.26 or later. Install from the Go module:

```sh
go install github.com/wingstack-dev/wingstack/cmd/wingstack@latest
```

From a checkout:

```sh
go install ./cmd/wingstack
wingstack version
```

`wingstack evals run` also needs the Claude Code CLI, `claude`, on `PATH`,
because it drives `claude -p`. Checks, dry runs, regrades and the docs work
without it.

## The CLI

```sh
wingstack evals check --suite examples/evals
wingstack evals run --suite examples/evals --out /tmp/wingstack-eval --dry-run
wingstack evals run --suite examples/evals --out /tmp/wingstack-eval --case beh-race-tests --max-cost 0.05
wingstack evals regrade --suite examples/evals --from /tmp/wingstack-eval --out /tmp/wingstack-eval-regraded
wingstack docs
wingstack info --for-agent
```

- `wingstack evals check` validates a suite offline and for free.
- `wingstack evals run` runs each case with `claude -p` in a fresh fixture copy
  and grades the agent's attempted tool calls and reply. It calls a paid
  model, prints an estimated cost first, and refuses to start without
  `--max-cost`.
- `wingstack evals regrade` grades an earlier run's saved transcripts again
  with the current graders, without calling a model.
- `wingstack docs` lists the documentation compiled into the binary;
  `wingstack docs read --slug <slug>` prints a page and `wingstack docs --web`
  serves the set on 127.0.0.1.
- `wingstack info` and `wingstack version` orient a new user and identify the
  build.

Every command takes `-o pretty`, `-o json` or `-o plain`, before or after its
verb, and prints JSON, one object per line, when its output is piped. The
exception is `wingstack docs read`, which prints the page's Markdown unless
`-o json` asks for a record. `--help` works at every level.

A run is isolated from your Claude Code settings, MCP servers, skills, plugins
and memory, and its agent can only attempt a short list of tools, with writes
denied. It is not isolated from your machine: the agent can read files you
can read, and a suite's fixture setup scripts run on the host as you. The
running-evals page states exactly what is and is not isolated.

Start with `wingstack docs read --slug overview`; the pages cover writing a
suite, running it, costs, limits and every file contract.

## Dependencies

None. `go.mod` has no `require` lines: the command tree, flag parsing,
Markdown rendering and tests use the Go standard library.

- `claude` is a runtime dependency, not a linked one: `wingstack evals run`
  executes it and sends the suite's prompts and instructions to the model it
  calls. Without it, `run` stops with an error naming the missing CLI, and
  every other command still works.
- `.sparkwing/` is build tooling with its own `go.mod`: the pre-commit and
  pre-push pipelines, which require the Sparkwing SDK. The `wingstack` module does not
  import it.

## Contributing

Run `go test ./...` from the repository root before submitting a change.
See [DELIVERY.md](DELIVERY.md) for the Go checks.

Report vulnerabilities privately using the instructions in
[SECURITY.md](SECURITY.md).

## License

[MIT License](LICENSE).
