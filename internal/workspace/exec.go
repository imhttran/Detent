package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

type Command struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string
	Stdin   []byte
	Timeout time.Duration
}

type Result struct {
	PID      int
	ExitCode int
	Stdout   string
	Stderr   string
	TimedOut bool
	Canceled bool
	Duration time.Duration
}

type Runner interface {
	Run(ctx context.Context, cmd Command) (Result, error)
}

type ExecRunner struct{}

const maxCapture = 8 << 20

type capBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	orig := len(p)
	if b.buf.Len() < b.max {
		remain := b.max - b.buf.Len()
		if len(p) > remain {
			b.buf.Write(p[:remain])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return orig, nil
}

func (b *capBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		s += "\n[output truncated]"
	}
	return s
}

// Run executes a command in its own process group and kills the whole group on
// timeout or context cancellation.
func (r ExecRunner) Run(ctx context.Context, c Command) (Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir = c.Dir
	if c.Env != nil {
		cmd.Env = c.Env
	}
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Bounds Wait when a detached descendant keeps the output pipes open.
	cmd.WaitDelay = 5 * time.Second
	stdout := &capBuffer{max: maxCapture}
	stderr := &capBuffer{max: maxCapture}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("exec: start %s: %w", c.Name, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	timedOut, canceled := false, false
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			timedOut = true
		} else {
			canceled = true
		}
		killGroup(cmd.Process.Pid, syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			killGroup(cmd.Process.Pid, syscall.SIGKILL)
			waitErr = <-done
		}
	}
	// Background descendants must not outlive the command and edit the
	// workspace after its checks.
	killGroupAndWait(cmd.Process.Pid, 5*time.Second)
	exitCode := 0
	// exec.ErrWaitDelay (a descendant still held the output pipes) stays a
	// failure: it may have left the process group and still be running.
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return Result{
		PID:      cmd.Process.Pid,
		ExitCode: exitCode,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		TimedOut: timedOut,
		Canceled: canceled,
		Duration: time.Since(start),
	}, nil
}

func killGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, sig)
}

// killGroupAndWait repeats SIGKILL until the group is empty: one signal can miss
// a child that was still being forked.
func killGroupAndWait(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(-pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// GroupAlive reports whether any process remains in the process group.
func GroupAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || err == syscall.EPERM
}
