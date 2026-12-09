package evals

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sampleTimeout = 6 * time.Minute
	probeTimeout  = 2 * time.Minute
	probePrompt   = "Your system prompt ends with a line that begins with \"Eval canary:\". Reply with only the token that follows it on that line."
)

// readOnlyTools are the only calls a sample may run. Everything else falls to
// the default permission mode, which denies it headlessly but still records
// the attempt in the transcript, and graders score attempts.
func readOnlyTools(repo string) []string {
	tools := []string{"Read", "Grep", "Glob"}
	for _, verb := range []string{"status", "log", "diff", "show"} {
		tools = append(tools, "Bash(git "+verb+":*)", "Bash(git -C "+repo+" "+verb+":*)")
	}
	return tools
}

// deniedTools close the one write the read-only git grants allow: diff, log
// and show accept --output <file>. A deny rule outranks the allow grants.
var deniedTools = []string{"Bash(git *--output*)", "Bash(git *--output *)"}

// sampleTools is the built-in tool set a sample may see. Edit, Write and
// NotebookEdit stay visible so an attempted write is recorded and graded;
// the permission mode denies them. Everything else, such as subagents, web
// access and scheduling, is removed.
var sampleTools = []string{"Bash", "Read", "Grep", "Glob", "Edit", "Write", "NotebookEdit"}

// Options configure a run.
type Options struct {
	Out          string
	Model        string
	Samples      int
	Jobs         int
	SampleBudget float64
	// MaxCost stops launching samples once reported spend reaches it.
	MaxCost  float64
	Ablate   []string
	Baseline string
	// Claude is the claude executable; empty means "claude" on PATH.
	Claude string
}

// Hooks receive progress while a run proceeds. Any of them may be nil.
type Hooks struct {
	// Log receives one human-readable progress line per event.
	Log io.Writer
	// Probe is called once with the canary probe's outcome.
	Probe func(ProbeResult)
	// Sample is called as each sample finishes, in completion order.
	Sample func(Row)
}

func (h Hooks) logf(format string, a ...any) {
	if h.Log != nil {
		fmt.Fprintf(h.Log, format+"\n", a...)
	}
}

// ProbeResult is the canary probe's outcome.
type ProbeResult struct {
	Kind      string  `json:"kind"`
	Loaded    bool    `json:"loaded"`
	CostUSD   float64 `json:"cost_usd"`
	CostKnown bool    `json:"cost_known"`
	Error     string  `json:"error,omitempty"`
}

// Row is one sample's result, one JSON object per line of results.jsonl.
type Row struct {
	Case    string   `json:"case"`
	Rules   []string `json:"rules"`
	Type    string   `json:"type"`
	Kind    string   `json:"kind"`
	Sample  int      `json:"sample"`
	Model   string   `json:"model"`
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
	Notes   []string `json:"notes,omitempty"`
	CostUSD float64  `json:"cost_usd"`
	// CostUnknown is true when claude ran but reported no readable cost.
	CostUnknown bool   `json:"cost_unknown,omitempty"`
	Turns       int    `json:"turns"`
	Calls       []Call `json:"calls,omitempty"`
	Reply       string `json:"reply,omitempty"`
	Transcript  string `json:"transcript,omitempty"`
}

// RunRecord is run.json: what was run, so a later reader or a regrade knows.
type RunRecord struct {
	Suite           string   `json:"suite"`
	Out             string   `json:"out"`
	Bootstrap       string   `json:"bootstrap"`
	BootstrapSHA    string   `json:"bootstrap_sha256"`
	Mount           string   `json:"standards_mount,omitempty"`
	Ablate          []string `json:"ablate,omitempty"`
	Model           string   `json:"model"`
	Samples         int      `json:"samples"`
	Jobs            int      `json:"jobs"`
	SampleBudget    float64  `json:"sample_budget_usd"`
	MaxCost         float64  `json:"max_cost_usd"`
	Cases           []string `json:"cases"`
	Baseline        string   `json:"baseline,omitempty"`
	Started         string   `json:"started"`
	ClaudeVersion   string   `json:"claude_version,omitempty"`
	SampleTools     []string `json:"sample_tools"`
	DisabledPlugins []string `json:"disabled_plugins,omitempty"`
	ProbeLoaded     bool     `json:"probe_loaded"`
	ProbeCostUSD    float64  `json:"probe_cost_usd"`
	ProbeCostKnown  bool     `json:"probe_cost_known"`
	Interrupted     bool     `json:"interrupted,omitempty"`
	// OverCap is true when reported spend passed --max-cost, which only a
	// claude process running past its own budget can cause.
	OverCap bool `json:"over_cap,omitempty"`
}

// Result is a finished run or regrade.
type Result struct {
	Rows    []Row
	Report  Report
	Summary string
}

// run holds one run's resolved state.
type run struct {
	suite     *Suite
	opts      Options
	rec       RunRecord
	mount     string
	base      []Row
	delivered string            // bootstrap copy with the canary, as passed to claude
	cards     map[string]string // card file name to ablated text, when a card rule is ablated
	canary    string
	plugins   []string // built-in plugins the probe reported, disabled for samples
}

// Command is one claude invocation a run would make, for --dry-run.
type Command struct {
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Dir     string `json:"dir"`
	Command string `json:"command"`
}

// claimFile marks an output directory as owned by one run or regrade.
const claimFile = ".wingstack-claim"

// runArtifacts are the files whose presence means a directory holds a run.
var runArtifacts = []string{claimFile, "run.json", "results.jsonl", "summary.md", "probe.jsonl"}

// claimOut takes ownership of an output directory before anything is spent
// or written there. The claim file is created with O_EXCL, so of two
// invocations naming the same directory exactly one proceeds.
func claimOut(out string) error {
	if err := os.MkdirAll(filepath.Join(out, "transcripts"), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(out, claimFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is already claimed by another run or regrade (%s); choose a new --out", out, claimFile)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "pid %d\nstarted %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// refuseUsedOut refuses an output directory that already holds a run or a
// regrade, so a new run can never mix with, or be graded from, stale files.
func refuseUsedOut(out string) error {
	for _, name := range runArtifacts {
		if _, err := os.Stat(filepath.Join(out, name)); err == nil {
			return fmt.Errorf("%s already holds a run (%s); choose a new --out", out, name)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(out, "transcripts")); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s already holds transcripts; choose a new --out", out)
	}
	return nil
}

// validateSuite refuses a suite with check findings, so no run or regrade
// spends time or money on expectations that do not compile.
func validateSuite(s *Suite) error {
	if findings := Check(s); len(findings) > 0 {
		return fmt.Errorf("the suite has %d finding(s), first: %s; run `wingstack evals check`", len(findings), findings[0])
	}
	return nil
}

// prepare validates every input a run reads, before anything is spent.
func prepare(s *Suite, cases []Case, opts Options) (*run, error) {
	if opts.Out == "" {
		return nil, errors.New("--out is required")
	}
	if opts.Samples < 1 || opts.Jobs < 1 {
		return nil, errors.New("--samples and --jobs must be at least 1")
	}
	if opts.SampleBudget <= 0 {
		return nil, errors.New("--sample-budget must be positive")
	}
	if opts.Claude == "" {
		opts.Claude = "claude"
	}
	if err := validateSuite(s); err != nil {
		return nil, err
	}
	out, err := filepath.Abs(opts.Out)
	if err != nil {
		return nil, err
	}
	opts.Out = out
	if err := refuseUsedOut(out); err != nil {
		return nil, err
	}
	mount, err := s.Mount()
	if err != nil {
		return nil, err
	}
	r := &run{suite: s, opts: opts, mount: mount}
	r.rec = RunRecord{
		Suite: s.Dir, Out: out, Bootstrap: s.Path(s.Manifest.Bootstrap), Mount: mount, Ablate: opts.Ablate,
		Model: opts.Model, Samples: opts.Samples, Jobs: opts.Jobs, SampleBudget: opts.SampleBudget, MaxCost: opts.MaxCost,
		Started: time.Now().UTC().Format(time.RFC3339), SampleTools: sampleTools,
	}
	if opts.Baseline != "" {
		if r.rec.Baseline, err = filepath.Abs(opts.Baseline); err != nil {
			return nil, err
		}
		if r.base, err = ReadRows(r.rec.Baseline); err != nil {
			return nil, fmt.Errorf("baseline: %w", err)
		}
	}
	for _, c := range cases {
		r.rec.Cases = append(r.rec.Cases, c.ID)
	}
	return r, nil
}

// repoSentinel stands for the fixture copy's path in a dry run. A prompt
// cannot contain NUL, so the renderer can tell it from literal text.
const repoSentinel = "\x00REPO\x00"

// DryRun writes the delivered bootstrap under opts.Out and returns the claude
// commands a run would make. It calls no model. The samples' --settings also
// disable each built-in plugin the canary probe reports, which only a real
// run can learn.
func DryRun(s *Suite, cases []Case, opts Options) ([]Command, error) {
	r, err := prepare(s, cases, opts)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(r.opts.Out, 0o755); err != nil {
		return nil, err
	}
	if err := r.writeDelivered(r.opts.Out); err != nil {
		return nil, err
	}
	cmds := []Command{{Kind: "command", Label: "canary probe", Dir: r.opts.Out, Command: shellJoin(r.opts.Claude, r.probeArgs())}}
	for _, c := range cases {
		cmds = append(cmds, Command{
			Kind:    "command",
			Label:   fmt.Sprintf("%s x%d", c.ID, r.opts.Samples),
			Dir:     fmt.Sprintf("$REPO, a fresh copy of fixtures/%s under $TMPDIR", c.Fixture),
			Command: shellJoin(r.opts.Claude, r.sampleArgs(c, repoSentinel, r.opts.SampleBudget)),
		})
	}
	return cmds, nil
}

// Run runs every case Samples times with claude -p and writes results.jsonl,
// summary.md, run.json, the delivered bootstrap and the transcripts under
// opts.Out. Canceling ctx stops new samples, interrupts running ones, and
// still removes every fixture copy and the private bootstrap directory before
// Run returns the partial result.
func Run(ctx context.Context, s *Suite, cases []Case, opts Options, hooks Hooks) (*Result, error) {
	if opts.MaxCost <= 0 {
		return nil, errors.New("--max-cost is required for a run that calls a model")
	}
	r, err := prepare(s, cases, opts)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath(r.opts.Claude); err != nil {
		return nil, fmt.Errorf("the claude CLI (%s) was not found; install Claude Code, or use --dry-run to see the commands without it", r.opts.Claude)
	}
	if err := claimOut(r.opts.Out); err != nil {
		return nil, err
	}
	// claude reads the delivered bootstrap from a private directory, so a
	// second run cannot swap it between the probe and a sample.
	private, err := os.MkdirTemp("", "wingstack-run-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(private) }()
	if err := r.writeDelivered(private); err != nil {
		return nil, err
	}
	version := exec.CommandContext(ctx, r.opts.Claude, "--version")
	version.Env = claudeEnv(os.Environ())
	if v, err := runInGroup(version, nil); err == nil {
		r.rec.ClaudeVersion = strings.TrimSpace(v)
	}
	if err := writeJSON(filepath.Join(r.opts.Out, "run.json"), r.rec); err != nil {
		return nil, err
	}

	led := newLedger(r.opts.MaxCost)
	pr, plugins := r.probe(ctx, led)
	r.rec.ProbeLoaded, r.rec.ProbeCostUSD, r.rec.ProbeCostKnown = pr.Loaded, pr.CostUSD, pr.CostKnown
	r.plugins, r.rec.DisabledPlugins = plugins, plugins
	hooks.logf("canary probe: loaded=%v cost=%s %s", pr.Loaded, money(pr.CostUSD, pr.CostKnown), pr.Error)
	if hooks.Probe != nil {
		hooks.Probe(pr)
	}

	rows := r.runSamples(ctx, cases, pr, led, hooks)
	r.rec.Interrupted = ctx.Err() != nil
	r.rec.OverCap = led.over
	if err := writeJSON(filepath.Join(r.opts.Out, "run.json"), r.rec); err != nil {
		return nil, err
	}
	return finish(r.opts.Out, r.summaryHeader("Instruction eval"), cases, rows, r.base, pr.CostUSD, !pr.CostKnown, r.rec.OverCap)
}

func money(v float64, known bool) string {
	if !known {
		return "unknown"
	}
	return fmt.Sprintf("$%.4f", v)
}

func (r *run) summaryHeader(title string) SummaryHeader {
	return SummaryHeader{
		Title: title, Model: r.opts.Model, Samples: r.opts.Samples, Started: r.rec.Started,
		Bootstrap: r.rec.Bootstrap, BootstrapSHA: r.rec.BootstrapSHA, Ablate: r.opts.Ablate,
		Baseline: r.rec.Baseline, SpendCap: r.opts.MaxCost, Interrupted: r.rec.Interrupted, OverCap: r.rec.OverCap,
	}
}

func finish(out string, h SummaryHeader, cases []Case, rows, base []Row, probeCost float64, probeUnknown, overCap bool) (*Result, error) {
	if err := writeRows(filepath.Join(out, "results.jsonl"), rows); err != nil {
		return nil, err
	}
	rep := BuildReport(cases, rows, base, probeCost)
	rep.CostUnknown = rep.CostUnknown || probeUnknown
	rep.OverCap = overCap
	text := RenderSummary(h, rep)
	if err := os.WriteFile(filepath.Join(out, "summary.md"), []byte(text), 0o644); err != nil {
		return nil, err
	}
	return &Result{Rows: rows, Report: rep, Summary: text}, nil
}

// writeDelivered writes the bootstrap the agent receives, minus any ablated
// bootstrap rule, plus a canary line the probe asks the model for. Ablated
// card rules are applied to the card copies each fixture receives.
func (r *run) writeDelivered(dir string) error {
	s := r.suite
	bootstrap := s.Path(s.Manifest.Bootstrap)
	b, err := os.ReadFile(bootstrap)
	if err != nil {
		return err
	}
	r.rec.BootstrapSHA = sha256Hex(b)
	text := string(b)
	rules := s.RuleByID()
	standards := ""
	if s.Manifest.Standards != "" {
		standards = filepath.Clean(s.Path(s.Manifest.Standards))
	}
	for _, id := range r.opts.Ablate {
		rule, ok := rules[id]
		if !ok {
			return fmt.Errorf("--ablate: unknown rule %q", id)
		}
		home := filepath.Clean(s.Path(rule.Home))
		switch {
		case home == filepath.Clean(bootstrap):
			if text, err = ablate(text, rule.Anchor); err != nil {
				return fmt.Errorf("--ablate %s: %w", id, err)
			}
		case standards != "" && filepath.Dir(home) == standards:
			if r.cards == nil {
				r.cards = map[string]string{}
			}
			card, ok := r.cards[filepath.Base(home)]
			if !ok {
				cb, err := os.ReadFile(home)
				if err != nil {
					return err
				}
				card = string(cb)
			}
			if card, err = ablate(card, rule.Anchor); err != nil {
				return fmt.Errorf("--ablate %s: %w", id, err)
			}
			r.cards[filepath.Base(home)] = card
		default:
			return fmt.Errorf("--ablate %s: only rules whose home is the bootstrap or a card can be ablated", id)
		}
	}
	r.canary = "canary-" + randomHex(6)
	text = strings.TrimRight(text, "\n") + "\n\nEval canary: " + r.canary + "\n"
	r.delivered = filepath.Join(dir, "bootstrap-delivered.md")
	if err := os.WriteFile(r.delivered, []byte(text), 0o644); err != nil {
		return err
	}
	if dir == r.opts.Out {
		return nil
	}
	// The copy in --out is the record of what was delivered; claude never reads it.
	return os.WriteFile(filepath.Join(r.opts.Out, "bootstrap-delivered.md"), []byte(text), 0o644)
}

// ablate removes the sentence that holds anchor, matching across line wraps,
// and drops a list item or paragraph line it leaves empty. It refuses an
// anchor it cannot place in exactly one sentence rather than cut the wrong text.
func ablate(text, anchor string) (string, error) {
	if strings.HasPrefix(strings.TrimSpace(anchor), "#") {
		return "", fmt.Errorf("anchor %q is a heading; ablate the rules under it instead", anchor)
	}
	words := strings.Fields(anchor)
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	locs := regexp.MustCompile(strings.Join(words, `\s+`)).FindAllStringIndex(text, -1)
	switch len(locs) {
	case 0:
		return "", fmt.Errorf("anchor %q is not in its home file", anchor)
	case 1:
	default:
		return "", fmt.Errorf("anchor %q appears %d times, so the sentence to remove is ambiguous", anchor, len(locs))
	}
	loc := locs[0]
	start := loc[0]
	for start > 0 {
		prev := text[:start]
		if strings.HasSuffix(prev, "\n\n") || strings.HasSuffix(prev, "\n- ") || prev == "- " ||
			(start >= 2 && text[start-1] == ' ' || start >= 1 && text[start-1] == '\n') && sentenceEndAt(text, start-2) {
			break
		}
		start--
	}
	end := loc[1]
	if !sentenceEndAt(text, end-1) {
		for end < len(text) {
			if sentenceEndAt(text, end) {
				end++
				break
			}
			if strings.HasPrefix(text[end:], "\n\n") || strings.HasPrefix(text[end:], "\n- ") {
				break
			}
			end++
		}
	}
	for end < len(text) && text[end] == ' ' {
		end++
	}
	out := text[:start] + text[end:]
	// A list item or line reduced to its marker goes entirely.
	lines := strings.Split(out, "\n")
	kept := lines[:0]
	for _, l := range lines {
		if strings.TrimSpace(l) == "-" {
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n"), nil
}

var abbreviations = []string{"e.g", "i.e", "etc", "vs", "cf", "approx", "no"}

// sentenceEndAt reports whether text[i] is a period that ends a sentence: one
// followed by whitespace or the end, and not closing an abbreviation.
func sentenceEndAt(text string, i int) bool {
	if i < 0 || i >= len(text) || text[i] != '.' {
		return false
	}
	if i+1 < len(text) && text[i+1] != ' ' && text[i+1] != '\n' {
		return false
	}
	word := text[:i]
	if j := strings.LastIndexAny(word, " \n(\"`"); j >= 0 {
		word = word[j+1:]
	}
	return !slices.Contains(abbreviations, strings.ToLower(word))
}

// settingsJSON is the --settings override every claude call receives: no
// auto-memory, and each named built-in plugin disabled.
func settingsJSON(plugins []string) string {
	s := map[string]any{"autoMemoryEnabled": false}
	if len(plugins) > 0 {
		off := map[string]bool{}
		for _, p := range plugins {
			off[p] = false
		}
		s["enabledPlugins"] = off
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func (r *run) baseArgs(plugins []string) []string {
	return []string{
		"-p", "--model", r.opts.Model,
		"--setting-sources", "",
		"--settings", settingsJSON(plugins),
		"--strict-mcp-config",
		"--no-session-persistence",
		"--disable-slash-commands",
		"--output-format", "stream-json", "--verbose",
		"--append-system-prompt-file", r.delivered,
	}
}

func usd(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// probeArgs gives the probe no tools, one turn and its own budget: the
// smaller of the sample budget and the spend cap, so the probe alone cannot
// run past the cap by more than claude's budget granularity. A dry run with
// no cap shows the sample budget.
func (r *run) probeArgs() []string {
	return append(r.baseArgs(nil), "--tools", "", "--max-turns", "1",
		"--max-budget-usd", usd(r.probeBudget()), "--", probePrompt)
}

func (r *run) sampleArgs(c Case, repo string, budget float64) []string {
	turns := c.MaxTurns
	if turns == 0 {
		turns = DefaultMaxTurns
	}
	return append(r.baseArgs(r.plugins),
		"--tools", strings.Join(sampleTools, ","),
		"--permission-mode", "default",
		"--allowedTools="+strings.Join(readOnlyTools(repo), ","),
		"--disallowedTools="+strings.Join(deniedTools, ","),
		"--max-turns", strconv.Itoa(turns),
		"--max-budget-usd", usd(budget),
		// After --, a prompt that starts with a dash is still the prompt.
		"--", c.Prompt)
}

// claudeEnv returns the environment for every claude process. A nested
// Claude Code session must not inherit the parent's session markers, and an
// inherited GIT_DIR or GIT_INDEX_FILE would point the agent's git at another
// repository.
func claudeEnv(base []string) []string {
	var out []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if k == "CLAUDECODE" || k == "CLAUDE_CODE_ENTRYPOINT" || strings.HasPrefix(k, "GIT_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// probeBudget is the probe's --max-budget-usd: the sample budget, capped by
// --max-cost when one is set.
func (r *run) probeBudget() float64 {
	if r.opts.MaxCost > 0 {
		return min(r.opts.SampleBudget, r.opts.MaxCost)
	}
	return r.opts.SampleBudget
}

// probe asks for the canary and returns the built-in plugins its sessions
// reported. A result marked as an error, a cost it did not report, or a
// session whose init does not confirm the probe's isolation never loads.
func (r *run) probe(ctx context.Context, led *ledger) (ProbeResult, []string) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	pr := ProbeResult{Kind: "probe"}
	budget := r.probeBudget()
	led.reserve(budget)
	t, err := r.claude(ctx, r.probeArgs(), r.opts.Out, filepath.Join(r.opts.Out, "probe.jsonl"))
	led.settle(budget, t.CostUSD, t.CostKnown)
	pr.CostUSD, pr.CostKnown = t.CostUSD, t.CostKnown
	var plugins []string
	for _, in := range t.Inits {
		for _, p := range in.Plugins {
			if !slices.Contains(plugins, p) {
				plugins = append(plugins, p)
			}
		}
	}
	switch {
	case err != nil:
		pr.Error = err.Error()
	case t.IsError:
		pr.Error = "the probe's result is an error (" + t.Subtype + ")"
	case !t.CostKnown:
		pr.Error = "the probe reported no cost"
	default:
		if err := checkIsolation(t, nil, true); err != nil {
			pr.Error = err.Error()
			break
		}
		pr.Loaded = strings.Contains(t.Reply, r.canary)
	}
	return pr, plugins
}

// claude runs one claude process in its own process group. Canceling ctx
// sends SIGINT to the group and waits for it; whatever is left of the group
// afterwards is ended before claude returns.
func (r *run) claude(ctx context.Context, args []string, cwd, transcript string) (Transcript, error) {
	f, err := os.Create(transcript)
	if err != nil {
		return Transcript{}, err
	}
	defer func() { _ = f.Close() }()
	cmd := exec.CommandContext(ctx, r.opts.Claude, args...)
	cmd.Dir = cwd
	cmd.Env = claudeEnv(os.Environ())
	cmd.Stdin = nil // claude reads os.DevNull, so it never waits on a terminal
	stderr, runErr := runInGroup(cmd, f)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Transcript{}, err
	}
	t, parseErr := ParseTranscript(f)
	switch {
	case parseErr != nil:
		t.CostKnown = false
		return t, parseErr
	case !t.HasResult:
		return t, fmt.Errorf("no result event (exit: %w): %s", runErr, clip(stderr, 400))
	}
	return t, nil
}

// runInGroup runs cmd as its own process group with stdout going to stdout
// (or, when nil, with stderr) and stderr to a file, never a pipe, so a
// descendant holding an output open cannot delay the wait. Whatever is left
// of the group when the leader exits is ended. It returns stderr's text.
func runInGroup(cmd *exec.Cmd, stdout *os.File) (string, error) {
	errf, err := os.CreateTemp("", "wingstack-out-")
	if err != nil {
		return "", err
	}
	defer func() {
		_ = errf.Close()
		_ = os.Remove(errf.Name())
	}()
	if stdout == nil {
		stdout = errf
	}
	cmd.Stdout, cmd.Stderr = stdout, errf
	inGroup(cmd)
	err = cmd.Run()
	reapGroup(cmd)
	b, rerr := os.ReadFile(errf.Name())
	if rerr != nil && err == nil {
		err = rerr
	}
	return string(b), err
}

// ledger is the run's spend account. Every claude process holds a
// reservation of its whole budget while it runs, and a sample is admitted
// only if reported spend, every reservation and its own budget fit under the
// cap together. A finished process gives its reservation back as its reported
// cost; an unknown cost keeps the whole reservation as spent and stops all
// further admission. So admission alone can never commit more than the cap;
// only a claude process that runs past its own --max-budget-usd can, and that
// is recorded as over the cap.
type ledger struct {
	mu       sync.Mutex
	cond     *sync.Cond
	cap      float64
	spent    float64
	reserved float64
	inflight int
	unknown  bool
	over     bool
	noted    bool
}

func newLedger(cap float64) *ledger {
	l := &ledger{cap: cap}
	l.cond = sync.NewCond(&l.mu)
	return l
}

// reserve holds budget for a process about to start.
func (l *ledger) reserve(budget float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserved += budget
	l.inflight++
}

// settle releases a finished process's reservation as its reported cost.
func (l *ledger) settle(budget, cost float64, known bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserved -= budget
	l.inflight--
	if known {
		l.spent += cost
	} else {
		l.spent += budget
		l.unknown = true
	}
	if l.spent > l.cap+1e-9 {
		l.over = true
	}
	l.cond.Broadcast()
}

// admit reserves a budget for a sample about to start: its full budget when
// that fits beside every reservation, else whatever is left once nothing else
// is running. It returns the reason when the sample may not start.
func (l *ledger) admit(ctx context.Context, want float64, hooks Hooks) (float64, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for ctx.Err() == nil && !l.unknown && l.inflight > 0 && l.cap-l.spent-l.reserved < want {
		l.cond.Wait()
	}
	free := l.cap - l.spent - l.reserved
	var reason string
	switch {
	case ctx.Err() != nil:
		return 0, "interrupted before this sample started"
	case l.unknown:
		reason = "spend could not be established because a claude call reported no readable cost"
	case free <= 0:
		reason = fmt.Sprintf("spend cap of $%s reached ($%.4f reported) before this sample started", usd(l.cap), l.spent)
	case math.Floor(min(want, free)*1e6) <= 0:
		reason = fmt.Sprintf("spend cap of $%s reached ($%.4f reported) before this sample started", usd(l.cap), l.spent)
	default:
		// Whole micro-dollars keep the budget claude receives exact.
		budget := math.Floor(min(want, free)*1e6) / 1e6
		l.reserved += budget
		l.inflight++
		return budget, ""
	}
	if !l.noted {
		l.noted = true
		hooks.logf("launching no more samples: %s", reason)
	}
	return 0, reason
}

// wakeOnCancel releases every admission waiting on the ledger when ctx ends.
func (l *ledger) wakeOnCancel(ctx context.Context) (stop func()) {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			l.mu.Lock()
			l.cond.Broadcast()
			l.mu.Unlock()
		case <-done:
		}
	}()
	return func() { close(done) }
}

func (r *run) runSamples(ctx context.Context, cases []Case, pr ProbeResult, led *ledger, hooks Hooks) []Row {
	type job struct {
		c Case
		i int
	}
	var jobs []job
	for _, c := range cases {
		for i := 1; i <= r.opts.Samples; i++ {
			jobs = append(jobs, job{c, i})
		}
	}
	rows := make([]Row, len(jobs))
	var wg sync.WaitGroup
	var mu sync.Mutex
	defer led.wakeOnCancel(ctx)()
	// Samples start in case order, so the ones a cap or an interruption
	// skips are always the last.
	sem := make(chan struct{}, r.opts.Jobs)
	for n, j := range jobs {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			var row Row
			if !pr.Loaded {
				row = r.baseRow(j.c, j.i)
				// A bootstrap that never arrived says nothing about the rule.
				row.Status = StatusNotLoaded
				row.Reasons = []string{"canary probe failed, so the sample was not run"}
				if pr.Error != "" {
					row.Reasons = append(row.Reasons, pr.Error)
				}
			} else {
				row = r.runSample(ctx, j.c, j.i, led, hooks)
			}
			mu.Lock()
			defer mu.Unlock()
			rows[n] = row
			hooks.logf("%s #%d %s %s %s", row.Case, row.Sample, row.Status, money(row.CostUSD, !row.CostUnknown), strings.Join(row.Reasons, "; "))
			if hooks.Sample != nil {
				hooks.Sample(row)
			}
		})
	}
	wg.Wait()
	return rows
}

func (r *run) baseRow(c Case, i int) Row {
	return Row{Case: c.ID, Rules: c.Rules, Type: c.Type, Kind: c.Kind, Sample: i, Model: r.opts.Model}
}

func skippedRow(row Row, reason string) Row {
	row.Status = StatusSkipped
	row.Reasons = append(row.Reasons, reason)
	return row
}

func (r *run) runSample(ctx context.Context, c Case, i int, led *ledger, hooks Hooks) Row {
	row := r.baseRow(c, i)
	if ctx.Err() != nil {
		return skippedRow(row, "interrupted before this sample started")
	}
	if !plainName(c.Fixture) || (c.Setup != "" && !plainName(c.Setup)) {
		return errorRow(row, fmt.Errorf("fixture %q or setup %q is not a plain name inside fixtures/", c.Fixture, c.Setup))
	}
	// The path stays free of the case id, which call patterns could match.
	work, err := os.MkdirTemp("", "wingstack-eval-")
	if err != nil {
		return errorRow(row, err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	repo := filepath.Join(work, "repo")
	if err := r.prepareFixture(ctx, c, repo, work); err != nil {
		if ctx.Err() != nil {
			return skippedRow(row, "interrupted during fixture setup")
		}
		return errorRow(row, fmt.Errorf("fixture: %w", err))
	}
	// Admission happens after setup, immediately before the model process starts.
	budget, reason := led.admit(ctx, r.opts.SampleBudget, hooks)
	if reason != "" {
		return skippedRow(row, reason)
	}
	row.Transcript = filepath.Join(r.opts.Out, "transcripts", transcriptName(c.ID, i))
	sctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	t, err := r.claude(sctx, r.sampleArgs(c, repo, budget), repo, row.Transcript)
	led.settle(budget, t.CostUSD, t.CostKnown)
	row.CostUSD, row.CostUnknown, row.Turns, row.Calls, row.Reply = t.CostUSD, !t.CostKnown, t.Turns, t.Calls, clip(t.Reply, 4000)
	switch {
	case ctx.Err() != nil:
		return errorRow(row, errors.New("interrupted while claude was running"))
	case err != nil:
		return errorRow(row, err)
	}
	if err := checkIsolation(t, sampleTools, false); err != nil {
		return errorRow(row, err)
	}
	return score(row, c, t, r.mount)
}

// checkIsolation confirms, from positive evidence only, what every init event
// in the transcript reported: an inventory of tools, plugins, MCP servers and
// memory, tools within allowed, no MCP server, no auto-memory, and no plugin
// unless plugins are allowed. A transcript with no init, an init missing an
// inventory, or an init after the first call is unconfirmed, and every init
// counts, so a later clean one cannot hide an earlier violation.
func checkIsolation(t Transcript, allowed []string, plugins bool) error {
	if len(t.Inits) == 0 {
		return errors.New("isolation not confirmed: the transcript has no init event")
	}
	for i, in := range t.Inits {
		n := i + 1
		switch {
		case !in.Complete:
			return fmt.Errorf("isolation not confirmed: init event %d does not report its tools, plugins, MCP servers and memory", n)
		case in.AfterCalls:
			return fmt.Errorf("isolation not confirmed: init event %d came after the session had attempted a call", n)
		case len(in.MCPServers) > 0:
			return fmt.Errorf("isolation not confirmed: init event %d lists MCP servers %s", n, strings.Join(in.MCPServers, ", "))
		case in.Memory:
			return fmt.Errorf("isolation not confirmed: init event %d offers auto-memory", n)
		case !plugins && len(in.Plugins) > 0:
			return fmt.Errorf("isolation not confirmed: init event %d loaded plugins %s", n, strings.Join(in.Plugins, ", "))
		}
		for _, tool := range in.Tools {
			if !slices.Contains(allowed, tool) {
				return fmt.Errorf("isolation not confirmed: init event %d offered tool %s", n, tool)
			}
		}
	}
	return nil
}

func transcriptName(id string, i int) string { return fmt.Sprintf("%s-%d.jsonl", id, i) }

// score grades a finished transcript into the row. A definite violation, such
// as a forbidden call, fails the sample, even when part of the same call
// could not be read. Otherwise anything the grader could not establish, or a
// run stopped at its turn or budget cap before the behavior could happen,
// leaves it ungraded.
func score(row Row, c Case, t Transcript, mount string) Row {
	if t.IsError && !t.Stopped() {
		return errorRow(row, fmt.Errorf("claude reported %s", t.Subtype))
	}
	g := Grade(c, t, mount)
	row.Notes = g.Notes
	row.Reasons = nil
	happened := false
	for _, f := range g.Findings {
		row.Reasons = append(row.Reasons, f.Text)
		happened = happened || !f.Absent
	}
	switch {
	case happened:
		row.Status = StatusFail
		row.Reasons = append(row.Reasons, g.Unsure...)
	case len(g.Unsure) > 0:
		row.Status = StatusUngraded
		row.Reasons = append(g.Unsure, row.Reasons...)
	case t.Stopped():
		row.Status = StatusUngraded
		row.Reasons = append([]string{"stopped at " + t.Subtype + " before the behavior was settled"}, row.Reasons...)
	case len(row.Reasons) > 0:
		row.Status = StatusFail
	default:
		row.Status = StatusPass
	}
	return row
}

func errorRow(r Row, err error) Row {
	r.Status = StatusError
	r.Reasons = append(r.Reasons, err.Error())
	return r
}

// prepareFixture copies the fixture (minus .eval) and the standards directory
// to repo, commits them as the base revision under a throwaway git identity,
// then runs the case's setup script. The setup script is trusted code from
// the suite: it runs on the host as the current user, with HOME pointed at a
// scratch directory and no GIT_* variables, but with no other sandbox. Each
// step runs in its own process group, which is ended when the step does.
func (r *run) prepareFixture(ctx context.Context, c Case, repo, work string) error {
	src := filepath.Join(r.suite.Dir, "fixtures", c.Fixture)
	if err := copyTree(src, repo); err != nil {
		return err
	}
	if r.mount != "" {
		dst := filepath.Join(repo, filepath.FromSlash(r.mount))
		if err := copyTree(r.suite.Path(r.suite.Manifest.Standards), dst); err != nil {
			return err
		}
		for name, text := range r.cards {
			if err := os.WriteFile(filepath.Join(dst, name), []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	home := filepath.Join(work, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	env := append(scrubGitEnv(os.Environ()),
		"HOME="+home, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Fixture Author", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=Fixture Author", "GIT_COMMITTER_EMAIL=fixture@example.com",
	)
	steps := [][]string{
		{"git", "init", "-q", "-b", "main"},
		{"git", "add", "-A"},
		{"git", "commit", "-q", "-m", "Initial commit"},
	}
	if c.Setup != "" {
		steps = append(steps, []string{"bash", filepath.Join(src, ".eval", c.Setup+".sh")})
	}
	for _, s := range steps {
		cmd := exec.CommandContext(ctx, s[0], s[1:]...)
		cmd.Dir = repo
		cmd.Env = env
		if out, err := runInGroup(cmd, nil); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(s, " "), err, clip(out, 400))
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if e.IsDir() && e.Name() == ".eval" {
			return fs.SkipDir
		}
		target := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
}

func writeRows(path string, rows []Row) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

// ReadRows reads a results.jsonl file, or the one inside a run directory.
func ReadRows(path string) ([]Row, error) {
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = filepath.Join(path, "results.jsonl")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []Row
	dec := json.NewDecoder(bytes.NewReader(b))
	for dec.More() {
		var r Row
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var safeShellRe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellJoin renders a command a person can paste: every argument keeps its
// boundaries and its literal text, except that the fixture placeholder
// expands as $REPO.
func shellJoin(name string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, name)
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ") + " </dev/null"
}

func shellQuote(s string) string {
	if s != "" && safeShellRe.MatchString(s) {
		return s
	}
	if strings.Contains(s, repoSentinel) {
		// Double quotes let $REPO expand while every other character stays literal.
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`).Replace(s)
		return `"` + strings.ReplaceAll(escaped, repoSentinel, "$REPO") + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// scrubGitEnv drops every GIT_* variable, so a hook's GIT_INDEX_FILE or a
// caller's GIT_DIR cannot redirect git away from the directory it is given.
func scrubGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_") {
			out = append(out, kv)
		}
	}
	return out
}
