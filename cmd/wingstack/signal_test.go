package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestInterruptingARunCleansUpAndExits130 builds the binary and sends SIGINT
// to its whole process group while a sample runs, as Ctrl-C in a terminal
// does.
func TestInterruptingARunCleansUpAndExits130(t *testing.T) {
	if testing.Short() {
		t.Skip("waits on real processes and signals; the pre-push slow-tests pipeline runs it")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "wingstack")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	claude := filepath.Join(dir, "claude")
	if err := os.WriteFile(claude, []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp, log, out := t.TempDir(), filepath.Join(dir, "spawns.log"), filepath.Join(dir, "run")
	cmd := exec.Command(bin, "evals", "run", "--suite", exampleSuite, "--out", out, "--case", "beh-race-tests", "--samples", "2", "--jobs", "1", "--max-cost", "1", "-o", "json")
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "FAKE_LOG="+log, "FAKE_MODE=hang", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		if strings.Count(string(b), "spawn") >= 2 { // the probe and the first sample
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("the sample never started: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the run did not exit after SIGINT")
	}
	if code := cmd.ProcessState.ExitCode(); code != 130 {
		t.Errorf("exit %d, want 130; stderr:\n%s", code, stderr.String())
	}
	entries, _ := os.ReadDir(tmp)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wingstack-") {
			t.Errorf("left behind %s", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(out, "results.jsonl")); err != nil {
		t.Errorf("the partial results were not written: %v", err)
	}
}

// TestTerminatingTheCLIEndsEveryDescendant sends SIGTERM to the CLI process
// alone, as a supervisor would, while a sample's claude holds a background
// child. The child must not survive under another parent.
func TestTerminatingTheCLIEndsEveryDescendant(t *testing.T) {
	if testing.Short() {
		t.Skip("waits on real processes and signals; the pre-push slow-tests pipeline runs it")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "wingstack")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "child.pid")
	cmd := exec.Command(bin, "evals", "run", "--suite", exampleSuite, "--out", filepath.Join(dir, "run"), "--case", "beh-race-tests", "--samples", "1", "--max-cost", "1", "-o", "json")
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "FAKE_MODE=hang", "FAKE_CHILD="+child, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(child); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the sample's child never started")
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	for range 100 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Error("the sample's background child survived the CLI")
}
