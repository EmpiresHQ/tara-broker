package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

const testPIN = "482913"

func testNonce() string { return strings.Repeat("n", 44) }

func validRequestLine() string {
	return `{"origin":"https://tara.ria.ee","nonce":"` + testNonce() + `","pin":"` + testPIN + `","version":2}`
}

func requestLineWithPIN(pin string) string {
	return `{"origin":"https://tara.ria.ee","nonce":"` + testNonce() + `","pin":"` + pin + `","version":2}`
}

func requestLineWithOriginNonce(origin, nonce string) string {
	return `{"origin":"` + origin + `","nonce":"` + nonce + `","pin":"` + testPIN + `","version":2}` + "\n"
}

type fakeTransport struct {
	atr        []byte
	beginErr   error
	endErr     error
	closeErr   error
	beginCount int
	endCount   int
	closeCount int
	apdus      [][]byte
}

func (f *fakeTransport) ATR() ([]byte, error) { return f.atr, nil }

func (f *fakeTransport) BeginTransaction() error {
	f.beginCount++
	return f.beginErr
}

func (f *fakeTransport) EndTransaction() error {
	f.endCount++
	return f.endErr
}

func (f *fakeTransport) Transmit(apdu []byte) ([]byte, error) {
	f.apdus = append(f.apdus, append([]byte(nil), apdu...))
	return nil, &failure{code: codeInternal}
}

func (f *fakeTransport) Close() error {
	f.closeCount++
	return f.closeErr
}

type fakeProfile struct {
	atr         []byte
	cert        []byte
	key         *ecdsa.PrivateKey
	retries     int
	selectErr   error
	certErr     error
	retriesErr  error
	verifyErr   error
	signErr     error
	signWrong   bool
	selectCalls int
	verifyCalls int
	signCalls   int
	onVerify    func()
	onSign      func()
	seenPIN     []byte
	lastDigest  []byte
	lastSig     []byte
}

func (p *fakeProfile) matchesATR(atr []byte) bool { return bytes.Equal(atr, p.atr) }

func (p *fakeProfile) selectApplication(cardTransport) error {
	p.selectCalls++
	return p.selectErr
}

func (p *fakeProfile) authCertificate(cardTransport) ([]byte, error) {
	return p.cert, p.certErr
}

func (p *fakeProfile) pinRetries(cardTransport) (int, error) {
	return p.retries, p.retriesErr
}

func (p *fakeProfile) verifyPIN(_ cardTransport, pin []byte) error {
	p.verifyCalls++
	p.seenPIN = pin
	if p.onVerify != nil {
		p.onVerify()
	}
	return p.verifyErr
}

func (p *fakeProfile) signAuth(_ cardTransport, digest []byte) ([]byte, error) {
	p.signCalls++
	p.lastDigest = append([]byte(nil), digest...)
	if p.onSign != nil {
		p.onSign()
	}
	if p.signErr != nil {
		return nil, p.signErr
	}
	if p.key == nil {
		return nil, fail(codeInternal)
	}
	toSign := digest
	if p.signWrong {
		toSign = append([]byte(nil), digest...)
		toSign[0] ^= 0xff
	}
	r, s, err := ecdsa.Sign(rand.Reader, p.key, toSign)
	if err != nil {
		return nil, fail(codeInternal)
	}
	rb := r.Bytes()
	sb := s.Bytes()
	if len(rb) > 48 || len(sb) > 48 {
		return nil, fail(codeInternal)
	}
	sig := make([]byte, 96)
	copy(sig[48-len(rb):48], rb)
	copy(sig[96-len(sb):96], sb)
	p.lastSig = append([]byte(nil), sig...)
	return sig, nil
}

func makeTestCert(t *testing.T, curve elliptic.Curve, subject string) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal("generate synthetic key")
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: subject},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Unix(1, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal("create synthetic certificate")
	}
	return der, key
}

func newFakeProfileSubject(t *testing.T, subject string) *fakeProfile {
	t.Helper()
	cert, key := makeTestCert(t, elliptic.P384(), subject)
	return &fakeProfile{
		atr:     []byte{0x3b, 0x80, 0x01},
		cert:    cert,
		key:     key,
		retries: 3,
	}
}

func newFakeProfile(t *testing.T) *fakeProfile {
	t.Helper()
	return newFakeProfileSubject(t, "synthetic-certificate")
}

type helperRun struct {
	code    int
	stdout  string
	stderr  string
	openCnt int
	tr      *fakeTransport
	profile *fakeProfile
}

func decodeOutput(t *testing.T, out string) map[string]string {
	t.Helper()
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatal("output is not exactly one line")
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal("output is not a JSON object")
	}
	return got
}

func assertFailure(t *testing.T, r helperRun, wantCode string) {
	t.Helper()
	if r.code != 1 {
		t.Fatalf("exit code = %d, want 1", r.code)
	}
	if r.stderr != "" {
		t.Fatalf("stderr = %q, want empty", r.stderr)
	}
	want := `{"error":"` + wantCode + `"}` + "\n"
	if r.stdout != want {
		t.Fatalf("stdout = %q, want %q", r.stdout, want)
	}
}

func TestWrongPinKeepsLock(t *testing.T) {
	profile := newFakeProfile(t)
	profile.verifyErr = &failure{code: codeWrongPIN}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	sawLock := false
	profile.onVerify = func() {
		_, err := os.Stat(lock)
		sawLock = err == nil
	}
	tr := &fakeTransport{atr: profile.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{profile},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), tr: tr, profile: profile}
	assertFailure(t, r, codeWrongPIN)
	if profile.verifyCalls != 1 {
		t.Fatalf("verify calls = %d, want 1", profile.verifyCalls)
	}
	if !sawLock {
		t.Fatal("lock marker did not exist before verification")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("lock marker was removed after a wrong PIN")
	}
	if tr.beginCount != 1 || tr.endCount != 1 || tr.closeCount != 1 {
		t.Fatalf("transaction counts = begin %d end %d close %d, want 1 each",
			tr.beginCount, tr.endCount, tr.closeCount)
	}
}

func TestRemovedAfterLockKeepsLock(t *testing.T) {
	profile := newFakeProfile(t)
	profile.signErr = &failure{code: codeCardRemoved}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	sawLock := false
	profile.onVerify = func() {
		_, err := os.Stat(lock)
		sawLock = err == nil
	}
	sawLockAtSign := false
	profile.onSign = func() {
		_, err := os.Stat(lock)
		sawLockAtSign = err == nil
	}
	tr := &fakeTransport{atr: profile.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{profile},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), tr: tr, profile: profile}
	assertFailure(t, r, codeCardRemoved)
	if profile.verifyCalls != 1 {
		t.Fatalf("verify calls = %d, want 1", profile.verifyCalls)
	}
	if profile.signCalls != 1 {
		t.Fatalf("sign calls = %d, want 1", profile.signCalls)
	}
	if !sawLock || !sawLockAtSign {
		t.Fatal("lock marker was not present before verification and signing")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("lock marker was removed after the card was removed")
	}
	if tr.endCount != 1 || tr.closeCount != 1 {
		t.Fatalf("cleanup counts = end %d close %d, want 1 each", tr.endCount, tr.closeCount)
	}
}

func TestOutputHasNoSecrets(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		profile := newFakeProfileSubject(t, "CERT-SUBJECT-TOP-SECRET")
		tr := &fakeTransport{atr: profile.atr}
		deps := helperDeps{
			open:     func() (cardTransport, error) { return tr, nil },
			profiles: []cardProfile{profile},
		}
		dir := t.TempDir()
		lock := dir + "/card.lock"
		pinPath := dir + "/card.pin"
		if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
			t.Fatal("write pin fixture")
		}
		var out, errOut bytes.Buffer
		code := runHelper([]string{"-lock-file", lock},
			strings.NewReader(validRequestLine()), &out, &errOut, deps)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if errOut.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", errOut.String())
		}
		if len(profile.lastSig) != 96 {
			t.Fatalf("synthetic signature length = %d, want 96", len(profile.lastSig))
		}
		want := `{"certificate":"` + base64.StdEncoding.EncodeToString(profile.cert) +
			`","signature":"` + base64.StdEncoding.EncodeToString(profile.lastSig) + `"}` + "\n"
		if out.String() != want {
			t.Fatal("stdout does not match the expected certificate and signature JSON")
		}
		if strings.Contains(out.String(), testPIN) || strings.Contains(out.String(), "CERT-SUBJECT-TOP-SECRET") {
			t.Fatal("stdout contains PIN or raw certificate subject")
		}
		if _, err := os.Stat(lock); !os.IsNotExist(err) {
			t.Fatal("lock marker was not removed after success")
		}
		for i, b := range profile.seenPIN {
			if b != 0 {
				t.Fatalf("PIN buffer byte %d was not zeroed", i)
			}
		}
	})

	t.Run("allowlisted error", func(t *testing.T) {
		profile := newFakeProfile(t)
		profile.verifyErr = errors.New("pin " + testPIN + " CERT-SUBJECT-TOP-SECRET APDU 00 20")
		tr := &fakeTransport{atr: profile.atr}
		deps := helperDeps{
			open:     func() (cardTransport, error) { return tr, nil },
			profiles: []cardProfile{profile},
		}
		dir := t.TempDir()
		lock := dir + "/card.lock"
		pinPath := dir + "/card.pin"
		if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
			t.Fatal("write pin fixture")
		}
		var out, errOut bytes.Buffer
		code := runHelper([]string{"-lock-file", lock},
			strings.NewReader(validRequestLine()), &out, &errOut, deps)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if out.String() != `{"error":"internal"}`+"\n" {
			t.Fatal("stdout does not contain the allowlisted internal error JSON")
		}
		if errOut.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", errOut.String())
		}
		combined := out.String() + errOut.String()
		for _, secret := range []string{testPIN, "CERT-SUBJECT-TOP-SECRET", "APDU"} {
			if strings.Contains(combined, secret) {
				t.Fatalf("output contains secret %q", secret)
			}
		}
	})
}

func TestBadInput(t *testing.T) {
	long := strings.Repeat("n", 129)
	short := strings.Repeat("n", 43)
	cases := []struct {
		name  string
		input string
	}{
		{"extra line", validRequestLine() + "\n" + validRequestLine() + "\n"},
		{"trailing json", validRequestLine() + `{"x":1}` + "\n"},
		{"illegal origin scheme", requestLineWithOriginNonce("http://tara.ria.ee", testNonce())},
		{"illegal origin path", requestLineWithOriginNonce("https://tara.ria.ee/auth", testNonce())},
		{"illegal origin query", requestLineWithOriginNonce("https://tara.ria.ee?x=1", testNonce())},
		{"illegal origin userinfo", requestLineWithOriginNonce("https://user@tara.ria.ee", testNonce())},
		{"short nonce", requestLineWithOriginNonce("https://tara.ria.ee", short)},
		{"long nonce", requestLineWithOriginNonce("https://tara.ria.ee", long)},
		{"short multibyte nonce", requestLineWithOriginNonce("https://tara.ria.ee", strings.Repeat("\u00e9", 22))},
		{"unsupported version", `{"version":1,"origin":"https://tara.ria.ee","nonce":"` + testNonce() + `","pin":"` + testPIN + `"}` + "\n"},
		{"invalid utf8 nonce", requestLineWithOriginNonce("https://tara.ria.ee", strings.Repeat("\xff", 44))},
		{"unknown field", `{"origin":"https://tara.ria.ee","nonce":"` + testNonce() + `","pin":"` + testPIN + `","version":2,"extra":"x"}` + "\n"},
		{"missing pin", `{"origin":"https://tara.ria.ee","nonce":"` + testNonce() + `","version":2}` + "\n"},
		{"short pin", requestLineWithPIN("123") + "\n"},
		{"long pin", requestLineWithPIN("1234567890123") + "\n"},
		{"letter pin", requestLineWithPIN("12ab56") + "\n"},
		{"empty input", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			dir := t.TempDir()
			lock := dir + "/card.lock"
			pinPath := dir + "/card.pin"
			if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
				t.Fatal("write pin fixture")
			}
			var out, errOut bytes.Buffer
			code := runHelper([]string{"-lock-file", lock},
				strings.NewReader(tc.input), &out, &errOut, deps)
			r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), openCnt: openCnt}
			assertFailure(t, r, codeBadRequest)
			if openCnt != 0 {
				t.Fatalf("transport opened %d times for bad input, want 0", openCnt)
			}
			if profile.verifyCalls != 0 {
				t.Fatalf("verify calls = %d for bad input, want 0", profile.verifyCalls)
			}
		})
	}
}

func TestCertificateRequiresP384(t *testing.T) {
	t.Run("malformed", func(t *testing.T) {
		profile := newFakeProfile(t)
		profile.cert = []byte("not a certificate")
		runCertReject(t, profile)
	})
	t.Run("p256", func(t *testing.T) {
		profile := newFakeProfile(t)
		cert, _ := makeTestCert(t, elliptic.P256(), "p256-certificate")
		profile.cert = cert
		runCertReject(t, profile)
	})
}

func runCertReject(t *testing.T, profile *fakeProfile) {
	t.Helper()
	tr := &fakeTransport{atr: profile.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{profile},
	}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), profile: profile}
	assertFailure(t, r, codeUnsupportedCard)
	if profile.verifyCalls != 0 {
		t.Fatalf("verify calls = %d, want 0", profile.verifyCalls)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("lock marker was written for an invalid certificate")
	}
}

func TestInvalidSignatureKeepsLock(t *testing.T) {
	profile := newFakeProfile(t)
	profile.signWrong = true
	tr := &fakeTransport{atr: profile.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{profile},
	}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), profile: profile}
	assertFailure(t, r, codeInternal)
	if profile.verifyCalls != 1 || profile.signCalls != 1 {
		t.Fatalf("counts = verify %d sign %d, want 1 each", profile.verifyCalls, profile.signCalls)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("lock marker was removed after a bad signature")
	}
}

func TestSelectionFailureStopsFlow(t *testing.T) {
	first := newFakeProfile(t)
	first.selectErr = fail(codeUnsupportedCard)
	second := newFakeProfile(t)
	second.atr = first.atr
	tr := &fakeTransport{atr: first.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{first, second},
	}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), profile: first}
	assertFailure(t, r, codeUnsupportedCard)
	if first.selectCalls != 1 {
		t.Fatalf("first select calls = %d, want 1", first.selectCalls)
	}
	if second.selectCalls != 0 || second.verifyCalls != 0 {
		t.Fatalf("second profile reached after selection failure: select %d verify %d",
			second.selectCalls, second.verifyCalls)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("lock marker was written after selection failure")
	}
}

type stagedReader struct {
	reads [][]byte
	index int
}

func (r *stagedReader) Read(p []byte) (int, error) {
	if r.index >= len(r.reads) {
		return 0, io.EOF
	}
	b := r.reads[r.index]
	r.index++
	n := copy(p, b)
	if n != len(b) {
		return n, nil
	}
	return n, nil
}

func TestSecondInputLineInSeparateReadRejected(t *testing.T) {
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
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	reader := &stagedReader{reads: [][]byte{
		[]byte(validRequestLine() + "\n"),
		[]byte(`{"x":1}` + "\n"),
	}}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock}, reader, &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), openCnt: openCnt}
	assertFailure(t, r, codeBadRequest)
	if openCnt != 0 {
		t.Fatalf("transport opened %d times, want 0", openCnt)
	}
}

func TestOutputIsOneLineJSON(t *testing.T) {
	profile := newFakeProfile(t)
	tr := &fakeTransport{atr: profile.atr}
	deps := helperDeps{
		open:     func() (cardTransport, error) { return tr, nil },
		profiles: []cardProfile{profile},
	}
	dir := t.TempDir()
	lock := dir + "/card.lock"
	pinPath := dir + "/card.pin"
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	got := decodeOutput(t, out.String())
	if got["certificate"] != base64.StdEncoding.EncodeToString(profile.cert) ||
		got["signature"] != base64.StdEncoding.EncodeToString(profile.lastSig) {
		t.Fatal("output certificate or signature does not match the profile result")
	}
}
