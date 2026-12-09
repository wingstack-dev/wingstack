package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

func TestLintCommandWaitsForTheBoxWideLockInsteadOfFailingOnIt(t *testing.T) {
	if !strings.Contains(lintCommand, "--allow-serial-runners") {
		t.Fatalf("the gate would fail on a neighbouring lint instead of waiting for it: %s", lintCommand)
	}
}

func TestDescribeLintFailureOnAnExpiredWaitReportsTheWaitNotACause(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	got := describeLintFailure(ctx, 7*time.Second, errors.New("command failed (exit 1)"))
	if !strings.Contains(got, "could not run") || !strings.Contains(got, "7s") {
		t.Fatalf("expired wait must report could-not-run and the measured wait: %s", got)
	}
	if strings.Contains(got, "That is contention") || strings.Contains(got, "exit 1") {
		t.Fatalf("expired wait asserted a cause it never observed: %s", got)
	}
}

func TestDescribeLintFailureNamesContentionOnlyFromTheLinterOwnMessage(t *testing.T) {
	contention := &sw.ExecError{Command: lintCommand, Stderr: "Error: parallel golangci-lint is running\n", ExitCode: 3}
	if got := describeLintFailure(context.Background(), time.Second, contention); !strings.Contains(got, "contention") {
		t.Fatalf("contention signature did not name contention: %s", got)
	}
	finding := &sw.ExecError{Command: lintCommand, Stdout: "main.go:7:2: declared and not used: x (typecheck)\n", ExitCode: 1}
	if got := describeLintFailure(context.Background(), time.Second, finding); strings.Contains(got, "could not run") || !strings.Contains(got, "golangci-lint:") {
		t.Fatalf("a genuine finding was misreported: %s", got)
	}
}
