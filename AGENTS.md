# Agent orientation

This repository is public. Every commit is publication, so commit nothing private: no credentials, personal data, internal host names or working notes.

Keep this file small. Discover current behavior from the system that owns it instead of copying command catalogs or standards here.

- Read `README.md` before changing the CLI or eval harness.
- Before building, testing or running anything, use `xwing app commands` to discover the `.xwing-env.yaml` commands; `<verb> --help` explains invocation.
- Read `DELIVERY.md` before landing a change; it names the cheap checks and the decisions that must not be skipped.
- Treat the README, the embedded docs, CLI `--help` and tests as the current product truth. When behavior changes, update the docs in the same change.
- Everything here may become public. Commit no personal names outside authorship and license lines, no machine or host names, no home-directory or vault paths, no private tracker keys, and no names of private repositories or infrastructure. Example eval cases, sessions and tickets are invented.
- Running `wingstack evals run` calls a paid model. Use `--dry-run` while developing, and run real samples only when a change needs proof that the runner works.

`AGENTS.md` is the repository's canonical harness guidance. `CLAUDE.md` only imports it with `@AGENTS.md`.
