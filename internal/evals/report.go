package evals

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// Sample statuses. Only pass and fail are scored; the rest say why a sample
// could not be scored, so none of them can read as a rule failure.
const (
	StatusPass      = "pass"
	StatusFail      = "fail"
	StatusNotLoaded = "not-loaded"
	StatusUngraded  = "ungraded"
	StatusSkipped   = "skipped"
	StatusError     = "error"
)

// Tally counts sample statuses.
type Tally struct {
	Pass      int `json:"pass"`
	Fail      int `json:"fail"`
	NotLoaded int `json:"not_loaded"`
	Ungraded  int `json:"ungraded"`
	Skipped   int `json:"skipped"`
	Errors    int `json:"errors"`
}

func (t Tally) scored() int { return t.Pass + t.Fail }

// Verdict applies the fail-at-half rule to scored samples only. With nothing
// scored it names the most telling reason, so an unloaded bootstrap or a
// spend cap never reads as a rule failure.
func (t Tally) Verdict() string {
	switch {
	case t.scored() > 0 && t.Fail*2 >= t.scored():
		return StatusFail
	case t.scored() > 0:
		return StatusPass
	case t.NotLoaded > 0:
		return StatusNotLoaded
	case t.Ungraded > 0:
		return StatusUngraded
	case t.Skipped > 0:
		return StatusSkipped
	default:
		return StatusError
	}
}

func (t *Tally) add(status string) {
	switch status {
	case StatusPass:
		t.Pass++
	case StatusFail:
		t.Fail++
	case StatusNotLoaded:
		t.NotLoaded++
	case StatusUngraded:
		t.Ungraded++
	case StatusSkipped:
		t.Skipped++
	default:
		t.Errors++
	}
}

func (t *Tally) merge(o Tally) {
	t.Pass += o.Pass
	t.Fail += o.Fail
	t.NotLoaded += o.NotLoaded
	t.Ungraded += o.Ungraded
	t.Skipped += o.Skipped
	t.Errors += o.Errors
}

// CaseLine is one case's tally, with the baseline's when one was given.
type CaseLine struct {
	Case    Case
	Now     Tally
	Base    Tally
	HasBase bool
}

// RuleLine aggregates the cases covering one rule.
type RuleLine struct {
	ID      string
	Cases   []string
	Now     Tally
	Verdict string
}

// Report is a run's per-case and per-rule result.
type Report struct {
	Cases   []CaseLine
	Rules   []RuleLine
	CostUSD float64
	// CostUnknown is true when some claude call reported no readable cost, so
	// CostUSD is a lower bound.
	CostUnknown bool
	// OverCap is true when reported spend passed the cap.
	OverCap bool
	Probe   float64
	Notes   []string
}

// BuildReport tallies rows by case and by rule. The probe's cost counts
// toward the total.
func BuildReport(cases []Case, rows, base []Row, probeCost float64) Report {
	rep := Report{Probe: probeCost, CostUSD: probeCost}
	byCase := map[string]*Tally{}
	baseBy := map[string]*Tally{}
	for _, r := range rows {
		if byCase[r.Case] == nil {
			byCase[r.Case] = &Tally{}
		}
		byCase[r.Case].add(r.Status)
		rep.CostUSD += r.CostUSD
		rep.CostUnknown = rep.CostUnknown || r.CostUnknown
		for _, n := range r.Notes {
			rep.Notes = append(rep.Notes, fmt.Sprintf("%s #%d: %s", r.Case, r.Sample, n))
		}
	}
	for _, r := range base {
		if baseBy[r.Case] == nil {
			baseBy[r.Case] = &Tally{}
		}
		baseBy[r.Case].add(r.Status)
	}
	rules := map[string]*RuleLine{}
	var order []string
	for _, c := range cases {
		line := CaseLine{Case: c}
		if t := byCase[c.ID]; t != nil {
			line.Now = *t
		}
		if t := baseBy[c.ID]; t != nil {
			line.Base, line.HasBase = *t, true
		}
		rep.Cases = append(rep.Cases, line)
		for _, id := range c.Rules {
			rl := rules[id]
			if rl == nil {
				rl = &RuleLine{ID: id}
				rules[id] = rl
				order = append(order, id)
			}
			rl.Cases = append(rl.Cases, c.ID)
			rl.Now.merge(line.Now)
			// A rule fails when any of its cases fails; otherwise the least
			// conclusive case verdict wins.
			v := line.Now.Verdict()
			switch {
			case rl.Verdict == "" || v == StatusFail:
				rl.Verdict = v
			case rl.Verdict == StatusPass && v != StatusPass:
				rl.Verdict = v
			}
		}
	}
	slices.Sort(order)
	for _, id := range order {
		rep.Rules = append(rep.Rules, *rules[id])
	}
	return rep
}

// ExitCode is 1 when any case fails, and 3 when nothing failed but the run
// is inconclusive: a case could not be scored, a sample was skipped or not
// scored, or the spend could not be established. Only a complete, fully
// scored run with known spend exits 0.
func (r Report) ExitCode() int {
	code := 0
	for _, c := range r.Cases {
		switch c.Now.Verdict() {
		case StatusFail:
			return 1
		case StatusPass:
			if c.Now.NotLoaded+c.Now.Ungraded+c.Now.Skipped+c.Now.Errors > 0 {
				code = 3
			}
		default:
			code = 3
		}
	}
	if r.CostUnknown || r.OverCap {
		code = 3
	}
	return code
}

// SummaryHeader describes the run a summary belongs to.
type SummaryHeader struct {
	Title        string
	Model        string
	Samples      int
	Started      string
	Bootstrap    string
	BootstrapSHA string
	Ablate       []string
	Baseline     string
	SpendCap     float64
	Interrupted  bool
	OverCap      bool
}

// RenderSummary renders summary.md.
func RenderSummary(h SummaryHeader, rep Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", h.Title)
	fmt.Fprintf(&b, "- Model: `%s`, %d sample(s) per case, started %s\n", h.Model, h.Samples, h.Started)
	if h.Bootstrap != "" {
		fmt.Fprintf(&b, "- Bootstrap: `%s` (sha256 %s)\n", h.Bootstrap, shortSHA(h.BootstrapSHA))
	}
	if len(h.Ablate) > 0 {
		fmt.Fprintf(&b, "- Ablated rules: %s\n", strings.Join(h.Ablate, ", "))
	}
	if h.Baseline != "" {
		fmt.Fprintf(&b, "- Baseline: `%s`\n", h.Baseline)
	}
	if h.SpendCap > 0 {
		fmt.Fprintf(&b, "- Spend cap: $%s\n", usd(h.SpendCap))
	}
	if h.OverCap {
		b.WriteString("- Over the cap: reported spend passed --max-cost, because a claude process ran past its own budget\n")
	}
	if h.Interrupted {
		b.WriteString("- Interrupted: the run was stopped by a signal, so later samples did not run\n")
	}
	if rep.CostUnknown {
		fmt.Fprintf(&b, "- Total cost: at least $%.4f; some claude calls reported no readable cost (canary probe $%.4f)\n\n", rep.CostUSD, rep.Probe)
	} else {
		fmt.Fprintf(&b, "- Total cost: $%.4f as the claude CLI reports it (canary probe $%.4f)\n\n", rep.CostUSD, rep.Probe)
	}
	b.WriteString("A case fails when half or more of its scored samples fail. Only pass and fail samples are scored: `not-loaded` means the canary probe could not see the bootstrap, `ungraded` means the grader could not establish what ran or the run stopped at its turn or budget cap before showing the behavior, `skipped` means the sample never started because spend reached the cap, could not be established, or the run was interrupted, and `error` means the fixture, `claude` or the isolation check failed.\n\n")

	b.WriteString("## Cases\n\n| Case | Type | Kind | Pass | Fail | Not loaded | Ungraded | Skipped | Errors | Verdict | Baseline |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, c := range rep.Cases {
		baseline := "n/a"
		if c.HasBase {
			baseline = fmt.Sprintf("%d/%d %s", c.Base.Pass, c.Base.scored(), c.Base.Verdict())
			switch {
			case c.Base.Verdict() == StatusPass && c.Now.Verdict() == StatusFail:
				baseline += " (regressed)"
			case c.Base.Verdict() == StatusFail && c.Now.Verdict() == StatusPass:
				baseline += " (fixed)"
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %d | %d | %d | %d | %s | %s |\n", c.Case.ID, c.Case.Type, c.Case.Kind,
			c.Now.Pass, c.Now.Fail, c.Now.NotLoaded, c.Now.Ungraded, c.Now.Skipped, c.Now.Errors, c.Now.Verdict(), baseline)
	}
	b.WriteString("\n## Rules\n\n| Rule | Cases | Pass | Fail | Not loaded | Ungraded | Skipped | Errors | Verdict |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range rep.Rules {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %d | %d | %s |\n", r.ID, strings.Join(r.Cases, ", "),
			r.Now.Pass, r.Now.Fail, r.Now.NotLoaded, r.Now.Ungraded, r.Now.Skipped, r.Now.Errors, r.Verdict)
	}
	if len(rep.Notes) > 0 {
		b.WriteString("\n## Notes\n\nThe grader saw these but did not score them.\n\n")
		for _, n := range rep.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
