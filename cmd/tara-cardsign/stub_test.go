//go:build !linux || !cgo

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestStubReportsLinuxOnly(t *testing.T) {
	var out, errOut bytes.Buffer
	code := stubMain(&out, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
	if strings.TrimSpace(errOut.String()) != linuxOnlyMessage {
		t.Fatalf("stderr = %q, want the Linux-only sentence", errOut.String())
	}
	if !strings.Contains(errOut.String(), "Linux") {
		t.Fatalf("stderr = %q, want it to mention Linux", errOut.String())
	}
}
