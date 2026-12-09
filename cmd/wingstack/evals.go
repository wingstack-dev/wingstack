package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/wingstack-dev/wingstack/internal/evals"
)

var evalsCommands []command

func init() {
	evalsCommands = []command{
		{"check", "Validate a suite offline: anchors, cases, budgets and banned terms (free)", (*cli).evalsCheck},
		{"run", "Run the cases with claude -p and grade them (calls a paid model)", (*cli).evalsRun},
		{"regrade", "Grade an earlier run's transcripts again with the current graders (free)", (*cli).evalsRegrade},
	}
}

func evalsUsage() string {
	var b strings.Builder
	b.WriteString(`Check, run and regrade agent-instruction evals.

A suite is a directory holding suite.json, cases/ and fixtures/. Commands read
the suite named by --suite, or ./evals when it holds a suite.json.

Usage:
  wingstack evals <command> [flags]

Commands:
`)
	for _, cmd := range evalsCommands {
		fmt.Fprintf(&b, "  %-8s %s\n", cmd.name, cmd.summary)
	}
	b.WriteString(`
Examples:
  wingstack evals check --suite examples/evals
  wingstack evals run --suite examples/evals --out /tmp/eval-1 --dry-run
  wingstack evals run --suite examples/evals --out /tmp/eval-1 --case sel-commit-message --max-cost 0.05
  wingstack evals regrade --suite examples/evals --from /tmp/eval-1 --out /tmp/eval-1-regraded
`)
	return b.String()
}

func (c *cli) evals(args []string) int {
	return c.route(args, evalsCommands, "evals", func(args []string) int {
		rest, mode, code, ok := c.parse(args, flagSet{}, evalsUsage)
		if !ok {
			return code
		}
		if code, ok := c.noArgs(rest); !ok {
			return code
		}
		c.text("help", mode, evalsUsage())
		return 0
	})
}

// loadSuite resolves --suite, defaulting to ./evals when it holds a suite.
func loadSuite(flag string) (*evals.Suite, error) {
	if flag == "" {
		if _, err := os.Stat(filepath.Join("evals", evals.SuiteFile)); err != nil {
			return nil, errors.New("no suite: pass --suite <dir>, or run from a directory whose evals/ holds a suite.json")
		}
		flag = "evals"
	}
	return evals.Load(flag)
}

const checkUsage = `Validate a suite without calling a model.

Usage:
  wingstack evals check [--suite <dir>]

It fails when a rule's anchor is missing from its home file or appears more
than once, a rule has neither a case nor an untested reason, a case names an
unknown rule, card, fixture or setup script, a pattern does not compile, a file
exceeds its byte budget, or a file contains a banned term.

Output: one finding per line, then a summary. Exit 0 when clean, 1 when there
are findings or the suite cannot be read, 2 for a usage error.

Flags:
  --suite <dir>          the suite directory (default: ./evals)
  -o, --output <format>  pretty, json or plain

Examples:
  wingstack evals check --suite examples/evals
  wingstack evals check --suite examples/evals -o json
`

type checkRecord struct {
	Kind     string `json:"kind"`
	Suite    string `json:"suite"`
	Rules    int    `json:"rules"`
	Cases    int    `json:"cases"`
	Findings int    `json:"findings"`
	Clean    bool   `json:"clean"`
}

func (c *cli) evalsCheck(args []string) int {
	var suite string
	rest, mode, code, ok := c.parse(args, flagSet{strings: map[string]*string{"suite": &suite}}, func() string { return checkUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	s, err := loadSuite(suite)
	if err != nil {
		return c.fail(err)
	}
	findings := evals.Check(s)
	rec := checkRecord{Kind: "check", Suite: s.Dir, Rules: len(s.Manifest.Rules), Cases: len(s.Cases), Findings: len(findings), Clean: len(findings) == 0}
	switch mode {
	case modeJSON:
		for _, f := range findings {
			c.emit(map[string]string{"kind": "finding", "message": f})
		}
		c.emit(rec)
	case modePlain:
		for _, f := range findings {
			fmt.Fprintln(c.stdout, f)
		}
	default:
		for _, f := range findings {
			fmt.Fprintf(c.stdout, "  finding: %s\n", f)
		}
		if rec.Clean {
			fmt.Fprintf(c.stdout, "clean: %d rules, %d cases in %s\n", rec.Rules, rec.Cases, rec.Suite)
		} else {
			fmt.Fprintf(c.stdout, "%d finding(s) in %s\n", rec.Findings, rec.Suite)
		}
	}
	if !rec.Clean {
		return 1
	}
	return 0
}

const runUsage = `Run each selected case with claude -p in a fresh fixture copy, then grade it.

A run calls a paid model. Before the first call it prints the case count, the
sample count and an estimated cost range, and it refuses to start without
--max-cost. It stops launching samples once the spend the claude CLI reports
reaches that cap. Use --dry-run to print the exact commands and call nothing.

Usage:
  wingstack evals run --out <dir> --max-cost <usd> [flags]
  wingstack evals run --out <dir> --dry-run [flags]

Flags:
  --suite <dir>           the suite directory (default: ./evals)
  --out <dir>             where results.jsonl, summary.md, run.json, the delivered
                          bootstrap and the transcripts go (required)
  --max-cost <usd>        stop launching samples once reported spend reaches this
                          (required unless --dry-run)
  --model <name>          claude model alias or id (default: haiku)
  --samples <n>           samples per case (default: 2)
  --jobs <n>              samples run at once (default: 4)
  --sample-budget <usd>   per-sample cap passed as --max-budget-usd (default: 0.25)
  --case <ids>            run only these cases; repeatable or comma-separated
  --rule <ids>            run only the cases covering these rules
  --ablate <rule>         remove this rule's sentence from its home before delivery;
                          repeatable. A pass with the rule and a fail without it is
                          evidence, not proof, that a case depends on its rule.
  --baseline <path>       an earlier run directory or results.jsonl to compare against
  --dry-run               print the claude commands and call no model
  -o, --output <format>   pretty, json or plain

Exit 1 when a case fails. Exit 0 only when every case passes, every sample
ran and was scored, and every cost was reported; otherwise 3. Exit 2 for a
usage error or a refused start, and 130 when interrupted by Ctrl-C.

Examples:
  wingstack evals run --suite examples/evals --out /tmp/eval-1 --dry-run
  wingstack evals run --suite examples/evals --out /tmp/eval-1 --max-cost 0.50
  wingstack evals run --suite examples/evals --out /tmp/eval-2 --ablate race-tests --case beh-race-tests --max-cost 0.10
`

type runFlags struct {
	suite, out, model, baseline    string
	maxCost, samples, jobs, budget string
	cases, rules, ablate           []string
	dryRun                         bool
}

func (c *cli) evalsRun(args []string) int {
	f := runFlags{model: "haiku", samples: "2", jobs: "4", budget: "0.25"}
	rest, mode, code, ok := c.parse(args, flagSet{
		strings: map[string]*string{
			"suite": &f.suite, "out": &f.out, "model": &f.model, "baseline": &f.baseline,
			"max-cost": &f.maxCost, "samples": &f.samples, "jobs": &f.jobs, "sample-budget": &f.budget,
		},
		bools: map[string]*bool{"dry-run": &f.dryRun},
		lists: map[string]*[]string{"case": &f.cases, "rule": &f.rules, "ablate": &f.ablate},
	}, func() string { return runUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	opts, err := f.options()
	if err != nil {
		return c.usageError(err)
	}
	opts.Claude = c.claude
	s, err := loadSuite(f.suite)
	if err != nil {
		return c.fail(err)
	}
	if findings := evals.Check(s); len(findings) > 0 {
		for _, msg := range findings {
			fmt.Fprintf(c.stderr, "wingstack: finding: %s\n", msg)
		}
		return c.fail(fmt.Errorf("the suite has %d finding(s); fix them before spending on a run (see `wingstack evals check`)", len(findings)))
	}
	cases, err := s.Select(f.cases, f.rules)
	if err != nil {
		return c.usageError(err)
	}
	est := evals.EstimateCost(opts.Model, len(cases), opts.Samples, opts.SampleBudget)
	c.printEstimate(mode, s.Dir, opts, est)

	if f.dryRun {
		cmds, err := evals.DryRun(s, cases, opts)
		if err != nil {
			return c.fail(err)
		}
		for _, cmd := range cmds {
			switch mode {
			case modeJSON:
				c.emit(cmd)
			case modePlain:
				fmt.Fprintln(c.stdout, cmd.Command)
			default:
				fmt.Fprintf(c.stdout, "\n# %s (cwd: %s)\n%s\n", cmd.Label, cmd.Dir, cmd.Command)
			}
		}
		if mode == modePretty {
			fmt.Fprintf(c.stdout, "\n# dry run: no model was called; the delivered bootstrap is in %s\n", opts.Out)
		}
		return 0
	}
	if opts.MaxCost <= 0 {
		return c.usageError(errors.New("refusing to start: pass --max-cost <usd> to cap the spend, or --dry-run to call nothing"))
	}
	if est.Known && est.LowUSD > opts.MaxCost {
		fmt.Fprintf(c.stderr, "wingstack: the low estimate $%.4f is above --max-cost $%s, so the run will stop early\n", est.LowUSD, dollars(opts.MaxCost))
	}
	// The first SIGINT or SIGTERM stops new samples and interrupts running
	// ones, then the run cleans up; a second one gets the default behavior.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()
	res, err := evals.Run(ctx, s, cases, opts, c.hooks(mode))
	if err != nil {
		return c.fail(err)
	}
	if ctx.Err() != nil {
		c.printResult(mode, opts.Out, res, 130)
		fmt.Fprintln(c.stderr, "wingstack: interrupted; partial results and summary are in "+opts.Out)
		return 130
	}
	return c.printResult(mode, opts.Out, res, res.Report.ExitCode())
}

func (f runFlags) options() (evals.Options, error) {
	opts := evals.Options{Out: f.out, Model: f.model, Ablate: f.ablate, Baseline: f.baseline}
	if f.out == "" {
		return opts, errors.New("--out <dir> is required")
	}
	var err error
	if opts.Samples, err = positiveInt("--samples", f.samples); err != nil {
		return opts, err
	}
	if opts.Jobs, err = positiveInt("--jobs", f.jobs); err != nil {
		return opts, err
	}
	if opts.SampleBudget, err = positiveUSD("--sample-budget", f.budget); err != nil {
		return opts, err
	}
	if f.maxCost != "" {
		if opts.MaxCost, err = positiveUSD("--max-cost", f.maxCost); err != nil {
			return opts, err
		}
	}
	return opts, nil
}

// dollars prints an amount exactly as given, so a cap of 0.025 never reads as 0.03.
func dollars(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func positiveInt(name, v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a whole number of at least 1, got %q", name, v)
	}
	return n, nil
}

func positiveUSD(name, v string) (float64, error) {
	n, err := strconv.ParseFloat(strings.TrimPrefix(v, "$"), 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive amount in US dollars, got %q", name, v)
	}
	return n, nil
}

type estimateRecord struct {
	evals.Estimate
	Suite   string  `json:"suite"`
	Model   string  `json:"model"`
	MaxCost float64 `json:"max_cost_usd,omitempty"`
}

func (c *cli) printEstimate(mode, suite string, opts evals.Options, est evals.Estimate) {
	switch mode {
	case modeJSON:
		c.emit(estimateRecord{Estimate: est, Suite: suite, Model: opts.Model, MaxCost: opts.MaxCost})
		return
	case modePlain:
		fmt.Fprintf(c.stdout, "cases %d\nsamples %d\n", est.Cases, est.Total)
		if est.Known {
			fmt.Fprintf(c.stdout, "estimate_low_usd %.4f\nestimate_high_usd %.4f\n", est.LowUSD, est.HighUSD)
		}
		fmt.Fprintf(c.stdout, "ceiling_usd %.4f\n", est.CeilUSD)
		return
	}
	fmt.Fprintf(c.stdout, "wingstack evals run\n")
	fmt.Fprintf(c.stdout, "  suite:     %s\n", suite)
	fmt.Fprintf(c.stdout, "  model:     %s\n", opts.Model)
	fmt.Fprintf(c.stdout, "  cases:     %d, %d sample(s) each: %d samples plus one canary probe\n", est.Cases, est.Samples, est.Total)
	if est.Known {
		probe := "the probe included"
		if est.Basis.ProbeHigh == 0 {
			probe = "probe cost not measured for this model"
		}
		fmt.Fprintf(c.stdout, "  estimate:  $%.4f to $%.4f (%s; %s rates measured %s, as the claude CLI reported them on a subscription)\n",
			est.LowUSD, est.HighUSD, probe, est.Basis.Model, est.Basis.Measured)
	} else {
		fmt.Fprintf(c.stdout, "  estimate:  none; no cost was measured for %q, so only the caps bound the spend\n", opts.Model)
	}
	fmt.Fprintf(c.stdout, "  ceiling:   $%.4f if every sample spends its --sample-budget of $%s\n", est.CeilUSD, dollars(opts.SampleBudget))
	if opts.MaxCost > 0 {
		fmt.Fprintf(c.stdout, "  spend cap: $%s (--max-cost)\n", dollars(opts.MaxCost))
	}
}

func (c *cli) hooks(mode string) evals.Hooks {
	h := evals.Hooks{Log: prefixWriter{c.stderr}}
	if mode == modeJSON {
		h.Probe = func(p evals.ProbeResult) { c.emit(p) }
		h.Sample = func(r evals.Row) { c.emit(sampleRecord(r)) }
	}
	return h
}

// prefixWriter marks progress lines as wingstack's on stderr.
type prefixWriter struct {
	w io.Writer
}

func (p prefixWriter) Write(b []byte) (int, error) {
	if _, err := fmt.Fprintf(p.w, "wingstack: %s", b); err != nil {
		return 0, err
	}
	return len(b), nil
}

type sampleRec struct {
	Kind       string   `json:"kind"`
	Case       string   `json:"case"`
	Sample     int      `json:"sample"`
	Status     string   `json:"status"`
	Reasons    []string `json:"reasons,omitempty"`
	Notes      []string `json:"notes,omitempty"`
	CostUSD    float64  `json:"cost_usd"`
	Turns      int      `json:"turns"`
	Transcript string   `json:"transcript,omitempty"`
}

// sampleRecord leaves out the calls and reply, which results.jsonl keeps.
func sampleRecord(r evals.Row) sampleRec {
	return sampleRec{Kind: "sample", Case: r.Case, Sample: r.Sample, Status: r.Status, Reasons: r.Reasons, Notes: r.Notes, CostUSD: r.CostUSD, Turns: r.Turns, Transcript: r.Transcript}
}

type caseRec struct {
	Kind    string `json:"kind"`
	Case    string `json:"case"`
	Verdict string `json:"verdict"`
	evals.Tally
}

type summaryRec struct {
	Kind        string  `json:"kind"`
	Out         string  `json:"out"`
	CostUSD     float64 `json:"cost_usd"`
	CostUnknown bool    `json:"cost_unknown"`
	Exit        int     `json:"exit"`
}

// printResult prints the outcome and returns exit, which the summary record
// carries.
func (c *cli) printResult(mode, out string, res *evals.Result, exit int) int {
	abs, err := filepath.Abs(out)
	if err != nil {
		abs = out
	}
	switch mode {
	case modeJSON:
		for _, line := range res.Report.Cases {
			c.emit(caseRec{Kind: "case", Case: line.Case.ID, Verdict: line.Now.Verdict(), Tally: line.Now})
		}
		c.emit(summaryRec{Kind: "summary", Out: abs, CostUSD: res.Report.CostUSD, CostUnknown: res.Report.CostUnknown, Exit: exit})
	case modePlain:
		for _, line := range res.Report.Cases {
			fmt.Fprintf(c.stdout, "%s %s\n", line.Case.ID, line.Now.Verdict())
		}
	default:
		fmt.Fprintf(c.stdout, "\n%s\nResults: %s\n", res.Summary, abs)
	}
	return exit
}

const regradeUsage = `Grade an earlier run's saved transcripts again with the current graders.

Regrading calls no model. Use it after changing a case's expectations or the
grader, to see what the same agent behavior scores now. Samples that never
produced a transcript keep their earlier status. The earlier run is the
baseline in the new summary.

Usage:
  wingstack evals regrade --from <run dir> --out <dir> [--suite <dir>]

Flags:
  --suite <dir>          the suite whose cases grade the transcripts (default: ./evals)
  --from <dir>           the earlier run's --out directory (required)
  --out <dir>            where the new results.jsonl and summary.md go; must differ
                         from --from (required)
  -o, --output <format>  pretty, json or plain

Exit codes match ` + "`wingstack evals run`" + `.

Examples:
  wingstack evals regrade --suite examples/evals --from /tmp/eval-1 --out /tmp/eval-1-regraded
`

func (c *cli) evalsRegrade(args []string) int {
	var suite, from, out string
	rest, mode, code, ok := c.parse(args, flagSet{strings: map[string]*string{"suite": &suite, "from": &from, "out": &out}}, func() string { return regradeUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	if from == "" || out == "" {
		return c.usageError(errors.New("--from <run dir> and --out <dir> are required"))
	}
	s, err := loadSuite(suite)
	if err != nil {
		return c.fail(err)
	}
	res, err := evals.Regrade(s, from, out, c.hooks(mode))
	if err != nil {
		return c.fail(err)
	}
	return c.printResult(mode, out, res, res.Report.ExitCode())
}
