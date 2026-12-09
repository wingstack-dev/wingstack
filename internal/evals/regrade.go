package evals

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Regrade scores the transcripts of an earlier run again with the current
// suite's graders and writes results.jsonl and summary.md under out. It calls
// no model. Only rows that ended pass, fail or ungraded are graded again;
// every other row (not loaded, skipped, an error or an interruption) keeps
// its earlier status, and a case no longer in the suite stays in the report
// as an error, so neither can turn into a clean pass.
func Regrade(s *Suite, from, out string, hooks Hooks) (*Result, error) {
	if from == "" || out == "" {
		return nil, errors.New("--from and --out are required")
	}
	fromAbs, err := filepath.Abs(from)
	if err != nil {
		return nil, err
	}
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return nil, err
	}
	if fromAbs == outAbs {
		return nil, errors.New("--out must differ from --from, so the earlier results stay as they were")
	}
	if err := validateSuite(s); err != nil {
		return nil, err
	}
	if err := refuseUsedOut(outAbs); err != nil {
		return nil, err
	}
	prior, err := ReadRows(fromAbs)
	if err != nil {
		return nil, err
	}
	if len(prior) == 0 {
		return nil, fmt.Errorf("%s holds no results to regrade", fromAbs)
	}
	var rec RunRecord
	if err := decodeStrict(filepath.Join(fromAbs, "run.json"), &rec); err != nil {
		return nil, fmt.Errorf("read the earlier run's run.json: %w", err)
	}
	mount, err := s.Mount()
	if err != nil {
		return nil, err
	}
	// A run directory written before probe_cost_known existed still holds the
	// probe's raw result, which is the evidence for its cost.
	if !rec.ProbeCostKnown {
		if f, err := os.Open(filepath.Join(fromAbs, "probe.jsonl")); err == nil {
			t, perr := ParseTranscript(f)
			_ = f.Close()
			if perr == nil && t.HasResult && t.CostKnown {
				rec.ProbeCostUSD, rec.ProbeCostKnown = t.CostUSD, true
			}
		}
	}
	if err := claimOut(outAbs); err != nil {
		return nil, err
	}

	var cases []Case
	seen := map[string]bool{}
	addCase := func(c Case) {
		if !seen[c.ID] {
			seen[c.ID] = true
			cases = append(cases, c)
		}
	}
	rows := make([]Row, 0, len(prior))
	for _, p := range prior {
		c, ok := s.CaseByID(p.Case)
		if !ok {
			addCase(Case{ID: p.Case, Rules: p.Rules, Type: p.Type, Kind: p.Kind})
			row := p
			row.Reasons, row.Notes = nil, nil
			rows = append(rows, errorRow(row, fmt.Errorf("case %s is no longer in the suite", p.Case)))
			continue
		}
		addCase(c)
		// Only a sample that ran to a graded outcome is graded again. An error,
		// an interruption, a skip or an unloaded bootstrap stays exactly as it
		// was, whatever its transcript file holds.
		if p.Transcript == "" || (p.Status != StatusPass && p.Status != StatusFail && p.Status != StatusUngraded) {
			rows = append(rows, p)
			continue
		}
		row := Row{Case: c.ID, Rules: c.Rules, Type: c.Type, Kind: c.Kind, Sample: p.Sample, Model: p.Model, CostUSD: p.CostUSD, CostUnknown: p.CostUnknown}
		row.Transcript = filepath.Join(fromAbs, "transcripts", filepath.Base(p.Transcript))
		row = regradeOne(row, c, mount)
		hooks.logf("%s #%d %s (was %s) %v", row.Case, row.Sample, row.Status, p.Status, row.Reasons)
		if hooks.Sample != nil {
			hooks.Sample(row)
		}
		rows = append(rows, row)
	}
	h := SummaryHeader{
		Title: "Instruction eval (regraded)", Model: rec.Model, Samples: rec.Samples,
		Started:   rec.Started + "; regraded " + time.Now().UTC().Format(time.RFC3339) + " from `" + fromAbs + "`",
		Bootstrap: rec.Bootstrap, BootstrapSHA: rec.BootstrapSHA, Ablate: rec.Ablate, SpendCap: rec.MaxCost,
		Baseline: fromAbs,
	}
	h.Interrupted, h.OverCap = rec.Interrupted, rec.OverCap
	return finish(outAbs, h, cases, rows, prior, rec.ProbeCostUSD, !rec.ProbeCostKnown, rec.OverCap)
}

// regradeOne scores one saved transcript with the same checks a run applies.
func regradeOne(row Row, c Case, mount string) Row {
	f, err := os.Open(row.Transcript)
	if err != nil {
		return errorRow(row, err)
	}
	defer func() { _ = f.Close() }()
	t, err := ParseTranscript(f)
	row.Turns, row.Calls, row.Reply = t.Turns, t.Calls, clip(t.Reply, 4000)
	switch {
	case err != nil:
		return errorRow(row, err)
	case !t.HasResult:
		return errorRow(row, errors.New("transcript has no result event"))
	}
	if err := checkIsolation(t, sampleTools, false); err != nil {
		return errorRow(row, err)
	}
	return score(row, c, t, mount)
}
