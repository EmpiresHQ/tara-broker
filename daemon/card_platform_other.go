//go:build !unix

package daemon

import (
	"os/exec"
	"time"
)

// configureCardCommand has no process-group support on this platform; the
// portable CommandContext kill and WaitDelay still bound the helper.
func configureCardCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = time.Second
}

// acquireCardGuard is unavailable on this platform: the card helper is not
// supported here, so no shared OS guard exists.
func acquireCardGuard(string) (func() error, error) {
	return nil, errCardGuardUnavailable
}
