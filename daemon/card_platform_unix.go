//go:build unix

package daemon

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// configureCardCommand runs the helper in its own process group so that a
// timeout kills children that inherited the reply pipe too.
func configureCardCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
}

// acquireCardGuard takes the shared OS guard serializing helper runs with
// set-pin and unlock. It never waits: a held guard is the fixed busy error.
func acquireCardGuard(path string) (func() error, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errCardGuardUnavailable
	}
	fd, err := syscall.Open(path,
		syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, errCardGuardUnavailable
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errCardBusy
		}
		return nil, errCardGuardUnavailable
	}
	return func() error {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		return syscall.Close(fd)
	}, nil
}
