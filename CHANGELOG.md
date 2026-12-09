# Changelog

All notable user-facing changes to **wingstack** are recorded here. Wingstack
has no release tags yet, so the build commit that `wingstack version` prints
identifies a build, and this file is the readable record of what changed.

Each entry leads with a bold scope, such as `**evals:**` or `**docs:**`.
Internal changes that keep every command, flag, file contract and output
record the same do not belong here.

## [Unreleased]

- **evals:** `wingstack evals check`, `run` and `regrade` test agent
  instructions against a suite of rules, cases and fixtures. Selection cases
  count a card as opened when the agent reads its file; behavior cases match
  parsed shell commands and replies. `run` prints a cost estimate, requires
  `--max-cost`, and stops launching samples at that cap.
- **docs:** `wingstack docs`, `wingstack docs read --slug <slug>` and
  `wingstack docs --web` serve the documentation compiled into the binary.
- **cli:** `wingstack info`, `wingstack info --for-agent` and
  `wingstack version`, with `-o pretty|json|plain` on every command.
- **examples:** an invented worked example suite under `examples/evals/`.
- **evals:** `run` treats an unreported cost as unknown and stops launching
  samples; it gives the canary probe its own budget, rejects a probe marked as
  an error, admits each sample immediately before its `claude` process
  starts, and validates the suite, the baseline and the output directory
  before any model call. Ctrl-C cleans up and exits 130.
- **evals:** samples run with a restricted built-in tool set, auto-memory off
  and built-in plugins disabled, and a sample whose session does not confirm
  that is an error.
- **evals:** the Bash grader follows shell scope and ordering, reads `<`
  redirections and attached `sed -e`, treats any in-place `sed` as a write,
  and reports `ungraded` wherever it cannot establish what ran. A behavior
  case may set `max_cards`, and `"max_cards": 0` forbids card reads.
- **evals:** `regrade` keeps rows without a transcript, keeps cases removed
  from the suite visible as errors, validates the suite first, and refuses
  an output directory that already holds a run, as `run` does.
- **evals:** spend admission reserves each running process's whole budget,
  so admission never commits more than `--max-cost`; spend past the cap is
  recorded and exits 3. Every init event must report a complete inventory and
  confirm isolation. Setup scripts and `claude` run in their own process
  groups, which are ended with their sample. `--out` is claimed atomically.
  Regrade grades again only rows that ended pass, fail or ungraded.
- **evals:** a Bash call that is partly outside the grader's subset keeps the
  commands before that point, so a definite violation there still fails;
  `env -C` changes the directory for its command; card paths must match the
  fixture's cards directory exactly.
- **cli:** `-o` may come before a nested verb and is validated everywhere;
  `docs --web` honors `-o`; `docs read -o json` records carry `kind`.
