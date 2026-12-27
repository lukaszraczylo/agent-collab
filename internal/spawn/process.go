package spawn

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// System is what collab does with processes.
type System interface {
	Runner
	// Detach starts argv in dir and does not wait for it.
	Detach(dir string, argv []string) error
	// Terminate asks the process of pid to end.
	Terminate(pid int) error
	// Wait pauses for d.
	Wait(ctx context.Context, d time.Duration) error
}

var errNoProgram = errors.New("no program to run")

// Detach implements System. The program leaves the process group, so the end of its caller
// does not end it.
func (Exec) Detach(dir string, argv []string) error {
	if len(argv) == 0 {
		return errNoProgram
	}
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- collab runs itself, argv without a shell
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", argv[0], err)
	}
	return cmd.Process.Release()
}

// Terminate implements System with one SIGTERM.
func (Exec) Terminate(pid int) error {
	// kill(2) treats 0 and negative ids as groups, and 1 is init.
	if pid <= 1 {
		return fmt.Errorf("process %d cannot be ended", pid)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("end process %d: %w", pid, err)
	}
	return nil
}

// Wait implements System.
func (Exec) Wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
