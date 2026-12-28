//go:build linux && cgo

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtocolReportsTwo(t *testing.T) {
	openCnt := 0
	deps := helperDeps{
		open: func() (cardTransport, error) {
			openCnt++
			return nil, nil
		},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-protocol"}, strings.NewReader(""), &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if out.String() != "2\n" {
		t.Fatalf("stdout = %q, want 2 newline", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}
	if openCnt != 0 {
		t.Fatalf("protocol query opened transport %d times, want 0", openCnt)
	}
}

func TestPCSCATRRequiresTransactionAndReadsStatus(t *testing.T) {
	statusCalls := 0
	tr := &pcscTransport{statusFn: func() ([]byte, error) {
		statusCalls++
		return []byte{0x3b, 0x01}, nil
	}}
	if _, err := tr.ATR(); codeOf(err) != codeInternal {
		t.Fatal("ATR outside a transaction must fail")
	}
	if statusCalls != 0 {
		t.Fatalf("status calls outside transaction = %d, want 0", statusCalls)
	}
	tr.inTx = true
	atr, err := tr.ATR()
	if err != nil {
		t.Fatal("ATR inside a transaction failed")
	}
	if !bytes.Equal(atr, []byte{0x3b, 0x01}) {
		t.Fatal("ATR does not match the status result")
	}
	if statusCalls != 1 {
		t.Fatalf("status calls = %d, want 1", statusCalls)
	}
	tr.inTx = false
	if _, err := tr.ATR(); codeOf(err) != codeInternal {
		t.Fatal("ATR after the transaction ended must fail")
	}
	if statusCalls != 1 {
		t.Fatalf("status calls after transaction = %d, want 1", statusCalls)
	}
}

func TestProtocolRejectsOtherVersionFlag(t *testing.T) {
	openCnt := 0
	deps := helperDeps{
		open: func() (cardTransport, error) {
			openCnt++
			return nil, nil
		},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-protocol=2"}, strings.NewReader(""), &out, &errOut, deps)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if out.String() != `{"error":"bad_request"}`+"\n" {
		t.Fatalf("stdout = %q, want bad_request", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}
	if openCnt != 0 {
		t.Fatalf("transport opened %d times, want 0", openCnt)
	}
}

func TestPINFileArgumentRejected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.pin")
	if err := os.WriteFile(target, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin target")
	}
	pinPath := filepath.Join(dir, "card.pin")
	if err := os.Symlink(target, pinPath); err != nil {
		t.Fatal("make pin symlink")
	}
	lock := filepath.Join(dir, "card.lock")
	profile := newFakeProfile(t)
	tr := &fakeTransport{atr: profile.atr}
	openCnt := 0
	deps := helperDeps{
		open: func() (cardTransport, error) {
			openCnt++
			return tr, nil
		},
		profiles: []cardProfile{profile},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-pin-file", pinPath, "-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), openCnt: openCnt}
	assertFailure(t, r, codeBadRequest)
	if openCnt != 0 || profile.verifyCalls != 0 {
		t.Fatalf("open calls = %d verify calls = %d, want 0 each", openCnt, profile.verifyCalls)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatal("lock marker was written after a rejected -pin-file argument")
	}
}
