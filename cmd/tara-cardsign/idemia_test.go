package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func idemiaTestATR() []byte {
	// electronic-id.cpp:37-40, EstEID Idemia Cosmo 8.1/8.2.
	return []byte{0x3B, 0xDB, 0x96, 0x00, 0x80, 0xB1, 0xFE, 0x45, 0x1F, 0x83,
		0x00, 0x12, 0x23, 0x3F, 0x53, 0x65, 0x49, 0x44, 0x0F, 0x90, 0x00, 0xF1}
}

func idemiaTestATR2() []byte {
	// electronic-id.cpp:41-44, EstEID Idemia Cosmo X.
	return []byte{0x3B, 0xDC, 0x96, 0x00, 0x80, 0xB1, 0xFE, 0x45, 0x1F, 0x83, 0x00, 0x12,
		0x23, 0x3F, 0x54, 0x65, 0x49, 0x44, 0x32, 0x0F, 0x90, 0x00, 0xC3}
}

func idemiaTestMainAID() []byte {
	// EIDIDEMIA.cpp:22-24.
	return []byte{0xA0, 0x00, 0x00, 0x00, 0x77, 0x01, 0x08, 0x00, 0x07,
		0x00, 0x00, 0xFE, 0x00, 0x00, 0x01, 0x00}
}

func idemiaTestADF1AID() []byte {
	// EIDIDEMIA.cpp:25-26.
	return []byte{0xE8, 0x28, 0xBD, 0x08, 0x0F, 0xF2, 0x50, 0x4F, 0x54, 0x20, 0x41, 0x57, 0x50}
}

func idemiaTestSelectAID(aid []byte) []byte {
	// CommandApdu::select (pcsc-cpp.hpp:182-185).
	apdu := []byte{0x00, 0xA4, 0x04, 0x0C, byte(len(aid))}
	return append(apdu, aid...)
}

func idemiaTestSelectEF(path []byte) []byte {
	// CommandApdu::selectEF (pcsc-cpp.hpp:192-195): P2=0x04 and Le=0x00.
	apdu := []byte{0x00, 0xA4, 0x09, 0x04, byte(len(path))}
	apdu = append(apdu, path...)
	return append(apdu, 0x00)
}

func idemiaTestReadBinaryChunk(offset int, le byte) []byte {
	// CommandApdu::readBinary (pcsc-cpp.hpp:208-211).
	return []byte{0x00, 0xB0, byte(offset >> 8), byte(offset), le}
}

// idemiaTestReadBinary is kept for the shared T2c guard fixtures, which script
// the older 0xC0-chunk exchange.
func idemiaTestReadBinary(offset int) []byte {
	return idemiaTestReadBinaryChunk(offset, 0xC0)
}

func idemiaTestFCI(length int) []byte {
	// pcsc-common.hpp:61-69: 62 -> 80 with a two-byte file length.
	size := []byte{byte(length >> 8), byte(length)}
	return idemiaTestTLV([]byte{0x62}, idemiaTestTLV([]byte{0x80}, size))
}

func idemiaTestGetDataAPDU(ref byte) []byte {
	return []byte{0x00, 0xCB, 0x3F, 0xFF, 0x0A, 0x4D, 0x08, 0x70, 0x06,
		0xBF, 0x81, ref & 0x0F, 0x02, 0xA0, 0x80, 0x00}
}

func idemiaTestMSEAPDU() []byte {
	return []byte{0x00, 0x22, 0x41, 0xA4, 0x06, 0x80, 0x01, 0x04, 0x84, 0x01, 0x81}
}

func idemiaTestVerifyAPDU(pin string) []byte {
	padded := bytes.Repeat([]byte{0xFF}, 12)
	copy(padded, []byte(pin))
	apdu := []byte{0x00, 0x20, 0x00, 0x01, 0x0C}
	return append(apdu, padded...)
}

func idemiaTestInternalAuthAPDU(digest []byte) []byte {
	apdu := []byte{0x00, 0x88, 0x00, 0x00, byte(len(digest))}
	apdu = append(apdu, digest...)
	return append(apdu, 0x00)
}

func idemiaTestDigest(origin, nonce string) [48]byte {
	oh := sha512.Sum384([]byte(origin))
	nh := sha512.Sum384([]byte(nonce))
	var message [96]byte
	copy(message[:48], oh[:])
	copy(message[48:], nh[:])
	return sha512.Sum384(message[:])
}

func idemiaTestRawRS(r, s *big.Int) []byte {
	rs := make([]byte, 96)
	r.FillBytes(rs[:48])
	s.FillBytes(rs[48:])
	return rs
}

func idemiaTestDERInt(value []byte) []byte {
	out := []byte{0x02, byte(len(value))}
	return append(out, value...)
}

func idemiaTestDERSeq(body []byte) []byte {
	out := []byte{0x30, byte(len(body))}
	return append(out, body...)
}

func idemiaTestDERSignature(r, s *big.Int) []byte {
	enc := func(v *big.Int) []byte {
		b := v.Bytes()
		if len(b) > 0 && b[0]&0x80 != 0 {
			b = append([]byte{0x00}, b...)
		}
		return idemiaTestDERInt(b)
	}
	body := append(enc(r), enc(s)...)
	return idemiaTestDERSeq(body)
}

func idemiaTestTLV(tag, value []byte) []byte {
	out := append([]byte(nil), tag...)
	out = append(out, byte(len(value)))
	return append(out, value...)
}

func idemiaTestCounterData(maxValue, tries []byte) []byte {
	var body []byte
	if maxValue != nil {
		body = append(body, idemiaTestTLV([]byte{0x9A}, maxValue)...)
	}
	if tries != nil {
		body = append(body, idemiaTestTLV([]byte{0x9B}, tries)...)
	}
	a0 := idemiaTestTLV([]byte{0xA0}, body)
	bf := idemiaTestTLV([]byte{0xBF, 0x81, 0x01}, a0)
	return idemiaTestTLV([]byte{0x70}, bf)
}

func idemiaTestOK(data []byte) []byte {
	return append(append([]byte(nil), data...), 0x90, 0x00)
}

func idemiaTestCounterResponse(maxValue, tries byte) []byte {
	return idemiaTestOK(idemiaTestCounterData([]byte{maxValue}, []byte{tries}))
}

type idemiaScriptStep struct {
	name     string
	want     []byte
	response []byte
	err      error
	onCall   func()
}

type idemiaScriptCard struct {
	atr            []byte
	steps          []idemiaScriptStep
	next           int
	mismatch       int
	verifyAttempts int
	beginCount     int
	endCount       int
	closeCount     int
}

func newIDEMIAScriptCard(atr []byte, steps []idemiaScriptStep) *idemiaScriptCard {
	return &idemiaScriptCard{atr: atr, steps: steps, mismatch: -1}
}

func (c *idemiaScriptCard) ATR() ([]byte, error) {
	if c.atr == nil {
		return nil, fail(codeInternal)
	}
	return append([]byte(nil), c.atr...), nil
}

func (c *idemiaScriptCard) BeginTransaction() error {
	c.beginCount++
	return nil
}

func (c *idemiaScriptCard) EndTransaction() error {
	c.endCount++
	return nil
}

func (c *idemiaScriptCard) Close() error {
	c.closeCount++
	return nil
}

func (c *idemiaScriptCard) Transmit(apdu []byte) ([]byte, error) {
	if len(apdu) >= 4 && apdu[1] == 0x20 && apdu[2] == 0x00 && apdu[3] == 0x01 {
		c.verifyAttempts++
	}
	if c.next >= len(c.steps) || !bytes.Equal(apdu, c.steps[c.next].want) {
		if c.mismatch < 0 {
			c.mismatch = c.next
		}
		return nil, fail(codeInternal)
	}
	step := c.steps[c.next]
	c.next++
	if step.onCall != nil {
		step.onCall()
	}
	if step.err != nil {
		return nil, step.err
	}
	if step.response == nil {
		return []byte{0x90, 0x00}, nil
	}
	return append([]byte(nil), step.response...), nil
}

func idemiaTestFindProfile(t *testing.T, atr []byte) cardProfile {
	t.Helper()
	for _, p := range builtinProfiles() {
		if p != nil && p.matchesATR(atr) {
			return p
		}
	}
	t.Fatal("built-in profiles do not recognise the IDEMIA ATR")
	return nil
}

func idemiaTestRequireProfile(t *testing.T) cardProfile {
	t.Helper()
	return idemiaTestFindProfile(t, idemiaTestATR())
}

func idemiaTestBaseSteps(cert []byte, counterResponse []byte) []idemiaScriptStep {
	steps := []idemiaScriptStep{
		{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: idemiaTestOK(nil)},
		{name: "select auth cert", want: idemiaTestSelectEF([]byte{0xAD, 0xF1, 0x34, 0x01}), response: idemiaTestOK(idemiaTestFCI(len(cert)))},
	}
	for offset := 0; offset < len(cert); {
		chunkLen := len(cert) - offset
		if chunkLen > 0xC0 {
			chunkLen = 0xC0
		}
		chunk := cert[offset : offset+chunkLen]
		steps = append(steps, idemiaScriptStep{
			name:     "read cert",
			want:     idemiaTestReadBinaryChunk(offset, byte(chunkLen)),
			response: idemiaTestOK(chunk),
		})
		offset += chunkLen
	}
	steps = append(steps, idemiaScriptStep{
		name:     "reselect main",
		want:     idemiaTestSelectAID(idemiaTestMainAID()),
		response: idemiaTestOK(nil),
	})
	steps = append(steps, idemiaScriptStep{
		name:     "get data",
		want:     idemiaTestGetDataAPDU(0x01),
		response: counterResponse,
	})
	return steps
}

func idemiaTestVerifyStep(pin, lockPath string, sawLock *bool) idemiaScriptStep {
	return idemiaScriptStep{
		name:     "verify",
		want:     idemiaTestVerifyAPDU(pin),
		response: idemiaTestOK(nil),
		onCall: func() {
			if _, err := os.Stat(lockPath); err == nil {
				*sawLock = true
			}
		},
	}
}

type idemiaHelperResult struct {
	code      int
	stdout    string
	stderr    string
	openCount int
}

func idemiaTestRunHelper(t *testing.T, card *idemiaScriptCard, pinPath, lockPath string, ops *lockOps) idemiaHelperResult {
	t.Helper()
	return idemiaTestRunHelperLine(t, card, lockPath, validRequestLine(), ops)
}

func idemiaTestRunHelperLine(t *testing.T, card *idemiaScriptCard, lockPath, line string, ops *lockOps) idemiaHelperResult {
	t.Helper()
	openCount := 0
	deps := helperDeps{
		open: func() (cardTransport, error) {
			openCount++
			return card, nil
		},
		profiles: builtinProfiles(),
		ops:      ops,
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lockPath},
		strings.NewReader(line), &out, &errOut, deps)
	return idemiaHelperResult{code: code, stdout: out.String(), stderr: errOut.String(), openCount: openCount}
}

func idemiaTestAssertNoSecrets(t *testing.T, stdout, stderr string, secrets ...string) {
	t.Helper()
	combined := stdout + stderr
	for _, secret := range secrets {
		if secret != "" && strings.Contains(combined, secret) {
			t.Fatal("output contains a secret marker")
		}
	}
}

func TestNoVerifyWhenCounterReselectFails(t *testing.T) {
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "card.pin")
	lockPath := filepath.Join(dir, "card.lock")
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	cert, _ := makeTestCert(t, elliptic.P384(), "SYNTHETIC-IDEMIA-CERT-SUBJECT")
	steps := idemiaTestBaseSteps(cert, idemiaTestCounterResponse(3, 3))
	steps[len(steps)-2].response = []byte{0x6A, 0x82}
	steps = steps[:len(steps)-1]
	card := newIDEMIAScriptCard(idemiaTestATR(), steps)
	res := idemiaTestRunHelper(t, card, pinPath, lockPath, nil)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if res.stdout != `{"error":"pin_tries_low"}`+"\n" {
		t.Fatal("stdout is not the pin_tries_low error")
	}
	if res.stderr != "" {
		t.Fatal("stderr was not empty")
	}
	if card.verifyAttempts != 0 {
		t.Fatalf("VERIFY attempts = %d, want 0", card.verifyAttempts)
	}
	if card.mismatch >= 0 || card.next != len(card.steps) {
		t.Fatal("scripted card did not receive the expected commands")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("lock marker was written after a failed main reselect")
	}
}

func TestSecurityFailureBeforeVerifyIsInternal(t *testing.T) {
	cases := []struct {
		name  string
		steps []idemiaScriptStep
	}{
		{"select main 6982", []idemiaScriptStep{
			{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: []byte{0x69, 0x82}},
		}},
		{"select main 6985", []idemiaScriptStep{
			{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: []byte{0x69, 0x85}},
		}},
		{"select main 6983", []idemiaScriptStep{
			{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: []byte{0x69, 0x83}},
		}},
		{"select main 63c2", []idemiaScriptStep{
			{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: []byte{0x63, 0xC2}},
		}},
		{"cert select 6982", []idemiaScriptStep{
			{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: idemiaTestOK(nil)},
			{name: "select auth cert", want: idemiaTestSelectEF([]byte{0xAD, 0xF1, 0x34, 0x01}), response: []byte{0x69, 0x82}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pinPath := filepath.Join(dir, "card.pin")
			lockPath := filepath.Join(dir, "card.lock")
			if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
				t.Fatal("write pin fixture")
			}
			card := newIDEMIAScriptCard(idemiaTestATR(), tc.steps)
			res := idemiaTestRunHelper(t, card, pinPath, lockPath, nil)
			if res.code != 1 {
				t.Fatalf("exit code = %d, want 1", res.code)
			}
			if res.stdout != `{"error":"internal"}`+"\n" {
				t.Fatal("stdout is not the internal error")
			}
			if res.stderr != "" {
				t.Fatal("stderr was not empty")
			}
			if card.verifyAttempts != 0 {
				t.Fatalf("VERIFY attempts = %d, want 0", card.verifyAttempts)
			}
			if card.mismatch >= 0 || card.next != len(card.steps) {
				t.Fatal("scripted card did not receive the expected commands")
			}
			if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
				t.Fatal("lock marker was written before VERIFY")
			}
		})
	}
}

func TestIDEMIAATR(t *testing.T) {
	atr := idemiaATR()
	if len(atr) != 22 {
		t.Fatalf("ATR length = %d, want 22", len(atr))
	}
	if !bytes.Equal(atr, idemiaTestATR()) {
		t.Fatal("implementation and fixture ATRs differ")
	}
	profile := idemiaTestRequireProfile(t)
	atrs := []struct {
		atr  []byte
		size int
	}{
		{idemiaTestATR(), 22},
		{idemiaTestATR2(), 23},
	}
	for i, tc := range atrs {
		if len(tc.atr) != tc.size {
			t.Fatalf("fixture ATR %d length = %d, want %d", i, len(tc.atr), tc.size)
		}
		if !profile.matchesATR(tc.atr) {
			t.Fatalf("IDEMIA profile does not match EstEID IDEMIA ATR fixture %d", i)
		}
		var checksum byte
		for _, b := range tc.atr[1:] {
			checksum ^= b
		}
		if checksum != 0 {
			t.Fatalf("ATR fixture %d checksum = 0x%02X, want 0x00", i, checksum)
		}
	}
	if profile.matchesATR([]byte{0x3B, 0xFE}) {
		t.Fatal("IDEMIA profile matched an unrelated ATR")
	}
}

func TestSignHappyIDEMIA(t *testing.T) {
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "card.pin")
	lockPath := filepath.Join(dir, "card.lock")
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	cert, key := makeTestCert(t, elliptic.P384(), "SYNTHETIC-IDEMIA-CERT-SUBJECT")
	const origin = "https://tara.ria.ee"
	digest := idemiaTestDigest(origin, testNonce())
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal("make synthetic signature")
	}
	raw := idemiaTestRawRS(r, s)
	der := idemiaTestDERSignature(r, s)
	sawLock := false
	steps := idemiaTestBaseSteps(cert, idemiaTestCounterResponse(3, 3))
	steps = append(steps,
		idemiaScriptStep{name: "select adf1", want: idemiaTestSelectAID(idemiaTestADF1AID()), response: idemiaTestOK(nil)},
		idemiaScriptStep{name: "mse", want: idemiaTestMSEAPDU(), response: idemiaTestOK(nil)},
		idemiaTestVerifyStep(testPIN, lockPath, &sawLock),
		idemiaScriptStep{
			name:     "internal auth",
			want:     idemiaTestInternalAuthAPDU(digest[:]),
			response: idemiaTestOK(der),
		},
	)
	card := newIDEMIAScriptCard(idemiaTestATR(), steps)
	deps := helperDeps{
		open:     func() (cardTransport, error) { return card, nil },
		profiles: builtinProfiles(),
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lockPath},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (script step %d)", code, card.next)
	}
	if errOut.Len() != 0 {
		t.Fatal("stderr was not empty")
	}
	if card.mismatch >= 0 {
		t.Fatalf("scripted card saw an unexpected command at script step %d", card.mismatch)
	}
	if card.next != len(card.steps) {
		t.Fatalf("scripted card used %d of %d expected commands", card.next, len(card.steps))
	}
	if card.verifyAttempts != 1 {
		t.Fatalf("VERIFY attempts = %d, want 1", card.verifyAttempts)
	}
	if !sawLock {
		t.Fatal("lock marker was not present when VERIFY was sent")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("lock marker remained after a successful proof")
	}
	if card.beginCount != 1 || card.endCount != 1 || card.closeCount != 1 {
		t.Fatalf("counts = begin %d end %d close %d, want 1 each",
			card.beginCount, card.endCount, card.closeCount)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal("stdout is not one JSON object")
	}
	if got["certificate"] != base64.StdEncoding.EncodeToString(cert) {
		t.Fatal("certificate does not match the authentication certificate read from the card")
	}
	if got["signature"] != base64.StdEncoding.EncodeToString(raw) {
		t.Fatal("signature is not the normalized 96-byte r||s proof")
	}
	parsed, err := x509.ParseCertificate(cert)
	if err != nil {
		t.Fatal("parse synthetic certificate")
	}
	pub, ok := parsed.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P384() {
		t.Fatal("synthetic certificate is not P-384")
	}
	rs, err := base64.StdEncoding.DecodeString(got["signature"])
	if err != nil || len(rs) != 96 {
		t.Fatal("output signature is not 96 bytes")
	}
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(rs[:48]), new(big.Int).SetBytes(rs[48:])) {
		t.Fatal("output signature does not verify with the card certificate")
	}
}

func TestNoVerifyWhenFCIMissing(t *testing.T) {
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "card.pin")
	lockPath := filepath.Join(dir, "card.lock")
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	const certSubject = "IDEMIA-MISSING-FCI-SUBJECT"
	cert, _ := makeTestCert(t, elliptic.P384(), certSubject)
	steps := []idemiaScriptStep{
		{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: idemiaTestOK(nil)},
		{name: "select auth cert", want: idemiaTestSelectEF([]byte{0xAD, 0xF1, 0x34, 0x01}), response: idemiaTestOK(nil)},
	}
	for offset := 0; offset < len(cert); {
		chunkLen := len(cert) - offset
		if chunkLen > 0xC0 {
			chunkLen = 0xC0
		}
		chunk := cert[offset : offset+chunkLen]
		response := idemiaTestOK(chunk)
		if offset+chunkLen == len(cert) {
			response = append(append([]byte(nil), chunk...), 0x62, 0x82)
		}
		steps = append(steps, idemiaScriptStep{
			name:     "legacy read cert",
			want:     idemiaTestReadBinary(offset),
			response: response,
		})
		offset += chunkLen
	}
	card := newIDEMIAScriptCard(idemiaTestATR(), steps)
	deps := helperDeps{
		open:     func() (cardTransport, error) { return card, nil },
		profiles: builtinProfiles(),
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lockPath},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if out.String() != `{"error":"internal"}`+"\n" {
		t.Fatal("stdout is not the internal error")
	}
	if errOut.Len() != 0 {
		t.Fatal("stderr was not empty")
	}
	if card.verifyAttempts != 0 {
		t.Fatalf("VERIFY attempts = %d, want 0", card.verifyAttempts)
	}
	if card.mismatch >= 0 {
		t.Fatalf("card received an unexpected command at script step %d", card.mismatch)
	}
	if card.next != 2 {
		t.Fatalf("scripted card used %d of 2 expected commands", card.next)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("lock marker was written for a missing FCI")
	}
	idemiaTestAssertNoSecrets(t, out.String(), errOut.String(), testPIN, certSubject)
}

func idemiaTestCraftedDER96(t *testing.T, digest [48]byte) (cert, derSig, raw []byte) {
	t.Helper()
	curve := elliptic.P384()
	params := curve.Params()
	p, n := params.P, params.N
	r := new(big.Int).Lsh(big.NewInt(1), 352)
	s := new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 352), big.NewInt(7))
	for {
		r3 := new(big.Int).Mul(r, r)
		r3.Mul(r3, r)
		r3.Mod(r3, p)
		threeR := new(big.Int).Mul(big.NewInt(3), r)
		threeR.Mod(threeR, p)
		rhs := new(big.Int).Sub(r3, threeR)
		rhs.Add(rhs, params.B)
		rhs.Mod(rhs, p)
		y := new(big.Int).ModSqrt(rhs, p)
		if y == nil {
			r.Add(r, big.NewInt(1))
			continue
		}
		w := new(big.Int).ModInverse(s, n)
		if w == nil {
			t.Fatal("crafted s is not invertible")
		}
		z := new(big.Int).SetBytes(digest[:])
		u1 := new(big.Int).Mul(z, w)
		u1.Mod(u1, n)
		u2 := new(big.Int).Mul(r, w)
		u2.Mod(u2, n)
		u2Inv := new(big.Int).ModInverse(u2, n)
		if u2Inv == nil {
			r.Add(r, big.NewInt(1))
			continue
		}
		gx, gy := curve.ScalarBaseMult(u1.Bytes())
		negGY := new(big.Int).Sub(p, gy)
		sx, sy := curve.Add(r, y, gx, negGY)
		if sx == nil || sy == nil {
			r.Add(r, big.NewInt(1))
			continue
		}
		qx, qy := curve.ScalarMult(sx, sy, u2Inv.Bytes())
		if qx == nil || qy == nil {
			r.Add(r, big.NewInt(1))
			continue
		}
		pub := &ecdsa.PublicKey{Curve: curve, X: qx, Y: qy}
		if !ecdsa.Verify(pub, digest[:], r, s) {
			r.Add(r, big.NewInt(1))
			continue
		}
		der := idemiaTestDERSignature(r, s)
		if len(der) != 96 {
			t.Fatalf("crafted DER length = %d, want 96", len(der))
		}
		if verifyES384(pub, digest[:], der) {
			r.Add(r, big.NewInt(1))
			continue
		}
		caKey, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatal("generate synthetic CA key")
		}
		notBefore := time.Unix(0, 0)
		notAfter := time.Unix(1, 0)
		caTmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(1),
			Subject:               pkix.Name{CommonName: "SYNTHETIC-IDEMIA-CA"},
			NotBefore:             notBefore,
			NotAfter:              notAfter,
			IsCA:                  true,
			BasicConstraintsValid: true,
			KeyUsage:              x509.KeyUsageCertSign,
		}
		caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
		if err != nil {
			t.Fatal("create synthetic CA certificate")
		}
		caCert, err := x509.ParseCertificate(caDER)
		if err != nil {
			t.Fatal("parse synthetic CA certificate")
		}
		leafTmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: "SYNTHETIC-IDEMIA-96-SUBJECT"},
			NotBefore:    notBefore,
			NotAfter:     notAfter,
		}
		leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, pub, caKey)
		if err != nil {
			t.Fatal("create synthetic IDEMIA certificate")
		}
		return leafDER, der, idemiaTestRawRS(r, s)
	}
}

func TestDER96SignatureAccepted(t *testing.T) {
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "card.pin")
	lockPath := filepath.Join(dir, "card.lock")
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	const origin = "https://tara.ria.ee"
	digest := idemiaTestDigest(origin, testNonce())
	cert, derSig, wantRaw := idemiaTestCraftedDER96(t, digest)
	if len(derSig) != 96 || len(wantRaw) != 96 {
		t.Fatal("crafted signature is not 96 bytes")
	}
	sawLock := false
	steps := idemiaTestBaseSteps(cert, idemiaTestCounterResponse(3, 3))
	steps = append(steps,
		idemiaScriptStep{name: "select adf1", want: idemiaTestSelectAID(idemiaTestADF1AID()), response: idemiaTestOK(nil)},
		idemiaScriptStep{name: "mse", want: idemiaTestMSEAPDU(), response: idemiaTestOK(nil)},
		idemiaTestVerifyStep(testPIN, lockPath, &sawLock),
		idemiaScriptStep{
			name:     "internal auth",
			want:     idemiaTestInternalAuthAPDU(digest[:]),
			response: idemiaTestOK(derSig),
		},
	)
	card := newIDEMIAScriptCard(idemiaTestATR(), steps)
	deps := helperDeps{
		open:     func() (cardTransport, error) { return card, nil },
		profiles: builtinProfiles(),
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-lock-file", lockPath},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (script step %d)", code, card.next)
	}
	if errOut.Len() != 0 {
		t.Fatal("stderr was not empty")
	}
	if card.mismatch >= 0 {
		t.Fatalf("card saw an unexpected command at script step %d", card.mismatch)
	}
	if card.next != len(steps) {
		t.Fatalf("scripted card used %d of %d expected commands", card.next, len(steps))
	}
	if card.verifyAttempts != 1 {
		t.Fatalf("VERIFY attempts = %d, want 1", card.verifyAttempts)
	}
	if !sawLock {
		t.Fatal("lock marker was not present when VERIFY was sent")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("lock marker remained after a successful proof")
	}
	got := decodeOutput(t, out.String())
	if got["certificate"] != base64.StdEncoding.EncodeToString(cert) {
		t.Fatal("certificate does not match the authentication certificate")
	}
	if got["signature"] != base64.StdEncoding.EncodeToString(wantRaw) {
		t.Fatal("signature is not the normalized 96-byte r||s proof")
	}
}

func TestDERtoRS(t *testing.T) {
	rawSmallR := make([]byte, 48)
	rawSmallR[47] = 1
	rawSmallS := make([]byte, 48)
	rawSmallS[47] = 2
	smallRS := append(append([]byte(nil), rawSmallR...), rawSmallS...)

	highR := make([]byte, 48)
	highR[0] = 0x80
	highS := make([]byte, 48)
	highS[47] = 0x7F
	highRS := append(append([]byte(nil), highR...), highS...)
	validHighDER := idemiaTestDERSeq(append(
		idemiaTestDERInt(append([]byte{0x00}, highR...)),
		idemiaTestDERInt([]byte{0x7F})...))

	order := elliptic.P384().Params().N
	orderBytes := make([]byte, 48)
	order.FillBytes(orderBytes)
	overOrder := new(big.Int).Add(order, big.NewInt(1))
	overBytes := overOrder.Bytes()
	overDERValue := append([]byte{0x00}, overBytes...)

	valid := []struct {
		name string
		der  []byte
		want []byte
	}{
		{"small limbs", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{1}), idemiaTestDERInt([]byte{2})...)), smallRS},
		{"leading zero sign bytes", validHighDER, highRS},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := derToRS(tc.der)
			if err != nil {
				t.Fatalf("%s: rejected a valid DER signature", tc.name)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("%s: result is not the fixed-width r||s encoding", tc.name)
			}
		})
	}

	validDER := idemiaTestDERSeq(append(idemiaTestDERInt([]byte{1}), idemiaTestDERInt([]byte{2})...))
	invalid := []struct {
		name string
		der  []byte
	}{
		{"empty", nil},
		{"wrong sequence tag", append([]byte{0x31}, validDER[1:]...)},
		{"truncated sequence", validDER[:len(validDER)-1]},
		{"trailing data", append(append([]byte(nil), validDER...), 0x00)},
		{"missing second integer", idemiaTestDERSeq(idemiaTestDERInt([]byte{1}))},
		{"extra integer", idemiaTestDERSeq(append(append(idemiaTestDERInt([]byte{1}), idemiaTestDERInt([]byte{2})...), idemiaTestDERInt([]byte{1})...))},
		{"zero r", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{0}), idemiaTestDERInt([]byte{2})...))},
		{"zero s", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{1}), idemiaTestDERInt([]byte{0})...))},
		{"r equals order", idemiaTestDERSeq(append(idemiaTestDERInt(append([]byte{0x00}, orderBytes...)), idemiaTestDERInt([]byte{2})...))},
		{"s above order", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{1}), idemiaTestDERInt(overDERValue)...))},
		{"negative r", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{0x80}), idemiaTestDERInt([]byte{2})...))},
		{"non minimal leading zero", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{0x00, 0x01}), idemiaTestDERInt([]byte{2})...))},
		{"indefinite length", []byte{0x30, 0x80, 0x02, 0x01, 0x01, 0x02, 0x01, 0x02, 0x00, 0x00}},
		{"non minimal long length", append([]byte{0x30, 0x81, byte(len(validDER) - 2)}, validDER[2:]...)},
		{"wrong integer tag", idemiaTestDERSeq(append(idemiaTestDERInt([]byte{1})[:0], 0x04, 0x01, 0x01, 0x02, 0x01, 0x02))},
		{"empty integer", idemiaTestDERSeq(append([]byte{0x02, 0x00}, idemiaTestDERInt([]byte{2})...))},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := derToRS(tc.der)
			if err == nil || got != nil {
				t.Fatalf("%s: expected an invalid DER signature to be rejected", tc.name)
			}
		})
	}
}
