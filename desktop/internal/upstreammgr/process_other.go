//go:build !unix

package upstreammgr

import (
	"errors"
	"os"
	"os/exec"
)

// configureProcessGroup is a no-op on platforms without POSIX process groups.
func configureProcessGroup(cmd *exec.Cmd) {}

// signalProcessGroup terminates the process directly. Windows has no portable
// SIGTERM/process-group semantics, so both graceful and forced stops use Kill.
func signalProcessGroup(pid int, force bool) error {
	if pid <= 0 {
		return errors.New("invalid process id")
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	err = proc.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// processGroupAlive cannot be tracked portably without job objects, so the
// post-exit group sweep is skipped.
func processGroupAlive(pid int) bool { return false }
