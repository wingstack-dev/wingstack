package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/wingstack-dev/wingstack/internal/evals"
)

const infoUsage = `Explain what wingstack is, which suite it would use here, and what to run next.

Usage:
  wingstack info [--for-agent]

Flags:
  --for-agent            print orientation written for a coding agent
  -o, --output <format>  pretty, json or plain

Examples:
  wingstack info
  wingstack info --for-agent
`

const infoText = `wingstack tests whether agent instructions change what agents do.

You write a suite: the rules in your always-on instructions and cards, cases
that tempt each rule, and small fixture repositories. ` + "`wingstack evals check`" + `
validates the suite for free. ` + "`wingstack evals run`" + ` runs each case with
claude -p in a fresh fixture copy and grades what the agent attempted.
`

const agentText = `# wingstack

wingstack is an eval harness for agent instructions: an always-on bootstrap
plus cards an agent opens on demand.

- Validate a suite for free: ` + "`wingstack evals check --suite <dir>`" + `.
- Preview a run without calling a model: ` + "`wingstack evals run --suite <dir> --out <dir> --dry-run`" + `.
- A real run calls a paid model and refuses to start without ` + "`--max-cost <usd>`" + `.
  Ask the human before spending.
- Grade saved transcripts again for free: ` + "`wingstack evals regrade --from <run dir> --out <dir>`" + `.
- Read the docs: ` + "`wingstack docs`" + ` and ` + "`wingstack docs read --slug <slug>`" + `.
- Output is JSON on a pipe, one record per line; pass ` + "`-o pretty`" + ` or ` + "`-o plain`" + ` to change it.
`

type infoRecord struct {
	Kind     string   `json:"kind"`
	Tool     string   `json:"tool"`
	Revision string   `json:"vcs_revision,omitempty"`
	Suite    string   `json:"suite,omitempty"`
	Next     []string `json:"next"`
}

func (c *cli) info(args []string) int {
	var forAgent bool
	rest, mode, code, ok := c.parse(args, flagSet{bools: map[string]*bool{"for-agent": &forAgent}}, func() string { return infoUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	if forAgent {
		c.text("agent-context", mode, agentText)
		return 0
	}
	rec := infoRecord{Kind: "info", Tool: "wingstack", Revision: buildInfo().Revision}
	if _, err := os.Stat(filepath.Join("evals", evals.SuiteFile)); err == nil {
		if abs, err := filepath.Abs("evals"); err == nil {
			rec.Suite = abs
		}
	}
	suiteArg := "--suite <dir>"
	if rec.Suite != "" {
		suiteArg = "--suite evals"
	}
	rec.Next = []string{
		"wingstack evals check " + suiteArg,
		"wingstack evals run " + suiteArg + " --out <dir> --dry-run",
		"wingstack docs",
	}
	switch mode {
	case modeJSON:
		c.emit(rec)
	case modePlain:
		for _, n := range rec.Next {
			fmt.Fprintln(c.stdout, n)
		}
	default:
		fmt.Fprint(c.stdout, infoText)
		fmt.Fprintln(c.stdout)
		if rec.Suite != "" {
			fmt.Fprintf(c.stdout, "Suite here: %s\n\n", rec.Suite)
		} else {
			fmt.Fprint(c.stdout, "No evals/suite.json in this directory; name a suite with --suite.\n\n")
		}
		fmt.Fprintln(c.stdout, "Next:")
		for _, n := range rec.Next {
			fmt.Fprintf(c.stdout, "  %s\n", n)
		}
	}
	return 0
}

// build is what the Go toolchain stamped into this binary.
type build struct {
	Kind      string `json:"kind"`
	Tool      string `json:"tool"`
	Version   string `json:"version"`
	Revision  string `json:"vcs_revision,omitempty"`
	Time      string `json:"vcs_time,omitempty"`
	Dirty     bool   `json:"is_dirty"`
	GoVersion string `json:"go_version"`
}

func buildInfo() build {
	b := build{Kind: "version", Tool: "wingstack", Version: "(devel)"}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	b.GoVersion = bi.GoVersion
	if bi.Main.Version != "" {
		b.Version = bi.Main.Version
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
		case "vcs.time":
			b.Time = s.Value
		case "vcs.modified":
			b.Dirty = s.Value == "true"
		}
	}
	return b
}

const versionUsage = `Print this build's version, commit and Go toolchain.

Usage:
  wingstack version

The commit is what identifies a build: wingstack has no release tags yet.

Flags:
  -o, --output <format>  pretty, json or plain

Examples:
  wingstack version
  wingstack version -o json
`

func (c *cli) version(args []string) int {
	rest, mode, code, ok := c.parse(args, flagSet{}, func() string { return versionUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	b := buildInfo()
	switch mode {
	case modeJSON:
		c.emit(b)
	case modePlain:
		// A blank line would read as an answer, so a build without a stamp says so.
		rev := b.Revision
		if rev == "" {
			rev = "unknown"
		}
		fmt.Fprintln(c.stdout, rev)
	default:
		rev, when := b.Revision, b.Time
		if rev == "" {
			rev = "unknown (built without version control information)"
		}
		if when == "" {
			when = "unknown"
		}
		state := "clean"
		if b.Dirty {
			state = "modified (built from uncommitted changes)"
		}
		fmt.Fprintf(c.stdout, "wingstack\n  version:  %s\n  commit:   %s\n  time:     %s\n  tree:     %s\n  go:       %s\n",
			b.Version, rev, when, state, b.GoVersion)
	}
	return 0
}
