//go:build !unix

package main

import (
	"os/exec"
	"time"
)

// configureCardProbeCommand bounds the protocol probe on this platform.
func configureCardProbeCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = time.Second
}

// acquireCardGuard is unavailable on this platform: the card helper is not
// supported here, so no shared OS guard exists.
func acquireCardGuard(string) (func() error, error) {
	return nil, errCardGuardFailed
}
