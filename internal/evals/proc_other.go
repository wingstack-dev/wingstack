//go:build !unix

package evals

import (
	"os/exec"
	"time"
)

// Without Unix process groups, cancellation reaches only the process itself.
func inGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 10 * time.Second
}

func reapGroup(*exec.Cmd) {}
