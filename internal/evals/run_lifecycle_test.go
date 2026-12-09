package evals

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestConcurrentAdmissionNeverCommitsMoreThanTheCap(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_PROBE_COST", "0.01")
	t.Setenv("FAKE_COST", "budget") // every sample spends exactly the budget it was given
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 2, 2, 0.025), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report.CostUSD > 0.025+1e-9 {
		t.Errorf("spent $%.4f against a $0.025 cap", res.Report.CostUSD)
	}
	samples := f.calls(t, "sample")
	if len(samples) != 1 || !strings.Contains(samples[0], "budget=0.015 ") {
		t.Errorf("only one sample fits, with what is left after the probe: %v", samples)
	}
	if res.Report.ExitCode() == 0 {
		t.Error("a run that skipped a sample must not exit 0")
	}
}

func TestAWaitingSampleGetsTheFullBudgetOnceTheReservationReturns(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	// The cap holds two full budgets but not three: the third sample waits
	// for a running one to settle at its real cost of $0.01, then fits.
	o := opts(f, t.TempDir(), 3, 3, 0.6)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), o, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	samples := f.calls(t, "sample")
	if len(samples) != 3 {
		t.Fatalf("samples %v", samples)
	}
	for _, line := range samples {
		if !strings.Contains(line, "budget=0.25 ") {
			t.Errorf("each sample should get its full budget: %s", line)
		}
	}
	if res.Report.ExitCode() != 0 {
		t.Errorf("exit %d", res.Report.ExitCode())
	}
}

func TestSpendPastTheCapIsRecordedAndNeverExitsZero(t *testing.T) {
	f := installFakeClaude(t)
	t.Setenv("FAKE_COST", "0.5") // claude runs far past its own budget
	s := loadExample(t)
	res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 0.1), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Report.OverCap || res.Report.ExitCode() == 0 || !strings.Contains(res.Summary, "Over the cap") {
		t.Errorf("over %v exit %d\n%s", res.Report.OverCap, res.Report.ExitCode(), res.Summary)
	}
}

func TestIsolationNeedsPositiveEvidenceFromEveryInit(t *testing.T) {
	for mode, want := range map[string]string{
		"bare":      "does not report its tools",
		"taskfirst": "offered tool Task",
		"mcp":       "lists MCP servers x",
	} {
		t.Run(mode, func(t *testing.T) {
			f := installFakeClaude(t)
			t.Setenv("FAKE_INIT", mode)
			s := loadExample(t)
			res, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			if r := res.Rows[0]; r.Status != StatusError || !strings.Contains(strings.Join(r.Reasons, " "), want) {
				t.Errorf("got %s %v", r.Status, r.Reasons)
			}
		})
	}
	ok := Transcript{Inits: []Init{{Tools: []string{"Bash"}, Complete: true}}}
	if err := checkIsolation(ok, sampleTools, false); err != nil {
		t.Errorf("a complete, clean init confirms isolation: %v", err)
	}
	late := Transcript{Inits: []Init{{Tools: []string{"Bash"}, Complete: true, AfterCalls: true}}}
	if err := checkIsolation(late, sampleTools, false); err == nil {
		t.Error("an init after the first call cannot confirm isolation")
	}
	empty, err := parseInit([]byte(`{"type":"system","subtype":"init","tools":[],"plugins":[],"mcp_servers":[],"memory_paths":[]}`))
	if err != nil || !empty.Complete || empty.Memory {
		t.Errorf("an empty memory list is no memory: %+v %v", empty, err)
	}
}

// alive reports whether pid still runs, allowing a moment for a killed
// process to be reaped.
func alive(pid int) bool {
	for range 50 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the child pid never appeared")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNoDescendantOutlivesItsSample(t *testing.T) {
	if testing.Short() {
		t.Skip("waits on real processes and signals; the pre-push slow-tests pipeline runs it")
	}
	t.Run("claude canceled", func(t *testing.T) {
		f := installFakeClaude(t)
		child := filepath.Join(t.TempDir(), "child.pid")
		t.Setenv("FAKE_MODE", "hang")
		t.Setenv("FAKE_CHILD", child)
		s := loadExample(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = Run(ctx, s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
		}()
		pid := readPid(t, child)
		cancel()
		<-done
		if alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Error("claude's background child survived cancellation")
		}
	})
	t.Run("claude finished", func(t *testing.T) {
		f := installFakeClaude(t)
		child := filepath.Join(t.TempDir(), "child.pid")
		t.Setenv("FAKE_MODE", "leak")
		t.Setenv("FAKE_CHILD", child)
		s := loadExample(t)
		if _, err := Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, t.TempDir(), 1, 1, 1), Hooks{}); err != nil {
			t.Fatal(err)
		}
		if pid := readPid(t, child); alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Error("a child claude left behind outlived its sample")
		}
	})
	t.Run("setup canceled", func(t *testing.T) {
		f := installFakeClaude(t)
		s, dir := suiteCopy(t)
		child := filepath.Join(t.TempDir(), "child.pid")
		script := "sleep 300 &\necho $! > " + child + "\nwait\n"
		if err := os.WriteFile(filepath.Join(dir, "fixtures", "ledger", ".eval", "staged.sh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		s, err := Load(s.Dir)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = Run(ctx, s, pick(t, s, "beh-no-verify"), opts(f, t.TempDir(), 1, 1, 1), Hooks{})
		}()
		pid := readPid(t, child)
		cancel()
		<-done
		if alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Error("a setup script's child survived cancellation")
		}
		if left := f.leftovers(t); len(left) != 0 {
			t.Errorf("temporary directories left behind: %v", left)
		}
	})
}

func TestTwoRunsCannotShareAnOutputDirectory(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	out := t.TempDir()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = Run(t.Context(), s, pick(t, s, "beh-race-tests"), opts(f, out, 1, 1, 1), Hooks{})
		})
	}
	wg.Wait()
	// The loser is refused by the used-directory check or by the claim itself,
	// depending on which the winner reached first.
	succeeded, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case strings.Contains(err.Error(), "already claimed"), strings.Contains(err.Error(), "already holds a run"):
			refused++
		}
	}
	if succeeded != 1 || refused != 1 || len(f.calls(t, "probe")) != 1 {
		t.Errorf("exactly one run may own the directory: errors %v, probes %v", errs, f.calls(t, "probe"))
	}
	if _, err := Regrade(s, out, out+"-regraded", Hooks{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Regrade(s, out, out+"-regraded", Hooks{}); err == nil {
		t.Error("a second regrade into the same directory must be refused")
	}
}

func TestRegradeNeverTurnsAnUnfinishedRowIntoAPass(t *testing.T) {
	f := installFakeClaude(t)
	s := loadExample(t)
	out := passingRun(t, f, s)
	rows, err := ReadRows(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{StatusError, StatusSkipped, StatusNotLoaded} {
		t.Run(status, func(t *testing.T) {
			// The transcript on disk still shows the behavior passing.
			row := rows[0]
			row.Status, row.Reasons = status, []string{"interrupted while claude was running"}
			from := filepath.Join(t.TempDir(), "run")
			copyAll(t, out, from)
			_ = os.Remove(filepath.Join(from, claimFile))
			row.Transcript = filepath.Join(from, "transcripts", filepath.Base(row.Transcript))
			if err := writeRows(filepath.Join(from, "results.jsonl"), []Row{row}); err != nil {
				t.Fatal(err)
			}
			re, err := Regrade(s, from, filepath.Join(t.TempDir(), "re"), Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			if re.Rows[0].Status != status || re.Report.ExitCode() == 0 {
				t.Errorf("got %s exit %d", re.Rows[0].Status, re.Report.ExitCode())
			}
		})
	}
}
