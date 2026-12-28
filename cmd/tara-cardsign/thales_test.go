package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	thalesTestOrigin   = "https://tara.ria.ee"
	thalesCertSubject  = "SYNTHETIC-THALES-CERT-SUBJECT"
	commonCertSubject  = "SYNTHETIC-COMMON-CERT-SUBJECT"
	thalesGetSigLeCode = 0x60
)

// thalesTestATR is the exact EstEID Thales v1.0 ATR from the pinned
// libelectronic-id reference table (electronic-id.cpp:45-48).
func thalesTestATR() []byte {
	return []byte{0x3b, 0xff, 0x96, 0x00, 0x00, 0x80, 0x31, 0xfe, 0x43, 0x80, 0x31, 0xb8, 0x53,
		0x65, 0x49, 0x44, 0x64, 0xb0, 0x85, 0x05, 0x10, 0x12, 0x23, 0x3f, 0x1d}
}

// thalesTestMainAID is SELECT_MAIN_AID from EIDThales.cpp:33-34.
func thalesTestMainAID() []byte {
	return []byte{0xa0, 0x00, 0x00, 0x00, 0x63, 0x50, 0x4b, 0x43, 0x53, 0x2d, 0x31, 0x35}
}

// thalesTestSelectMain is CommandApdu::select(0x04, aid) (pcsc-cpp.hpp:182-185).
func thalesTestSelectMain() []byte {
	apdu := []byte{0x00, 0xA4, 0x04, 0x0C, byte(len(thalesTestMainAID()))}
	return append(apdu, thalesTestMainAID()...)
}

// thalesTestSelectCert is CommandApdu::selectEF(0x08, {AD F1 34 11})
// (pcsc-cpp.hpp:192-195; EstEIDThales.hpp:19-22).
func thalesTestSelectCert() []byte {
	return []byte{0x00, 0xA4, 0x08, 0x04, 0x04, 0xAD, 0xF1, 0x34, 0x11, 0x00}
}

// thalesTestReadBinary is CommandApdu::readBinary(offset, 0x00)
// (pcsc-cpp.hpp:208-211; pcsc-common.hpp:28-51 uses blockLength 0).
func thalesTestReadBinary(offset int) []byte {
	return []byte{0x00, 0xB0, byte(offset >> 8), byte(offset), 0x00}
}

// thalesTestFCI is the FCI TLV 0x62 carrying the two-byte length in 0x80
// (pcsc-common.hpp:61-69).
func thalesTestFCI(length int) []byte {
	return []byte{0x62, 0x04, 0x80, 0x02, byte(length >> 8), byte(length)}
}

// thalesTestGetDataAPDU is the GET DATA form of EIDThales.cpp:53-55 for the
// EstEID PIN1 reference 0x81 (EstEIDThales.hpp:23): T=1 carries Le=0x00
// (EIDThales.cpp:54) and T=0 omits Le (EIDThales.cpp:55).
func thalesTestGetDataAPDU(proto cardProtocol) []byte {
	apdu := []byte{0x00, 0xCB, 0x00, 0xFF, 0x05, 0xA0, 0x03, 0x83, 0x01, 0x81}
	if proto == cardProtocolT0 {
		return apdu
	}
	return append(apdu, 0x00)
}

// thalesTestMSEAPDU is selectSecurityEnv(0xB6, 0x04|0x50, 0x01)
// (EIDThales.cpp:31,87-90,101; EIDThales.hpp:42; pcsc-common.hpp:131-141).
func thalesTestMSEAPDU() []byte {
	return []byte{0x00, 0x22, 0x41, 0xB6, 0x06, 0x80, 0x01, 0x54, 0x84, 0x01, 0x01}
}

// thalesTestVerifyAPDU is CommandApdu::verify for PIN1 with 12 bytes of 0x00
// padding (pcsc-cpp.hpp:223-238; EIDThales.cpp:30,99; PcscElectronicID.hpp:20).
func thalesTestVerifyAPDU(pin string) []byte {
	padded := bytes.Repeat([]byte{0x00}, 12)
	copy(padded, []byte(pin))
	apdu := []byte{0x00, 0x20, 0x00, 0x81, 0x0C}
	return append(apdu, padded...)
}

// thalesTestComputeAPDU is COMPUTE SIGNATURE with TLV 0x90 || len || hash
// (EIDThales.cpp:103-106).
func thalesTestComputeAPDU(digest []byte) []byte {
	apdu := []byte{0x00, 0x2A, 0x90, 0xA0, byte(len(digest) + 2), 0x90, byte(len(digest))}
	return append(apdu, digest...)
}

// thalesTestGetSignatureAPDU is GET SIGNATURE from EIDThales.cpp:117.
func thalesTestGetSignatureAPDU() []byte {
	return []byte{0x00, 0x2A, 0x9E, 0x9A, 0x00}
}

func thalesTestDigest(origin, nonce string) [48]byte {
	originHash := sha512.Sum384([]byte(origin))
	nonceHash := sha512.Sum384([]byte(nonce))
	var joined [96]byte
	copy(joined[:48], originHash[:])
	copy(joined[48:], nonceHash[:])
	return sha512.Sum384(joined[:])
}

func thalesTestTLV(tag, value []byte) []byte {
	out := append([]byte(nil), tag...)
	out = append(out, byte(len(value)))
	return append(out, value...)
}

func thalesTestCounterWithFlag(tries, flag byte) []byte {
	body := thalesTestTLV([]byte{0xDF, 0x21}, []byte{tries})
	body = append(body, thalesTestTLV([]byte{0xDF, 0x2F}, []byte{flag})...)
	return thalesTestTLV([]byte{0xA0}, body)
}

func thalesTestCounterData(tries byte, withChanged bool) []byte {
	if withChanged {
		return thalesTestCounterWithFlag(tries, 0x01)
	}
	return thalesTestTLV([]byte{0xA0}, thalesTestTLV([]byte{0xDF, 0x21}, []byte{tries}))
}

// thalesTestCardCounter has the layout a card of 2025 answers with: a longer
// counter between other PIN fields.
func thalesTestCardCounter(tries byte) []byte {
	var body []byte
	for _, f := range []struct{ tag, value []byte }{
		{[]byte{0x83}, []byte{0x81}},
		{[]byte{0x8C}, []byte{0xF0, 0x00, 0x00, 0x00}},
		{[]byte{0xDF, 0x21}, []byte{tries, 0xFF, 0xA5, 0x03}},
		{[]byte{0xDF, 0x27}, []byte{0xFF, 0xFF}},
		{[]byte{0xDF, 0x28}, []byte{0x0C}},
		{[]byte{0xDF, 0x2F}, []byte{0x01}},
	} {
		body = append(body, thalesTestTLV(f.tag, f.value)...)
	}
	return scriptOK(thalesTestTLV([]byte{0xA0}, body))
}

type counterCard struct {
	fakeTransport
	response []byte
}

func (c *counterCard) Transmit([]byte) ([]byte, error) { return c.response, nil }

func TestThalesCardCounter(t *testing.T) {
	for _, tries := range []byte{0, 1, 2, 3} {
		tr := &counterCard{response: thalesTestCardCounter(tries)}
		got, err := thalesProfile{}.pinRetries(tr)
		if err != nil || got != int(tries) {
			t.Errorf("pinRetries with %d left = %d, %v", tries, got, err)
		}
	}
}

func thalesTestCounterResponse(tries byte) []byte {
	return scriptOK(thalesTestCounterData(tries, true))
}

func scriptOK(data []byte) []byte {
	out := append([]byte(nil), data...)
	return append(out, 0x90, 0x00)
}

func scriptRawRS(r, s *big.Int) []byte {
	out := make([]byte, 96)
	r.FillBytes(out[:48])
	s.FillBytes(out[48:])
	return out
}

type scriptStep struct {
	name     string
	want     []byte
	response []byte
	err      error
	onCall   func()
}

type scriptCard struct {
	atr            []byte
	steps          []scriptStep
	next           int
	mismatch       int
	protocol       cardProtocol
	atrCalls       int
	transmitCalls  int
	verifyAttempts int
	beginCount     int
	endCount       int
	closeCount     int
}

func newScriptCard(atr []byte, steps []scriptStep) *scriptCard {
	return &scriptCard{atr: append([]byte(nil), atr...), steps: steps, mismatch: -1, protocol: cardProtocolT1}
}

func (c *scriptCard) transportProtocol() cardProtocol { return c.protocol }

func (c *scriptCard) ATR() ([]byte, error) {
	c.atrCalls++
	return append([]byte(nil), c.atr...), nil
}

func (c *scriptCard) BeginTransaction() error {
	c.beginCount++
	return nil
}

func (c *scriptCard) EndTransaction() error {
	c.endCount++
	return nil
}

func (c *scriptCard) Close() error {
	c.closeCount++
	return nil
}

func (c *scriptCard) Transmit(apdu []byte) ([]byte, error) {
	c.transmitCalls++
	if len(apdu) >= 4 && apdu[0] == 0x00 && apdu[1] == 0x20 && apdu[2] == 0x00 {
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

type scriptRun struct {
	code      int
	stdout    string
	stderr    string
	openCount int
}

func runScriptHelper(t *testing.T, card *scriptCard, pinPath, lockPath string, ops *lockOps) scriptRun {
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
	code := runHelper([]string{"-pin-file", pinPath, "-lock-file", lockPath},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	return scriptRun{code: code, stdout: out.String(), stderr: errOut.String(), openCount: openCount}
}

func assertScriptError(t *testing.T, res scriptRun, wantCode string) {
	t.Helper()
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if res.stderr != "" {
		t.Fatalf("stderr = %q, want empty", res.stderr)
	}
	want := `{"error":"` + wantCode + `"}` + "\n"
	if res.stdout != want {
		t.Fatalf("stdout = %q, want %q", res.stdout, want)
	}
}

func assertSecretFree(t *testing.T, res scriptRun, secrets ...string) {
	t.Helper()
	combined := res.stdout + res.stderr
	for _, secret := range secrets {
		if secret != "" && strings.Contains(combined, secret) {
			t.Fatal("helper output contains a secret marker")
		}
	}
}

func thalesTestCertSteps(cert []byte) []scriptStep {
	steps := []scriptStep{
		{name: "select main", want: thalesTestSelectMain(), response: scriptOK(nil)},
		{name: "select auth cert", want: thalesTestSelectCert(), response: scriptOK(thalesTestFCI(len(cert)))},
	}
	for offset := 0; offset < len(cert); offset += 256 {
		end := offset + 256
		if end > len(cert) {
			end = len(cert)
		}
		steps = append(steps, scriptStep{
			name:     "read cert",
			want:     thalesTestReadBinary(offset),
			response: scriptOK(cert[offset:end]),
		})
	}
	return steps
}

func idemiaTestCertSteps(cert []byte) []scriptStep {
	steps := []scriptStep{
		{name: "select main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: scriptOK(nil)},
		{name: "select auth cert", want: idemiaTestSelectEF([]byte{0xAD, 0xF1, 0x34, 0x01}), response: scriptOK(idemiaTestFCI(len(cert)))},
	}
	for offset := 0; offset < len(cert); {
		chunkLen := len(cert) - offset
		if chunkLen > 0xC0 {
			chunkLen = 0xC0
		}
		chunk := cert[offset : offset+chunkLen]
		steps = append(steps, scriptStep{
			name:     "read cert",
			want:     idemiaTestReadBinaryChunk(offset, byte(chunkLen)),
			response: scriptOK(chunk),
		})
		offset += chunkLen
	}
	return steps
}

type planScenario struct {
	cert            []byte
	digest          [48]byte
	pin             string
	counterResponse []byte
	verifyResponse  []byte
	signatureData   []byte
	stop            string
	counterErr      error
	afterCounterErr error
	verifyErr       error
	signErr         error
	pinSetup        func(t *testing.T, path string)
	lockPresent     bool
	lockContent     string
	ops             *lockOps
}

type guardWant struct {
	code           string
	verifyAttempts int
	lockExists     bool
	openCount      int
}

type guardCase struct {
	name  string
	setup func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario)
	want  guardWant
}

type guardEnv struct {
	dir      string
	pinPath  string
	lockPath string
	cert     []byte
	key      *ecdsa.PrivateKey
	digest   [48]byte
}

type badCounter struct {
	name     string
	response func() []byte
}

type guardProfile struct {
	name        string
	atr         []byte
	steps       func(sc planScenario) []scriptStep
	goodCounter func(tries byte) []byte
	badCounters []badCounter
	extra       func(p guardProfile) []guardCase
}

func idemiaGuardSteps(sc planScenario) []scriptStep {
	steps := idemiaTestCertSteps(sc.cert)
	if sc.stop == "cert" {
		return steps
	}
	steps = append(steps,
		scriptStep{name: "reselect main", want: idemiaTestSelectAID(idemiaTestMainAID()), response: scriptOK(nil)},
		scriptStep{name: "get data", want: idemiaTestGetDataAPDU(0x01), response: sc.counterResponse, err: sc.counterErr},
	)
	if sc.afterCounterErr != nil {
		return append(steps, scriptStep{
			name: "select adf1",
			want: idemiaTestSelectAID(idemiaTestADF1AID()),
			err:  sc.afterCounterErr,
		})
	}
	if sc.stop == "counter" {
		return steps
	}
	steps = append(steps,
		scriptStep{name: "select adf1", want: idemiaTestSelectAID(idemiaTestADF1AID()), response: scriptOK(nil)},
		scriptStep{name: "mse", want: idemiaTestMSEAPDU(), response: scriptOK(nil)},
		scriptStep{name: "verify", want: idemiaTestVerifyAPDU(sc.pin), response: sc.verifyResponse, err: sc.verifyErr},
	)
	if sc.stop == "verify" {
		return steps
	}
	return append(steps, scriptStep{
		name:     "internal auth",
		want:     idemiaTestInternalAuthAPDU(sc.digest[:]),
		response: scriptOK(sc.signatureData),
		err:      sc.signErr,
	})
}

func thalesGuardSteps(sc planScenario) []scriptStep {
	steps := thalesTestCertSteps(sc.cert)
	if sc.stop == "cert" {
		return steps
	}
	steps = append(steps, scriptStep{
		name:     "get data",
		want:     thalesTestGetDataAPDU(cardProtocolT1),
		response: sc.counterResponse,
		err:      sc.counterErr,
	})
	if sc.afterCounterErr != nil {
		return append(steps, scriptStep{
			name: "verify",
			want: thalesTestVerifyAPDU(sc.pin),
			err:  sc.afterCounterErr,
		})
	}
	if sc.stop == "counter" {
		return steps
	}
	steps = append(steps, scriptStep{
		name:     "verify",
		want:     thalesTestVerifyAPDU(sc.pin),
		response: sc.verifyResponse,
		err:      sc.verifyErr,
	})
	if sc.stop == "verify" {
		return steps
	}
	return append(steps,
		scriptStep{name: "mse", want: thalesTestMSEAPDU(), response: scriptOK(nil)},
		scriptStep{name: "compute signature", want: thalesTestComputeAPDU(sc.digest[:]), response: scriptOK(nil)},
		scriptStep{
			name:     "get signature",
			want:     thalesTestGetSignatureAPDU(),
			response: scriptOK(sc.signatureData),
			err:      sc.signErr,
		},
	)
}

func idemiaBadCounters() []badCounter {
	valid := idemiaTestCounterData([]byte{3}, []byte{3})
	return []badCounter{
		{"empty data", func() []byte { return scriptOK(nil) }},
		{"truncated", func() []byte { return scriptOK(valid[:len(valid)-5]) }},
		{"missing tries", func() []byte { return scriptOK(idemiaTestCounterData([]byte{3}, nil)) }},
		{"missing max", func() []byte { return scriptOK(idemiaTestCounterData(nil, []byte{3})) }},
		{"wrong max", func() []byte { return scriptOK(idemiaTestCounterData([]byte{2}, []byte{3})) }},
		{"tries above max", func() []byte { return scriptOK(idemiaTestCounterData([]byte{3}, []byte{4})) }},
		{"zero bounds", func() []byte { return scriptOK(idemiaTestCounterData([]byte{0}, []byte{0})) }},
		{"trailing byte", func() []byte { return scriptOK(append(append([]byte(nil), valid...), 0x00)) }},
		{"duplicate tag", func() []byte { return scriptOK(append(append([]byte(nil), valid...), valid...)) }},
		{"multi byte count", func() []byte { return scriptOK(idemiaTestCounterData([]byte{0, 3}, []byte{3})) }},
		{"status failure", func() []byte { return []byte{0x6A, 0x88} }},
		{"no status", func() []byte { return append([]byte(nil), valid[:len(valid)-5]...) }},
	}
}

func thalesBadCounters() []badCounter {
	valid := thalesTestCounterData(3, true)
	return []badCounter{
		{"empty data", func() []byte { return scriptOK(nil) }},
		{"truncated", func() []byte { return scriptOK(valid[:len(valid)-5]) }},
		{"missing a0", func() []byte { return scriptOK(thalesTestTLV([]byte{0xDF, 0x21}, []byte{0x03})) }},
		{"missing df21", func() []byte {
			return scriptOK(thalesTestTLV([]byte{0xA0}, thalesTestTLV([]byte{0xDF, 0x2F}, []byte{0x01})))
		}},
		{"empty count", func() []byte {
			return scriptOK(thalesTestTLV([]byte{0xA0}, thalesTestTLV([]byte{0xDF, 0x21}, nil)))
		}},
		{"multi byte count", func() []byte {
			return scriptOK(thalesTestTLV([]byte{0xA0}, thalesTestTLV([]byte{0xDF, 0x21}, []byte{0x03, 0x03})))
		}},
		{"tries above three", func() []byte { return thalesTestCounterResponse(4) }},
		{"zero tries", func() []byte { return thalesTestCounterResponse(0) }},
		{"trailing byte", func() []byte { return scriptOK(append(append([]byte(nil), valid...), 0x00)) }},
		{"duplicate a0", func() []byte { return scriptOK(append(append([]byte(nil), valid...), valid...)) }},
		{"duplicate df21", func() []byte {
			body := append(thalesTestTLV([]byte{0xDF, 0x21}, []byte{0x04}),
				thalesTestTLV([]byte{0xDF, 0x21}, []byte{0x03})...)
			return scriptOK(thalesTestTLV([]byte{0xA0}, body))
		}},
		{"status failure", func() []byte { return []byte{0x6A, 0x88} }},
		{"no status", func() []byte { return append([]byte(nil), valid[:len(valid)-5]...) }},
	}
}

func idemiaGuardProfile() guardProfile {
	return guardProfile{
		name:        "idemia",
		atr:         idemiaTestATR(),
		steps:       idemiaGuardSteps,
		goodCounter: func(tries byte) []byte { return idemiaTestCounterResponse(3, tries) },
		badCounters: idemiaBadCounters(),
	}
}

func thalesGuardProfile() guardProfile {
	return guardProfile{
		name:        "thales",
		atr:         thalesTestATR(),
		steps:       thalesGuardSteps,
		goodCounter: thalesTestCounterResponse,
		badCounters: thalesBadCounters(),
		extra: func(p guardProfile) []guardCase {
			return []guardCase{
				{
					name: "verify wrong le",
					setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
						sc.verifyResponse = []byte{0x6C, 0x60}
						sc.stop = "verify"
					},
					want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
				},
				{
					name: "counter inactive pin1",
					setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
						sc.counterResponse = scriptOK(thalesTestCounterWithFlag(3, 0x00))
						sc.stop = "counter"
					},
					want: guardWant{code: codePINTriesLow, verifyAttempts: 0, lockExists: false, openCount: 1},
				},
			}
		},
	}
}

func guardProfiles() []guardProfile {
	return []guardProfile{idemiaGuardProfile(), thalesGuardProfile()}
}

func commonGuardCases(p guardProfile) []guardCase {
	cases := []guardCase{
		{
			name: "counter two",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.counterResponse = p.goodCounter(2)
				sc.stop = "counter"
			},
			want: guardWant{code: codePINTriesLow, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "wrong pin",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.verifyResponse = []byte{0x63, 0xC2}
				sc.stop = "verify"
			},
			want: guardWant{code: codeWrongPIN, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "existing lock",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.lockPresent = true
			},
			want: guardWant{code: codeLockedByUs, verifyAttempts: 0, lockExists: true, openCount: 0},
		},
		{
			name: "invalid pin file missing",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				sc.pinSetup = func(*testing.T, string) {}
			},
			want: guardWant{code: codePINFile, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "invalid pin file mode",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				sc.pinSetup = func(t *testing.T, path string) {
					if err := os.WriteFile(path, []byte(testPIN), 0600); err != nil {
						t.Fatal("write pin fixture")
					}
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal("chmod pin fixture")
					}
				}
			},
			want: guardWant{code: codePINFile, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "invalid pin file symlink",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				sc.pinSetup = func(t *testing.T, path string) {
					target := filepath.Join(env.dir, "target.pin")
					if err := os.WriteFile(target, []byte(testPIN), 0600); err != nil {
						t.Fatal("write pin target")
					}
					if err := os.Symlink(target, path); err != nil {
						t.Fatal("create pin symlink")
					}
				}
			},
			want: guardWant{code: codePINFile, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "invalid pin file letters",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				sc.pinSetup = func(t *testing.T, path string) {
					if err := os.WriteFile(path, []byte("12ab56"), 0600); err != nil {
						t.Fatal("write pin fixture")
					}
				}
			},
			want: guardWant{code: codePINFile, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "verify unexpected data",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.verifyResponse = []byte{0x63, 0xC2, 0x90, 0x00}
				sc.stop = "verify"
			},
			want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "removal after lock",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.signErr = fail(codeCardRemoved)
			},
			want: guardWant{code: codeCardRemoved, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "invalid certificate malformed",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.cert = []byte("not a certificate")
				sc.stop = "cert"
			},
			want: guardWant{code: codeUnsupportedCard, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "invalid certificate p256",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				cert, _ := makeTestCert(t, elliptic.P256(), commonCertSubject)
				sc.cert = cert
				sc.stop = "cert"
			},
			want: guardWant{code: codeUnsupportedCard, verifyAttempts: 0, lockExists: false, openCount: 1},
		},
		{
			name: "lock fsync failure",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				ops := defaultLockOps()
				ops.syncFile = func(*os.File) error { return errors.New("sync failed") }
				sc.ops = ops
			},
			want: guardWant{code: codeInternal, verifyAttempts: 0, lockExists: true, openCount: 1},
		},
		{
			name: "lock directory fsync failure",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.stop = "counter"
				ops := defaultLockOps()
				ops.syncDir = func(string) error { return errors.New("dir sync failed") }
				sc.ops = ops
			},
			want: guardWant{code: codeInternal, verifyAttempts: 0, lockExists: true, openCount: 1},
		},
		{
			name: "bad signature wrong digest",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				wrong := sha512.Sum384([]byte("synthetic wrong digest"))
				r, s, err := ecdsa.Sign(rand.Reader, env.key, wrong[:])
				if err != nil {
					t.Fatal("make wrong synthetic signature")
				}
				sc.signatureData = idemiaTestDERSignature(r, s)
			},
			want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "bad signature malformed der",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.signatureData = []byte{0x30, 0x01, 0x02}
			},
			want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "bad signature zero raw",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.signatureData = make([]byte, 96)
			},
			want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
		{
			name: "bad signature oversized",
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.signatureData = make([]byte, 97)
			},
			want: guardWant{code: codeInternal, verifyAttempts: 1, lockExists: true, openCount: 1},
		},
	}
	for i := range p.badCounters {
		idx := i
		cases = append(cases, guardCase{
			name: "counter unreadable " + p.badCounters[idx].name,
			setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
				sc.counterResponse = p.badCounters[idx].response()
				sc.stop = "counter"
			},
			want: guardWant{code: codePINTriesLow, verifyAttempts: 0, lockExists: false, openCount: 1},
		})
	}
	if p.extra != nil {
		cases = append(cases, p.extra(p)...)
	}
	return cases
}

func runGuardCase(t *testing.T, p guardProfile, tc guardCase) {
	t.Helper()
	dir := t.TempDir()
	env := &guardEnv{
		dir:      dir,
		pinPath:  filepath.Join(dir, "card.pin"),
		lockPath: filepath.Join(dir, "card.lock"),
	}
	cert, key := makeTestCert(t, elliptic.P384(), commonCertSubject)
	env.cert = cert
	env.key = key
	env.digest = thalesTestDigest(thalesTestOrigin, testNonce())
	sc := planScenario{
		cert:            env.cert,
		digest:          env.digest,
		pin:             testPIN,
		counterResponse: p.goodCounter(3),
		verifyResponse:  scriptOK(nil),
	}
	if tc.setup != nil {
		tc.setup(t, p, env, &sc)
	}
	if sc.pinSetup != nil {
		sc.pinSetup(t, env.pinPath)
	} else if err := os.WriteFile(env.pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	if sc.lockPresent {
		content := sc.lockContent
		if content == "" {
			content = "locked\n"
		}
		if err := os.WriteFile(env.lockPath, []byte(content), 0600); err != nil {
			t.Fatal("write lock fixture")
		}
	}
	if sc.signatureData == nil && sc.signErr == nil && sc.stop == "" && sc.afterCounterErr == nil {
		r, s, err := ecdsa.Sign(rand.Reader, env.key, sc.digest[:])
		if err != nil {
			t.Fatal("make synthetic signature")
		}
		sc.signatureData = scriptRawRS(r, s)
	}
	var steps []scriptStep
	if !sc.lockPresent {
		steps = p.steps(sc)
	}
	card := newScriptCard(p.atr, steps)
	res := runScriptHelper(t, card, env.pinPath, env.lockPath, sc.ops)
	assertScriptError(t, res, tc.want.code)
	if res.openCount != tc.want.openCount {
		t.Fatalf("transport opened %d times, want %d", res.openCount, tc.want.openCount)
	}
	if card.mismatch >= 0 {
		t.Fatalf("scripted card saw an unexpected command at step %d", card.mismatch)
	}
	if card.next != len(card.steps) {
		t.Fatalf("scripted card used %d of %d expected commands", card.next, len(card.steps))
	}
	if card.transmitCalls != len(card.steps) {
		t.Fatalf("card received %d commands, want %d", card.transmitCalls, len(card.steps))
	}
	if card.verifyAttempts != tc.want.verifyAttempts {
		t.Fatalf("VERIFY attempts = %d, want %d", card.verifyAttempts, tc.want.verifyAttempts)
	}
	_, statErr := os.Stat(env.lockPath)
	if (statErr == nil) != tc.want.lockExists {
		t.Fatalf("lock marker exists = %v, want %v", statErr == nil, tc.want.lockExists)
	}
	if res.openCount == 1 {
		if card.beginCount != 1 || card.endCount != 1 || card.closeCount != 1 {
			t.Fatalf("transaction counts = begin %d end %d close %d, want 1 each",
				card.beginCount, card.endCount, card.closeCount)
		}
		if card.atrCalls != 1 {
			t.Fatalf("ATR calls = %d, want 1", card.atrCalls)
		}
	}
	assertSecretFree(t, res, testPIN, commonCertSubject)
}

func TestBothProfileGuards(t *testing.T) {
	for _, p := range guardProfiles() {
		p := p
		t.Run(p.name, func(t *testing.T) {
			for _, tc := range commonGuardCases(p) {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					runGuardCase(t, p, tc)
				})
			}
		})
	}
}

func TestResetAborts(t *testing.T) {
	for _, p := range guardProfiles() {
		p := p
		t.Run(p.name+"/after counter", func(t *testing.T) {
			// The counter read succeeds with 3/3 and the card resets before
			// the next command: the acquired lock stays and nothing retries
			// or reconnects.
			verifyAttempts := 0
			if p.name == "thales" {
				// For Thales the first command after the counter is the VERIFY.
				verifyAttempts = 1
			}
			runGuardCase(t, p, guardCase{
				name: "reset after counter",
				setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
					sc.afterCounterErr = fail(codeCardRemoved)
				},
				want: guardWant{code: codeCardRemoved, verifyAttempts: verifyAttempts, lockExists: true, openCount: 1},
			})
		})
		t.Run(p.name+"/after lock", func(t *testing.T) {
			runGuardCase(t, p, guardCase{
				name: "reset after lock",
				setup: func(t *testing.T, p guardProfile, env *guardEnv, sc *planScenario) {
					sc.verifyErr = fail(codeCardRemoved)
					sc.stop = "verify"
				},
				want: guardWant{code: codeCardRemoved, verifyAttempts: 1, lockExists: true, openCount: 1},
			})
		})
	}
}

func TestUnknownCard(t *testing.T) {
	thalesMatches := 0
	idemiaMatches := 0
	for _, p := range builtinProfiles() {
		if p == nil {
			continue
		}
		if p.matchesATR(thalesTestATR()) {
			thalesMatches++
			if p.matchesATR(idemiaTestATR()) {
				t.Fatal("a profile matched both the Thales and the IDEMIA ATR")
			}
		}
		if p.matchesATR(idemiaTestATR()) {
			idemiaMatches++
		}
	}
	if thalesMatches != 1 {
		t.Fatalf("built-in profiles matching the EstEID Thales ATR = %d, want 1", thalesMatches)
	}
	if idemiaMatches != 1 {
		t.Fatalf("built-in profiles matching the EstEID IDEMIA ATR = %d, want 1", idemiaMatches)
	}
	hybridA := append(append([]byte(nil), idemiaTestATR()[:len(idemiaTestATR())-1]...),
		thalesTestATR()[len(thalesTestATR())-1])
	hybridB := append(append([]byte(nil), thalesTestATR()[:len(thalesTestATR())-1]...),
		idemiaTestATR()[len(idemiaTestATR())-1])
	finEID := []byte{0x3B, 0x7F, 0x96, 0x00, 0x00, 0x80, 0x31, 0xB8, 0x65, 0xB0,
		0x85, 0x04, 0x02, 0x1B, 0x12, 0x00, 0xF6, 0x82, 0x90, 0x00}
	cases := []struct {
		name string
		atr  []byte
	}{
		{"empty", nil},
		{"short", []byte{0x3b, 0xfe}},
		{"thales prefix", thalesTestATR()[:len(thalesTestATR())-1]},
		{"thales extended", append(append([]byte(nil), thalesTestATR()...), 0x00)},
		{"hybrid idemia thales", hybridA},
		{"hybrid thales idemia", hybridB},
		{"fineid v3.1", finEID},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pinPath := filepath.Join(dir, "card.pin")
			lockPath := filepath.Join(dir, "card.lock")
			if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
				t.Fatal("write pin fixture")
			}
			card := newScriptCard(tc.atr, nil)
			res := runScriptHelper(t, card, pinPath, lockPath, nil)
			assertScriptError(t, res, codeUnsupportedCard)
			if res.openCount != 1 {
				t.Fatalf("transport opened %d times, want 1", res.openCount)
			}
			if card.atrCalls != 1 {
				t.Fatalf("ATR calls = %d, want 1", card.atrCalls)
			}
			if card.verifyAttempts != 0 {
				t.Fatalf("VERIFY attempts = %d, want 0", card.verifyAttempts)
			}
			if card.next != 0 || card.mismatch >= 0 || card.transmitCalls != 0 {
				t.Fatal("card received a command for an unsupported profile")
			}
			if card.beginCount != 1 || card.endCount != 1 || card.closeCount != 1 {
				t.Fatalf("transaction counts = begin %d end %d close %d, want 1 each",
					card.beginCount, card.endCount, card.closeCount)
			}
			if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
				t.Fatal("lock marker was written for an unsupported card")
			}
			assertSecretFree(t, res, testPIN)
		})
	}
}

func thalesHappySteps(cert []byte, digest [48]byte, sig []byte, lockPath string, sawLock *bool, getDataAPDU []byte) []scriptStep {
	steps := thalesTestCertSteps(cert)
	return append(steps,
		scriptStep{name: "get data", want: getDataAPDU, response: thalesTestCounterResponse(3)},
		scriptStep{
			name:     "verify",
			want:     thalesTestVerifyAPDU(testPIN),
			response: scriptOK(nil),
			onCall: func() {
				if _, err := os.Stat(lockPath); err == nil {
					*sawLock = true
				}
			},
		},
		scriptStep{name: "mse", want: thalesTestMSEAPDU(), response: scriptOK(nil)},
		scriptStep{name: "compute signature", want: thalesTestComputeAPDU(digest[:]), response: scriptOK(nil)},
		scriptStep{name: "get signature", want: thalesTestGetSignatureAPDU(), response: scriptOK(sig)},
	)
}

func TestSignHappyThales(t *testing.T) {
	var found cardProfile
	for _, p := range builtinProfiles() {
		if p != nil && p.matchesATR(thalesTestATR()) {
			if found != nil {
				t.Fatal("more than one built-in profile matches the EstEID Thales ATR")
			}
			found = p
		}
	}
	if found == nil {
		t.Fatal("built-in profiles do not recognise the EstEID Thales ATR")
	}
	if found.matchesATR(idemiaTestATR()) {
		t.Fatal("the EstEID Thales profile matched the IDEMIA ATR")
	}
	for _, p := range builtinProfiles() {
		if p != nil && p.matchesATR(idemiaTestATR()) && p.matchesATR(thalesTestATR()) {
			t.Fatal("a built-in profile matched both card ATRs")
		}
	}

	cases := []struct {
		name     string
		protocol cardProtocol
		build    func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep
	}{
		{
			name:     "raw signature",
			protocol: cardProtocolT1,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				return thalesHappySteps(cert, digest, raw, lockPath, sawLock, thalesTestGetDataAPDU(proto))
			},
		},
		{
			name:     "der signature",
			protocol: cardProtocolT1,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				return thalesHappySteps(cert, digest, der, lockPath, sawLock, thalesTestGetDataAPDU(proto))
			},
		},
		{
			name:     "protocol t0 get data",
			protocol: cardProtocolT0,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				return thalesHappySteps(cert, digest, raw, lockPath, sawLock, thalesTestGetDataAPDU(proto))
			},
		},
		{
			name:     "protocol t1 get data",
			protocol: cardProtocolT1,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				return thalesHappySteps(cert, digest, raw, lockPath, sawLock, thalesTestGetDataAPDU(proto))
			},
		},
		{
			name:     "wrong le retry",
			protocol: cardProtocolT1,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				steps := thalesHappySteps(cert, digest, raw, lockPath, sawLock, thalesTestGetDataAPDU(proto))
				steps = steps[:len(steps)-1]
				retry := append([]byte(nil), thalesTestGetSignatureAPDU()...)
				retry[len(retry)-1] = thalesGetSigLeCode
				return append(steps,
					scriptStep{
						name:     "get signature wrong le",
						want:     thalesTestGetSignatureAPDU(),
						response: []byte{0x6C, thalesGetSigLeCode},
					},
					scriptStep{name: "get signature retry", want: retry, response: scriptOK(raw)},
				)
			},
		},
		{
			name:     "get response chunks",
			protocol: cardProtocolT1,
			build: func(cert []byte, digest [48]byte, raw, der []byte, lockPath string, sawLock *bool, proto cardProtocol) []scriptStep {
				steps := thalesHappySteps(cert, digest, raw, lockPath, sawLock, thalesTestGetDataAPDU(proto))
				steps = steps[:len(steps)-1]
				first := append(append([]byte(nil), raw[:48]...), 0x61, 0x30)
				return append(steps,
					scriptStep{name: "get signature partial", want: thalesTestGetSignatureAPDU(), response: first},
					scriptStep{
						name:     "get response",
						want:     []byte{0x00, 0xC0, 0x00, 0x00, 0x30},
						response: scriptOK(raw[48:]),
					},
				)
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pinPath := filepath.Join(dir, "card.pin")
			lockPath := filepath.Join(dir, "card.lock")
			if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
				t.Fatal("write pin fixture")
			}
			cert, key := makeTestCert(t, elliptic.P384(), thalesCertSubject)
			digest := thalesTestDigest(thalesTestOrigin, testNonce())
			r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
			if err != nil {
				t.Fatal("make synthetic signature")
			}
			raw := scriptRawRS(r, s)
			der := idemiaTestDERSignature(r, s)
			sawLock := false
			steps := tc.build(cert, digest, raw, der, lockPath, &sawLock, tc.protocol)
			card := newScriptCard(thalesTestATR(), steps)
			card.protocol = tc.protocol
			res := runScriptHelper(t, card, pinPath, lockPath, nil)
			if res.code != 0 {
				t.Fatalf("exit code = %d, want 0 (script step %d)", res.code, card.next)
			}
			if res.stderr != "" {
				t.Fatalf("stderr = %q, want empty", res.stderr)
			}
			if card.mismatch >= 0 {
				t.Fatalf("scripted card saw an unexpected command at step %d", card.mismatch)
			}
			if card.next != len(card.steps) {
				t.Fatalf("scripted card used %d of %d expected commands", card.next, len(card.steps))
			}
			if card.transmitCalls != len(card.steps) {
				t.Fatalf("card received %d commands, want %d", card.transmitCalls, len(card.steps))
			}
			if card.atrCalls != 1 {
				t.Fatalf("ATR calls = %d, want 1", card.atrCalls)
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
				t.Fatalf("transaction counts = begin %d end %d close %d, want 1 each",
					card.beginCount, card.endCount, card.closeCount)
			}
			wantOut := `{"certificate":"` + base64.StdEncoding.EncodeToString(cert) +
				`","signature":"` + base64.StdEncoding.EncodeToString(raw) + `"}` + "\n"
			if res.stdout != wantOut {
				t.Fatal("stdout does not match the expected certificate and raw r||s proof")
			}
			got := decodeOutput(t, res.stdout)
			if got["certificate"] != base64.StdEncoding.EncodeToString(cert) {
				t.Fatal("certificate does not match the certificate read from the card")
			}
			rs, err := base64.StdEncoding.DecodeString(got["signature"])
			if err != nil || len(rs) != 96 {
				t.Fatal("output signature is not 96 bytes")
			}
			parsed, err := x509.ParseCertificate(cert)
			if err != nil {
				t.Fatal("parse synthetic certificate")
			}
			pub, ok := parsed.PublicKey.(*ecdsa.PublicKey)
			if !ok || pub.Curve != elliptic.P384() {
				t.Fatal("synthetic certificate is not P-384")
			}
			if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(rs[:48]), new(big.Int).SetBytes(rs[48:])) {
				t.Fatal("output signature does not verify with the card certificate")
			}
			assertSecretFree(t, res, testPIN, thalesCertSubject)
		})
	}
}
