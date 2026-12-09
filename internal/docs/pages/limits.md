# What a result cannot tell you

An eval result is evidence about one model, one delivery method and a few samples. Read it within those bounds.

## Results do not transfer between models

Card selection can differ completely between models on identical text. In one measurement of four cases at two samples each, the expected cards were opened in 0 of 8 samples on Haiku, 8 of 8 on Sonnet and 0 of 8 on Opus. Compare results only within one model, and never infer how a lead model behaves from a cheap one: a rule a cheap model follows may fail on a stronger one, and the reverse.

## A few samples cannot separate a small change from noise

Two or three samples per case show large effects. They cannot tell a one-sample difference between two runs from chance. When a decision rests on a small difference, run more samples of the cases involved on the model that matters.

## The delivery differs from a real session

A run delivers the bootstrap with `--append-system-prompt-file`. A real session usually receives it as a `CLAUDE.md` or `AGENTS.md` file, alongside the user's settings, memory and tools, all of which a run switches off. Whether results under this isolation transfer to a real session is unmeasured.

## A sample is isolated from your settings, not from your machine

A sample does not load your settings files, MCP servers, skills, plugins or auto-memory, and it can only attempt the tools the harness lists. It still runs as you: Read, Grep and Glob can read any file you can, `claude` uses your Claude Code configuration directory because the login lives there, and a suite's setup scripts run on the host with no sandbox. The running-evals page lists exactly what is and is not isolated. Run a suite you did not write only after reading its setup scripts, or in a separate account or container.

## Without the canary, an unloaded bootstrap looks like broken rules

If the bootstrap never reached the agent, every rule would appear to fail at once. The canary probe catches that and reports `not-loaded` instead. It confirms delivery for the run, not for each sample, because the transcript does not record the system prompt a sample received.

## A passing case is not proof

A pass with the rule and a fail with it ablated is evidence that a case depends on its rule, not proof: sample variance remains, and a few samples cannot rule it out. Ablation removes one sentence, so a nearby sentence hinting at the same rule can keep a case passing without it. A case that fails in both runs can also mean the model does not follow the rule at this capability level, rather than that the rule does nothing. A case that passes either way is a guard: useful against regressions, silent about whether the rule does anything.

## Denied calls end a behavior early

Samples run read-only, so the first attempt at a write is denied. The agent then often stops or changes course. A case therefore sees the first attempt, not what the agent would do after it succeeded. Design cases where the first attempt shows the behavior.

## Rules that need judgment stay untested

The graders match tool calls and reply text. A rule such as "explain why, not what" needs a judge, which the harness does not have, so record it with an `untested` reason rather than a pattern that only approximates it.
