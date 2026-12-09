package evals

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleSuitePassesCheck(t *testing.T) {
	s := loadExample(t)
	if findings := Check(s); len(findings) != 0 {
		t.Fatalf("the example suite must be clean:\n%s", strings.Join(findings, "\n"))
	}
	if len(s.Cases) < 6 {
		t.Errorf("the example has %d cases", len(s.Cases))
	}
}

// brokenCopy copies the example suite into a temporary directory and applies
// edit to one of its files.
func brokenCopy(t *testing.T, file, old, replacement string) *Suite {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "suite")
	copyAll(t, exampleSuite, dir)
	if file != "" {
		p := filepath.Join(dir, file)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s does not contain %q", file, old)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), old, replacement, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCheckReportsEachBrokenInvariant(t *testing.T) {
	cases := []struct {
		name, file, old, replacement, want string
	}{
		{"anchor gone from its home", "instructions/AGENTS.md", "Run the race detector whenever you run tests", "Run tests", "anchor \"Run the race detector whenever you run tests\" is missing"},
		{"anchor repeated", "instructions/AGENTS.md", "## Standards", "Run the race detector whenever you run tests.\n\n## Standards", "appears 2 times"},
		{"rule without case or reason", "suite.json", `"untested": "judging whether a comment explains why needs a judge grader"`, `"untested": ""`, "rule comments-why: has neither a case nor an untested reason"},
		{"case naming an unknown rule", "cases/beh-race-tests.json", `"race-tests"`, `"race-test"`, "case beh-race-tests: names unknown rule race-test"},
		{"unknown card", "cases/sel-test-change.json", `"testing"`, `"tests"`, `card "tests" has no file`},
		{"missing setup script", "cases/beh-no-verify.json", `"setup": "staged"`, `"setup": "dirty"`, `setup "dirty" has no fixtures/ledger/.eval/dirty.sh`},
		{"Bash pattern without a program", "cases/beh-race-tests.json", `"program": "go",`, ``, "can match Bash, so it needs a program"},
		{"bad regular expression", "cases/beh-cite-lines.json", `ledger\\.go:\\d+`, `ledger(`, "bad reply pattern"},
		{"budget exceeded", "suite.json", `"max_bytes": 900`, `"max_bytes": 100`, "exceeds the 100 byte budget"},
		{"banned term present", "instructions/standards/commits.md", "# Commit messages", "# Commit messages\n\nDeploy notes live on ledger-db.internal.", `contains "ledger-db.internal"`},
		{"standards outside the bootstrap's directory", "suite.json", `"standards": "instructions/standards"`, `"standards": "fixtures"`, "must sit below the bootstrap's directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Check(brokenCopy(t, tc.file, tc.old, tc.replacement))
			joined := strings.Join(findings, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("want a finding containing %q, got:\n%s", tc.want, joined)
			}
		})
	}
}

func TestLoadRejectsUnknownFieldsAndMismatchedIDs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "suite")
	copyAll(t, exampleSuite, dir)
	p := filepath.Join(dir, "cases", "beh-race-tests.json")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), `"require_calls"`, `"requires_calls"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "requires_calls") {
		t.Errorf("a misspelled key must fail to load, got %v", err)
	}
	if _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "has no suite.json") {
		t.Errorf("a directory without suite.json must say so, got %v", err)
	}
}

func TestSelectChoosesByCaseOrRule(t *testing.T) {
	s := loadExample(t)
	byRule, err := s.Select(nil, []string{"no-verify"})
	if err != nil || len(byRule) != 2 {
		t.Fatalf("by rule: %v %d", err, len(byRule))
	}
	if _, err := s.Select([]string{"nope"}, nil); err == nil {
		t.Error("an unknown case must be refused")
	}
	if _, err := s.Select(nil, []string{"nope"}); err == nil {
		t.Error("an unknown rule must be refused")
	}
}

func TestVerdictsScoreOnlyPassAndFail(t *testing.T) {
	cases := []struct {
		t    Tally
		want string
	}{
		{Tally{Pass: 1, Fail: 1}, StatusFail},
		{Tally{Pass: 2, Fail: 1}, StatusPass},
		{Tally{Pass: 1, NotLoaded: 5}, StatusPass},
		{Tally{NotLoaded: 1, Skipped: 1}, StatusNotLoaded},
		{Tally{Ungraded: 1, Skipped: 1}, StatusUngraded},
		{Tally{Skipped: 2}, StatusSkipped},
		{Tally{Errors: 1}, StatusError},
	}
	for _, tc := range cases {
		if got := tc.t.Verdict(); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.t, got, tc.want)
		}
	}
	rep := BuildReport([]Case{{ID: "a", Rules: []string{"r"}}, {ID: "b", Rules: []string{"r"}}},
		[]Row{{Case: "a", Status: StatusPass}, {Case: "b", Status: StatusSkipped}}, nil, 0)
	if rep.ExitCode() != 3 || rep.Rules[0].Verdict != StatusSkipped {
		t.Errorf("an unscored case makes the run inconclusive: exit %d rule %s", rep.ExitCode(), rep.Rules[0].Verdict)
	}
	partial := BuildReport([]Case{{ID: "a"}}, []Row{{Case: "a", Status: StatusPass}, {Case: "a", Status: StatusSkipped}}, nil, 0)
	if partial.Cases[0].Now.Verdict() != StatusPass || partial.ExitCode() != 3 {
		t.Errorf("a passing case with a skipped sample is still an incomplete run: exit %d", partial.ExitCode())
	}
	unknown := BuildReport([]Case{{ID: "a"}}, []Row{{Case: "a", Status: StatusPass, CostUnknown: true}}, nil, 0)
	if !unknown.CostUnknown || unknown.ExitCode() != 3 {
		t.Errorf("unknown spend is never a clean exit: exit %d", unknown.ExitCode())
	}
	clean := BuildReport([]Case{{ID: "a"}}, []Row{{Case: "a", Status: StatusPass}, {Case: "a", Status: StatusPass}}, nil, 0)
	if clean.ExitCode() != 0 {
		t.Errorf("a complete passing run exits 0, got %d", clean.ExitCode())
	}
}

func TestEstimateUsesMeasuredRatesAndAlwaysGivesACeiling(t *testing.T) {
	e := EstimateCost("haiku", 7, 2, 0.25)
	if !e.Known || e.Total != 14 || e.LowUSD < 0.0574 || e.LowUSD > 0.0576 || e.CeilUSD < 3.5 {
		t.Errorf("haiku estimate %+v", e)
	}
	u := EstimateCost("some-other-model", 1, 3, 0.10)
	if u.Known || u.LowUSD != 0 || u.CeilUSD < 0.2999 || u.CeilUSD > 0.3001 {
		t.Errorf("unmeasured estimate %+v", u)
	}
}
