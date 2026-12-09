//go:build unix

package evals

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// groupGrace is how long a canceled process group has to exit after SIGINT
// before its leader is killed.
const groupGrace = 10 * time.Second

// interruptGrace is how long a canceled group has to act on SIGINT before
// it gets SIGTERM: a shell script waiting on a background job, and the job
// itself, ignore SIGINT.
const interruptGrace = 2 * time.Second

// inGroup starts cmd as the leader of its own process group. Canceling its
// context sends SIGINT to the whole group, so a descendant such as a setup
// script's background child or a helper claude starts hears it too, then
// SIGTERM if the group is still there after interruptGrace.
func inGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		pgid := cmd.Process.Pid
		err := syscall.Kill(-pgid, syscall.SIGINT)
		go func() {
			time.Sleep(interruptGrace)
			if syscall.Kill(-pgid, 0) == nil {
				_ = syscall.Kill(-pgid, syscall.SIGTERM)
			}
		}()
		return err
	}
	cmd.WaitDelay = groupGrace
}

// reapGroup ends whatever is left of cmd's process group once its leader has
// exited, and waits until the group is empty, so no descendant outlives the
// sample that started it.
func reapGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	alive := func() bool { return !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }
	waitEmpty := func(d time.Duration) bool {
		for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if !alive() {
				return true
			}
		}
		return !alive()
	}
	if !alive() {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	if waitEmpty(2 * time.Second) {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	waitEmpty(2 * time.Second)
}
