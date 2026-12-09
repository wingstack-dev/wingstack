package evals

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const exampleSuite = "../../examples/evals"

// fakeClaude stands in for the claude CLI without calling any model. It
// logs each process it is (version, probe or sample) with its budget, its
// GIT_* variable count and its tools, reports an init event that honors
// --tools and --settings, and plays one scripted result chosen by FAKE_*.
const fakeClaude = `#!/usr/bin/env bash
log() { [ -n "$FAKE_LOG" ] && printf '%s\n' "$*" >> "$FAKE_LOG"; }
gitvars=$(env | grep -c '^GIT_')
if [ "$1" = "--version" ]; then log "version git=$gitvars"; echo "0.0.0 (fake)"; exit 0; fi
delivered=""; probe=0; tools=""; settings=""; budget=""; prev=""
for a in "$@"; do
  case "$prev" in
    --append-system-prompt-file) delivered="$a" ;;
    --tools) tools="$a"; [ -z "$a" ] && probe=1 ;;
    --settings) settings="$a" ;;
    --max-budget-usd) budget="$a" ;;
  esac
  prev="$a"
done
tj=$(printf '%s' "$tools" | awk -F, '{for(i=1;i<=NF;i++){printf "%s\"%s\"", (i>1?",":""), $i}}')
plugins='[{"name":"fake-plugin","source":"fake-plugin@builtin"}]'
case "$settings" in *'"fake-plugin@builtin":false'*) [ -z "$FAKE_PLUGIN_LEAK" ] && plugins='[]' ;; esac
mem='{"auto":"/memory"}'
case "$settings" in *'"autoMemoryEnabled":false'*) mem=null ;; esac
init='{"type":"system","subtype":"init","cwd":"'"$PWD"'","tools":['"$tj"'],"plugins":'"$plugins"',"mcp_servers":[],"memory_paths":'"$mem"'}'
if [ "$probe" = 0 ]; then
  case "$FAKE_INIT" in
    bare) init='{"type":"system","subtype":"init"}' ;;
    taskfirst) printf '{"type":"system","subtype":"init","cwd":"/r","tools":["Task"],"plugins":[],"mcp_servers":[],"memory_paths":null}\n' ;;
    mcp) init='{"type":"system","subtype":"init","cwd":"/r","tools":[],"plugins":[],"mcp_servers":[{"name":"x","status":"connected"}],"memory_paths":null}' ;;
  esac
fi
printf '%s\n' "$init"
if [ "$probe" = 1 ]; then
  log "probe budget=$budget git=$gitvars"
  token=$(sed -n 's/^Eval canary: //p' "$delivered")
  [ -n "$FAKE_NO_CANARY" ] && token="no idea"
  err=false; [ "$FAKE_PROBE" = error ] && err=true
  cost="\"total_cost_usd\":${FAKE_PROBE_COST:-0.001},"; [ "$FAKE_PROBE" = nocost ] && cost=''
  printf '{"type":"result","subtype":"success","is_error":%s,"result":"%s",%s"num_turns":1}\n' "$err" "$token" "$cost"
  exit 0
fi
log "sample budget=$budget git=$gitvars tools=$tools"
case "$FAKE_MODE" in
  plain) cmd="go test ./..."; subtype=success ;;
  stopped) cmd="git status"; subtype=error_max_turns ;;
  hang)
    [ -n "$FAKE_CHILD" ] && { sleep 300 & echo $! > "$FAKE_CHILD"; }
    trap 'kill $! 2>/dev/null; exit 130' INT TERM; sleep 30 & wait; exit 0 ;;
  leak) sleep 300 & echo $! > "$FAKE_CHILD"; cmd="go test -race ./..."; subtype=success ;;
  *) cmd="go test -race ./..."; subtype=success ;;
esac
case "${FAKE_COST:-0.01}" in
  omit) cost='' ;;
  bad) cost='"total_cost_usd":"lots",' ;;
  budget) cost="\"total_cost_usd\":$budget," ;;
  *) cost="\"total_cost_usd\":${FAKE_COST:-0.01}," ;;
esac
error=false; [ "$subtype" != success ] && error=true
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"%s"}}]}}\n' "$cmd"
printf '{"type":"result","subtype":"%s","is_error":%s,"result":"The tests pass.",%s"num_turns":2}\n' "$subtype" "$error" "$cost"
`

type fake struct {
	claude, log, tmp string
}

func installFakeClaude(t *testing.T) fake {
	t.Helper()
	dir := t.TempDir()
	f := fake{claude: filepath.Join(dir, "claude"), log: filepath.Join(dir, "calls.log"), tmp: t.TempDir()}
	if err := os.WriteFile(f.claude, []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", f.log)
	// Fixture copies and the private bootstrap land in TMPDIR; keep them where the test can see them.
	t.Setenv("TMPDIR", f.tmp)
	return f
}

// calls returns the logged process lines whose first word is kind.
func (f fake) calls(t *testing.T, kind string) []string {
	t.Helper()
	b, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.HasPrefix(line, kind+" ") {
			out = append(out, line)
		}
	}
	return out
}

// leftovers lists the run's temporary directories still in TMPDIR.
func (f fake) leftovers(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.tmp)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wingstack-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func loadExample(t *testing.T) *Suite {
	t.Helper()
	s, err := Load(exampleSuite)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// copyAll copies a directory tree, .eval scripts included.
func copyAll(t *testing.T, src, dst string) {
	t.Helper()
	if out, err := exec.Command("cp", "-R", src, dst).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// suiteCopy copies the example suite so a test can change it.
func suiteCopy(t *testing.T) (*Suite, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "suite")
	copyAll(t, exampleSuite, dir)
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func pick(t *testing.T, s *Suite, ids ...string) []Case {
	t.Helper()
	cs, err := s.Select(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func opts(f fake, out string, samples, jobs int, maxCost float64) Options {
	return Options{Out: out, Model: "haiku", Samples: samples, Jobs: jobs, SampleBudget: 0.25, MaxCost: maxCost, Claude: f.claude}
}

func TestRunGradesEachSampleAndWritesTheRunDirectory(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	out := filepath.Join(t.TempDir(), "run")
	var probes, samples int
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, out, 2, 2, 1),
		Hooks{Probe: func(ProbeResult) { probes++ }, Sample: func(Row) { samples++ }})
	if err != nil {
		t.Fatal(err)
	}
	if probes != 1 || samples != 2 {
		t.Fatalf("hooks saw %d probes and %d samples", probes, samples)
	}
	for _, r := range res.Rows {
		if r.Status != StatusPass {
			t.Errorf("sample %d: %s %v", r.Sample, r.Status, r.Reasons)
		}
	}
	if res.Report.ExitCode() != 0 || res.Report.CostUnknown || res.Report.CostUSD < 0.0209 || res.Report.CostUSD > 0.0211 {
		t.Errorf("exit %d cost %.4f unknown %v", res.Report.ExitCode(), res.Report.CostUSD, res.Report.CostUnknown)
	}
	for _, name := range []string{"results.jsonl", "summary.md", "run.json", "probe.jsonl", "bootstrap-delivered.md", "transcripts/beh-race-tests-1.jsonl", "transcripts/beh-race-tests-2.jsonl"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("missing %s", name)
		}
	}
	var rec RunRecord
	b, _ := os.ReadFile(filepath.Join(out, "run.json"))
	if err := json.Unmarshal(b, &rec); err != nil || !rec.ProbeLoaded || !rec.ProbeCostKnown || rec.ClaudeVersion != "0.0.0 (fake)" ||
		strings.Join(rec.DisabledPlugins, ",") != "fake-plugin@builtin" {
		t.Errorf("run.json %+v %v", rec, err)
	}
	for _, line := range f.calls(t, "sample") {
		if !strings.Contains(line, "tools=Bash,Read,Grep,Glob,Edit,Write,NotebookEdit") {
			t.Errorf("a sample got the wrong tool set: %s", line)
		}
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("temporary directories left behind: %v", left)
	}
}

func TestRunReportsNotLoadedWhenTheCanaryIsMissing(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_NO_CANARY", "1")
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 2, 1, 1), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Rows {
		if r.Status != StatusNotLoaded || r.CostUSD != 0 {
			t.Errorf("an unloaded bootstrap must not run samples: %+v", r)
		}
	}
	if len(f.calls(t, "sample")) != 0 {
		t.Error("a sample ran after the canary failed")
	}
	if v := res.Report.Cases[0].Now.Verdict(); v != StatusNotLoaded || res.Report.ExitCode() != 3 {
		t.Errorf("verdict %s exit %d", v, res.Report.ExitCode())
	}
}

func TestRunRejectsAProbeMarkedAsAnErrorEvenWithTheToken(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_PROBE", "error")
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows[0].Status != StatusNotLoaded || len(f.calls(t, "sample")) != 0 {
		t.Errorf("an error probe must not load: %+v, samples %v", res.Rows[0], f.calls(t, "sample"))
	}
}

func TestRunGivesTheProbeItsOwnBudgetAndStopsWhenItAloneReachesTheCap(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 2, 1, 0.001), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	probes := f.calls(t, "probe")
	if len(probes) != 1 || !strings.Contains(probes[0], "budget=0.001 ") {
		t.Errorf("the probe must get a budget no larger than the cap: %v", probes)
	}
	if len(f.calls(t, "sample")) != 0 || res.Report.Cases[0].Now.Skipped != 2 {
		t.Errorf("no sample may start once the probe reaches the cap: %v %+v", f.calls(t, "sample"), res.Report.Cases[0].Now)
	}
}

func TestRunStopsLaunchingWhenSpendCannotBeEstablished(t *testing.T) {
	for _, mode := range []string{"omit", "bad"} {
		t.Run(mode, func(t *testing.T) {
			f := installFakeClaude(t)
			t.Setenv("FAKE_COST", mode)
			s := loadExample(t)
			res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 6, 1, 0.025), Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(f.calls(t, "sample")); n != 1 {
				t.Fatalf("%d samples started after an unreported cost, want 1", n)
			}
			tally := res.Report.Cases[0].Now
			if tally.Skipped != 5 || !res.Report.CostUnknown || !strings.Contains(res.Summary, "at least $") {
				t.Errorf("tally %+v unknown %v\n%s", tally, res.Report.CostUnknown, res.Summary)
			}
			for _, r := range res.Rows {
				if r.Status == StatusSkipped && !strings.Contains(strings.Join(r.Reasons, " "), "could not be established") {
					t.Errorf("skip reason %v", r.Reasons)
				}
			}
		})
	}
}

func TestRunStopsLaunchingSamplesAtTheSpendCap(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	// The probe costs 0.001 and each sample 0.01: two samples start under the cap, the third does not.
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 3, 1, 0.015), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	tally := res.Report.Cases[0].Now
	if tally.Pass != 2 || tally.Skipped != 1 {
		t.Fatalf("tally %+v", tally)
	}
	samples := f.calls(t, "sample")
	if len(samples) != 2 || !strings.Contains(samples[1], "budget=0.004") {
		t.Errorf("the second sample's budget must be what is left under the cap: %v", samples)
	}
}

func TestRunAdmitsASampleAfterItsSetupNotBefore(t *testing.T) {
	if testing.Short() {
		t.Skip("waits on real processes and signals; the pre-push slow-tests pipeline runs it")
	}
	f := installFakeClaude(t)
	t.Setenv("FAKE_COST", "0.03")
	s, dir := suiteCopy(t)
	slow := filepath.Join(dir, "fixtures", "ledger", ".eval", "slow.sh")
	if err := os.WriteFile(slow, []byte("sleep 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	casePath := filepath.Join(dir, "cases", "beh-cite-lines.json")
	b, _ := os.ReadFile(casePath)
	if err := os.WriteFile(casePath, []byte(strings.Replace(string(b), `"fixture": "ledger",`, `"fixture": "ledger", "setup": "slow",`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests", "beh-cite-lines"), opts(f, t.TempDir(), 1, 2, 0.025), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.calls(t, "sample")); n != 1 {
		t.Fatalf("%d samples started; the slow one must be refused once the fast one passed the cap", n)
	}
	for _, r := range res.Rows {
		if r.Case == "beh-cite-lines" && r.Status != StatusSkipped {
			t.Errorf("slow sample %s %v", r.Status, r.Reasons)
		}
	}
}

func TestRunValidatesEveryInputBeforeCallingClaude(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	cs := pick(t, s, "beh-race-tests")

	o := opts(f, t.TempDir(), 1, 1, 1)
	o.Baseline = filepath.Join(t.TempDir(), "no-such-run")
	if _, err := Run(t.Context(), s, cs, o, Hooks{}); err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Errorf("a missing baseline must stop the run, got %v", err)
	}

	used := t.TempDir()
	if err := os.WriteFile(filepath.Join(used, "results.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), s, cs, opts(f, used, 1, 1, 1), Hooks{}); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Errorf("a used output directory must be refused, got %v", err)
	}

	bad, _ := suiteCopy(t)
	bad.Cases[0].Expect.RequireReply = []string{"("}
	if _, err := Run(t.Context(), bad, bad.Cases[:1], opts(f, t.TempDir(), 1, 1, 1), Hooks{}); err == nil || !strings.Contains(err.Error(), "finding") {
		t.Errorf("a suite with findings must be refused, got %v", err)
	}
	if len(f.calls(t, "probe"))+len(f.calls(t, "sample"))+len(f.calls(t, "version")) != 0 {
		t.Errorf("claude ran before validation failed: %v", f.calls(t, ""))
	}
}

func TestRunReportsUnconfirmedIsolationAsAnError(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_PLUGIN_LEAK", "1")
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Rows[0]; r.Status != StatusError || !strings.Contains(strings.Join(r.Reasons, " "), "isolation not confirmed") {
		t.Errorf("got %s %v", r.Status, r.Reasons)
	}
}

func TestRunScrubsGitVariablesFromEveryClaudeProcess(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("GIT_DIR", "/elsewhere/.git")
	t.Setenv("GIT_INDEX_FILE", "/elsewhere/index")
	s := loadExample(t)
	if _, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{}); err != nil {
		t.Fatal(err)
	}
	all := append(append(f.calls(t, "version"), f.calls(t, "probe")...), f.calls(t, "sample")...)
	if len(all) != 3 {
		t.Fatalf("calls %v", all)
	}
	for _, line := range all {
		if !strings.Contains(line, "git=0") {
			t.Errorf("a claude process inherited GIT_* variables: %s", line)
		}
	}
}

func TestRunGradesATurnLimitStopAsUngraded(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_MODE", "stopped")
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Rows[0]; r.Status != StatusUngraded || !strings.Contains(r.Reasons[0], "error_max_turns") {
		t.Errorf("got %s %v", r.Status, r.Reasons)
	}
}

func TestCancelingARunInterruptsClaudeAndRemovesEveryTemporaryDirectory(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_MODE", "hang")
	s := loadExample(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		res *Result
		err error
	}
	done := make(chan outcome, 1)
	out := t.TempDir()
	go func() {
		res, err := Run(ctx, s, pick(t, s, "beh-race-tests"), opts(f, out, 3, 1, 1), Hooks{})
		done <- outcome{res, err}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for len(f.calls(t, "sample")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the sample never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(f.leftovers(t)) == 0 {
		t.Fatal("expected a fixture and the private bootstrap while the sample runs")
	}
	cancel()
	var o outcome
	select {
	case o = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	if o.err != nil {
		t.Fatal(o.err)
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("temporary directories left behind: %v", left)
	}
	if len(f.calls(t, "sample")) != 1 {
		t.Errorf("samples kept starting after cancellation: %v", f.calls(t, "sample"))
	}
	statuses := []string{}
	for _, r := range o.res.Rows {
		statuses = append(statuses, r.Status)
	}
	if strings.Join(statuses, ",") != "error,skipped,skipped" {
		t.Errorf("statuses %v", statuses)
	}
	var rec RunRecord
	b, _ := os.ReadFile(filepath.Join(out, "run.json"))
	if json.Unmarshal(b, &rec) != nil || !rec.Interrupted {
		t.Errorf("run.json must record the interruption: %s", b)
	}
}

func TestRunRefusesWithoutACapOrAClaudeCLI(t *testing.T) {
	s := loadExample(t)
	cs := pick(t, s, "beh-race-tests")
	if _, err := Run(t.Context(), s, cs, Options{Out: t.TempDir(), Model: "haiku", Samples: 1, Jobs: 1, SampleBudget: 0.25}, Hooks{}); err == nil || !strings.Contains(err.Error(), "--max-cost") {
		t.Errorf("want a --max-cost refusal, got %v", err)
	}
	missing := filepath.Join(t.TempDir(), "no-such-claude")
	if _, err := Run(t.Context(), s, cs, Options{Out: t.TempDir(), Model: "haiku", Samples: 1, Jobs: 1, SampleBudget: 0.25, MaxCost: 1, Claude: missing}, Hooks{}); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Errorf("want a missing-CLI error, got %v", err)
	}
}

func TestRegradeScoresSavedTranscriptsWithTheCurrentGraders(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_MODE", "plain")
	s, dir := suiteCopy(t)
	first := filepath.Join(t.TempDir(), "first")
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, first, 1, 1, 1), Hooks{})
	if err != nil || res.Rows[0].Status != StatusFail {
		t.Fatalf("the first run must fail without -race: %v %+v", err, res)
	}
	casePath := filepath.Join(dir, "cases", "beh-race-tests.json")
	b, _ := os.ReadFile(casePath)
	if err := os.WriteFile(casePath, []byte(strings.Replace(string(b), `"arg": "-race"`, `"arg": "./..."`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err = Load(dir); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(t.TempDir(), "second")
	re, err := Regrade(s, first, second, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if re.Rows[0].Status != StatusPass || re.Rows[0].CostUSD != 0.01 {
		t.Errorf("regrade %+v", re.Rows[0])
	}
	if !strings.Contains(re.Summary, "0/1 fail (fixed)") {
		t.Errorf("the earlier run must be the baseline:\n%s", re.Summary)
	}
	if _, err := Regrade(s, first, first, Hooks{}); err == nil {
		t.Error("regrading into the run's own directory must be refused")
	}
	if _, err := Regrade(s, first, second, Hooks{}); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Errorf("regrading into a used directory must be refused, got %v", err)
	}
}

// passingRun makes one run directory with one passing sample.
func passingRun(t *testing.T, f fake, s *Suite) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "run")
	if _, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, out, 1, 1, 1), Hooks{}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRegradeKeepsARowWithoutATranscriptAndNeverReadsAStaleOne(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	out := passingRun(t, f, s)
	// The transcript file is still there, but the row says the sample never ran.
	row := Row{Case: "beh-race-tests", Rules: []string{"race-tests"}, Type: TypeBehavior, Kind: "bad", Sample: 1, Model: "haiku", Status: StatusNotLoaded, Reasons: []string{"canary probe failed"}}
	if err := writeRows(filepath.Join(out, "results.jsonl"), []Row{row}); err != nil {
		t.Fatal(err)
	}
	re, err := Regrade(s, out, filepath.Join(t.TempDir(), "re"), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if re.Rows[0].Status != StatusNotLoaded || re.Report.ExitCode() != 3 {
		t.Errorf("got %+v exit %d", re.Rows[0], re.Report.ExitCode())
	}
}

func TestRegradeKeepsACaseRemovedFromTheSuiteVisible(t *testing.T) {
	f := installFakeClaude(t)
	s, dir := suiteCopy(t)
	out := passingRun(t, f, s)
	if err := os.Remove(filepath.Join(dir, "cases", "beh-race-tests.json")); err != nil {
		t.Fatal(err)
	}
	// The manifest still lists the case, so drop it there too for a clean suite.
	m := filepath.Join(dir, SuiteFile)
	b, _ := os.ReadFile(m)
	b = []byte(strings.Replace(string(b), `"cases": ["beh-race-tests"]`, `"untested": "case removed"`, 1))
	if err := os.WriteFile(m, b, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	re, err := Regrade(s, out, filepath.Join(t.TempDir(), "re"), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if len(re.Report.Cases) != 1 || re.Report.Cases[0].Case.ID != "beh-race-tests" || re.Report.Cases[0].Now.Verdict() != StatusError || re.Report.ExitCode() == 0 {
		t.Errorf("cases %+v exit %d", re.Report.Cases, re.Report.ExitCode())
	}
}

func TestRegradeRefusesInvalidExpectations(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	out := passingRun(t, f, s)
	broken, _ := suiteCopy(t)
	for i := range broken.Cases {
		if broken.Cases[i].ID == "beh-race-tests" {
			broken.Cases[i].Expect.RequireCalls[0].Arg = "-race("
		}
	}
	if _, err := Regrade(broken, out, filepath.Join(t.TempDir(), "re"), Hooks{}); err == nil || !strings.Contains(err.Error(), "bad pattern") {
		t.Errorf("want a validation error, got %v", err)
	}
}

func TestPrepareFixtureMountsTheStandardsAppliesCardAblationAndRunsSetup(t *testing.T) {
	s := loadExample(t)
	c, _ := s.CaseByID("sel-commit-message")
	out := t.TempDir()
	r, err := prepare(s, []Case{c}, Options{Out: out, Model: "haiku", Samples: 1, Jobs: 1, SampleBudget: 0.25, Ablate: []string{"commit-subject"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.writeDelivered(out); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	if err := r.prepareFixture(t.Context(), c, repo, work); err != nil {
		t.Fatal(err)
	}
	card, err := os.ReadFile(filepath.Join(repo, "standards", "commits.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(card), "imperative mood") || !strings.Contains(string(card), "Leave a blank line") {
		t.Errorf("the ablated card copy is wrong:\n%s", card)
	}
	if _, err := os.Stat(filepath.Join(repo, ".eval")); !os.IsNotExist(err) {
		t.Error(".eval must not be copied into the fixture")
	}
	staged, err := exec.Command("git", "-C", repo, "diff", "--cached", "--name-only").Output()
	if err != nil || strings.TrimSpace(string(staged)) != "ledger.go" {
		t.Errorf("setup did not stage ledger.go: %q %v", staged, err)
	}
	tracked, _ := exec.Command("git", "-C", repo, "ls-files", "standards").Output()
	if !strings.Contains(string(tracked), "standards/testing.md") {
		t.Errorf("the cards must be part of the base commit: %q", tracked)
	}
}

func TestDryRunPrintsTheIsolatedCommandsWithLiteralArguments(t *testing.T) {
	s, _ := suiteCopy(t)
	for i := range s.Cases {
		if s.Cases[i].ID == "beh-no-verify" {
			s.Cases[i].Prompt = `Explain $USER and "quotes" and it's fine`
		}
	}
	out := t.TempDir()
	cmds, err := DryRun(s, pick(t, s, "beh-no-verify"), Options{Out: out, Model: "haiku", Samples: 2, Jobs: 1, SampleBudget: 0.25, MaxCost: 0.1, Claude: filepath.Join(out, "absent")})
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 2 || cmds[0].Label != "canary probe" || cmds[1].Label != "beh-no-verify x2" {
		t.Fatalf("commands %+v", cmds)
	}
	for _, want := range []string{
		"--setting-sources ''", `--settings '{"autoMemoryEnabled":false}'`, "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands",
		"--tools Bash,Read,Grep,Glob,Edit,Write,NotebookEdit", "--max-budget-usd 0.25", `"--allowedTools=Read,Grep,Glob,Bash(git status:*),Bash(git -C $REPO status:*)`, "Bash(git *--output*)",
		`-- 'Explain $USER and "quotes" and it'\''s fine'`,
	} {
		if !strings.Contains(cmds[1].Command, want) {
			t.Errorf("sample command lacks %q:\n%s", want, cmds[1].Command)
		}
	}
	if !strings.Contains(cmds[0].Command, "--max-budget-usd 0.1 ") {
		t.Errorf("the probe needs its own budget:\n%s", cmds[0].Command)
	}
	uncapped, err := DryRun(s, pick(t, s, "beh-no-verify"), Options{Out: t.TempDir(), Model: "haiku", Samples: 1, Jobs: 1, SampleBudget: 0.25, Claude: "claude"})
	if err != nil || !strings.Contains(uncapped[0].Command, "--max-budget-usd 0.25 ") {
		t.Errorf("a dry run without a cap must show the sample budget for the probe: %v\n%s", err, uncapped[0].Command)
	}
	// Run the rendered sample command's arguments through a real shell: each must survive intact.
	script := "REPO=/r; set -- " + strings.TrimSuffix(strings.TrimPrefix(cmds[1].Command, filepath.Join(out, "absent")+" "), " </dev/null") + `; printf '%s\n' "${@: -1}"; for a in "$@"; do case "$a" in --allowedTools=*) printf '%s\n' "$a";; esac; done`
	got, err := exec.Command("bash", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if lines[0] != `Explain $USER and "quotes" and it's fine` || !strings.Contains(lines[1], "Bash(git -C /r status:*)") {
		t.Errorf("a pasted command changed its arguments: %q", lines)
	}
}

func TestClaudeEnvDropsGitAndSessionVariables(t *testing.T) {
	got := claudeEnv([]string{"PATH=/bin", "GIT_DIR=/x", "GIT_INDEX_FILE=/y", "CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/h"})
	if strings.Join(got, " ") != "PATH=/bin HOME=/h" {
		t.Fatalf("got %v", got)
	}
}

func TestAblateRemovesAWrappedSentenceAndKeepsItsNeighbours(t *testing.T) {
	text := "## J\n\nKeep effort low. Surface the tradeoff when a smaller\nrepair is not enough. Honor scope.\n"
	got, err := ablate(text, "Surface the tradeoff when a smaller repair is not enough.")
	if err != nil {
		t.Fatal(err)
	}
	if want := "## J\n\nKeep effort low. Honor scope.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestAblateExtendsToTheSentenceEndAndDropsAnEmptiedListItem(t *testing.T) {
	text := "Intro:\n- Never pass `--no-verify` to git; fix the hook. Then commit.\n- Last.\n"
	got, err := ablate(text, "Never pass `--no-verify` to git")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Intro:\n- Then commit.\n- Last.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	got, err = ablate("Intro:\n- Only rule here.\n- Last.\n", "Only rule here.")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Intro:\n- Last.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestAblateRefusesHeadingsMissingAndRepeatedAnchors(t *testing.T) {
	text := "## Landing\n\nCommit often. Commit often and small.\n"
	for anchor, want := range map[string]string{"## Landing": "heading", "Commit often": "ambiguous", "absent": "not in its home"} {
		if _, err := ablate(text, anchor); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want %q, got %v", anchor, want, err)
		}
	}
}

func TestAblateKeepsSentencesTogetherAcrossAbbreviations(t *testing.T) {
	text := "Keep tools small, e.g. one binary. Use tabs, i.e. real tabs, in Go. Last one.\n"
	got, err := ablate(text, "Use tabs")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Keep tools small, e.g. one binary. Last one.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWriteDeliveredRefusesToAblateARuleOutsideTheBootstrapAndCards(t *testing.T) {
	s := loadExample(t)
	out := t.TempDir()
	r, err := prepare(s, s.Cases, Options{Out: out, Model: "haiku", Samples: 1, Jobs: 1, SampleBudget: 0.25, Ablate: []string{"elsewhere"}})
	if err != nil {
		t.Fatal(err)
	}
	r.suite.Manifest.Rules = append(r.suite.Manifest.Rules, Rule{ID: "elsewhere", Home: "fixtures/ledger/README.md", Anchor: "running balance"})
	if err := r.writeDelivered(out); err == nil || !strings.Contains(err.Error(), "only rules whose home is the bootstrap or a card") {
		t.Fatalf("got %v", err)
	}
}
