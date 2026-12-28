package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func fakeCardSigBytes() []byte {
	b := make([]byte, 96)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}

// syntheticCardCertDER builds a self-signed certificate for a fresh key on
// curve, so the signer can validate a realistic DER X.509 certificate.
func syntheticCardCertDER(t *testing.T, curve elliptic.Curve) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatalf("generating a synthetic card key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating a synthetic card certificate: %v", err)
	}
	return der
}

func fakeCardReplyLine(certDER []byte) string {
	return `{"certificate":"` + base64.StdEncoding.EncodeToString(certDER) +
		`","signature":"` + base64.StdEncoding.EncodeToString(fakeCardSigBytes()) + `"}`
}

// shq quotes a value for a POSIX shell script.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeFakeCardHelper writes a small executable shell helper. It answers
// -protocol with protocol (a printf format), and otherwise runs body.
func writeFakeCardHelper(t *testing.T, protocol, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tara-cardsign")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-protocol\" ]; then printf " + shq(protocol) + "; exit 0; fi\n" +
		body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fake helper: %v", err)
	}
	return path
}

const cardTestPIN = "482913"

func newCardTestStore(t *testing.T, dir string) (*store.Store, *store.Keyring) {
	t.Helper()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod state dir: %v", err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetAdminHash("synthetic-card-admin-hash", time.Now().Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	keys := store.NewKeyring(st, time.Now, 1000, func(_, password string) bool {
		return password == "synthetic card password"
	})
	if res := keys.Unlock("synthetic card password"); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the test keyring = %q", res.Status)
	}
	return st, keys
}

func seedTestCardPIN(t *testing.T, st *store.Store, keys *store.Keyring, pin string) {
	t.Helper()
	cipher, err := keys.EncryptCardPIN([]byte(pin))
	if err != nil {
		t.Fatalf("EncryptCardPIN: %v", err)
	}
	if err := st.SetCardPIN(cipher, time.Now().Unix()); err != nil {
		t.Fatalf("SetCardPIN: %v", err)
	}
}

func newTestCardSigner(t *testing.T, helper, dir, pin string) *cardSigner {
	t.Helper()
	st, keys := newCardTestStore(t, dir)
	seedTestCardPIN(t, st, keys, pin)
	signer, err := newCardSigner(helper, dir, st, keys, time.Now)
	if err != nil {
		t.Fatalf("newCardSigner: %v", err)
	}
	return signer
}

// recordPreamble records invocations, arguments and stdin when their paths are
// non-empty.
func recordPreamble(invocations, argsFile, stdinFile string) string {
	var b strings.Builder
	if invocations != "" {
		fmt.Fprintf(&b, "echo sign >> %s\n", shq(invocations))
	}
	if argsFile != "" {
		fmt.Fprintf(&b, "printf '%%s\\n' \"$@\" > %s\n", shq(argsFile))
	}
	if stdinFile != "" {
		fmt.Fprintf(&b, "cat > %s\n", shq(stdinFile))
	}
	return b.String()
}

func invokeLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("reading the helper record: %v", err)
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func countInvocations(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("reading the invocation log: %v", err)
	}
	return strings.Count(string(data), "sign\n")
}

func waitForLogLine(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		for _, line := range invokeLines(t, path) {
			if line == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the helper to log %q", want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCardSignerRunsHelper(t *testing.T) {
	const origin = "https://tara.ria.ee"
	nonce := strings.Repeat("n", 44)

	t.Run("success arguments and mapping", func(t *testing.T) {
		dir := t.TempDir()
		certDER := syntheticCardCertDER(t, elliptic.P384())
		argsFile := filepath.Join(dir, "args.txt")
		stdinFile := filepath.Join(dir, "stdin.txt")
		invocations := filepath.Join(dir, "invocations.log")
		helper := writeFakeCardHelper(t, "2\\n",
			recordPreamble(invocations, argsFile, stdinFile)+
				"printf '%s\\n' "+shq(fakeCardReplyLine(certDER))+"\n")
		signer := newTestCardSigner(t, helper, dir, cardTestPIN)
		cert, sig, err := signer.Sign(context.Background(), origin, nonce)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		if !bytes.Equal(cert, certDER) {
			t.Errorf("Sign returned certificate bytes of length %d that differ from the helper reply", len(cert))
		}
		if !bytes.Equal(sig, fakeCardSigBytes()) {
			t.Errorf("Sign returned signature bytes of length %d that differ from the helper reply", len(sig))
		}

		args := invokeLines(t, argsFile)
		wantArgs := []string{
			"-lock-file", filepath.Join(dir, "card.lock"),
		}
		if !reflect.DeepEqual(args, wantArgs) {
			t.Errorf("helper arguments = %q, want %q", args, wantArgs)
		}

		rawStdin, err := os.ReadFile(stdinFile)
		if err != nil {
			t.Fatalf("reading the recorded helper stdin: %v", err)
		}
		wantStdin := []byte(`{"origin":"` + origin + `","nonce":"` + nonce + `","pin":"` + cardTestPIN + `","version":2}` + "\n")
		if !bytes.Equal(rawStdin, wantStdin) {
			t.Errorf("helper stdin has %d bytes and does not match the expected single JSON line of %d bytes",
				len(rawStdin), len(wantStdin))
		}
		if got := countInvocations(t, invocations); got != 1 {
			t.Errorf("the helper was invoked %d time(s), want 1", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "card.lock")); !os.IsNotExist(err) {
			t.Errorf("a successful helper run left a lock marker")
		}
	})

	t.Run("helper error mapping", func(t *testing.T) {
		cases := map[string]string{
			"no_reader":        "no card reader was found",
			"no_card":          "no card is in the reader",
			"card_busy":        "the card is busy",
			"unsupported_card": "the card is not supported",
			"locked_by_us":     "the card is locked by an earlier attempt; run tara-brokerd card unlock",
			"pin_tries_low":    "the PIN1 retry counter is not three",
			"wrong_pin":        "the PIN1 was wrong",
			"card_removed":     "the card was removed",
			"bad_request":      "the card helper refused the request",
			"internal":         "the card helper failed",
		}
		for code, want := range cases {
			dir := t.TempDir()
			helper := writeFakeCardHelper(t, "2\\n",
				"printf '%s\\n' "+shq(`{"error":"`+code+`"}`)+"; exit 1\n")
			signer := newTestCardSigner(t, helper, dir, cardTestPIN)
			_, _, err := signer.Sign(context.Background(), origin, nonce)
			if err == nil {
				t.Errorf("helper error %q returned no error", code)
				continue
			}
			if err.Error() != want {
				t.Errorf("helper error %q mapped to %q, want %q", code, err.Error(), want)
			}
			_, statErr := os.Stat(filepath.Join(dir, "card.lock"))
			if code == "wrong_pin" {
				if statErr != nil {
					t.Errorf("the wrong-PIN helper error %q did not leave the durable lock marker", code)
				}
			} else if !os.IsNotExist(statErr) {
				t.Errorf("the signer created a lock marker for the clean helper error %q", code)
			}
		}
	})

	t.Run("wrong pin marker suspends", func(t *testing.T) {
		dir := t.TempDir()
		invocations := filepath.Join(dir, "invocations.log")
		helper := writeFakeCardHelper(t, "2\\n",
			"echo sign >> "+shq(invocations)+"\n"+
				"printf 'tara-cardsign\\n' > "+shq(filepath.Join(dir, "card.lock"))+"\n"+
				"printf '%s\\n' "+shq(`{"error":"wrong_pin"}`)+"; exit 1\n")
		signer := newTestCardSigner(t, helper, dir, cardTestPIN)
		if _, _, err := signer.Sign(context.Background(), origin, nonce); err == nil || err.Error() != "the PIN1 was wrong" {
			t.Fatalf("the wrong-PIN helper reply did not map to the wrong-PIN error")
		}
		if _, err := os.Stat(filepath.Join(dir, "card.lock")); err != nil {
			t.Fatalf("the helper's lock marker is missing: %v", err)
		}
		if _, _, err := signer.Sign(context.Background(), origin, nonce); err == nil ||
			err.Error() != "card automation is suspended; run tara-brokerd card unlock" {
			t.Errorf("a suspended signer did not refuse the next signing request")
		}
		if got := countInvocations(t, invocations); got != 1 {
			t.Errorf("the helper was invoked %d time(s) while suspended, want 1", got)
		}
	})

	t.Run("invalid input never runs helper", func(t *testing.T) {
		dir := t.TempDir()
		certDER := syntheticCardCertDER(t, elliptic.P384())
		invocations := filepath.Join(dir, "invocations.log")
		helper := writeFakeCardHelper(t, "2\\n",
			recordPreamble(invocations, "", "")+
				"printf '%s\\n' "+shq(fakeCardReplyLine(certDER))+"\n")
		signer := newTestCardSigner(t, helper, dir, cardTestPIN)
		for _, tc := range []struct{ origin, nonce string }{
			{"http://tara.ria.ee", nonce},
			{"https://tara.ria.ee/auth", nonce},
			{origin, "too-short"},
		} {
			if _, _, err := signer.Sign(context.Background(), tc.origin, tc.nonce); err == nil ||
				err.Error() != "the card signing request is invalid" {
				t.Errorf("invalid signing input did not map to the invalid-request error")
			}
		}
		if got := countInvocations(t, invocations); got != 0 {
			t.Errorf("the helper was invoked %d time(s) for invalid input, want 0", got)
		}
	})

	t.Run("invalid reply suspends", func(t *testing.T) {
		certDER := syntheticCardCertDER(t, elliptic.P384())
		p256DER := syntheticCardCertDER(t, elliptic.P256())
		extraField := `{"certificate":"` + base64.StdEncoding.EncodeToString(certDER) +
			`","signature":"` + base64.StdEncoding.EncodeToString(fakeCardSigBytes()) + `","extra":"x"}`
		shortSig := `{"certificate":"` + base64.StdEncoding.EncodeToString(certDER) +
			`","signature":"AQID"}`
		cases := map[string]string{
			"bad json":                "printf 'not json\\n'\n",
			"extra field":             "printf '%s\\n' " + shq(extraField) + "\n",
			"short sig":               "printf '%s\\n' " + shq(shortSig) + "\n",
			"oversized":               "printf '%70000s\\n' '' | tr ' ' x\n",
			"bad exit code":           "printf '%s\\n' " + shq(fakeCardReplyLine(certDER)) + "; exit 1\n",
			"malformed certificate":   "printf '%s\\n' " + shq(fakeCardReplyLine([]byte("not-a-certificate"))) + "\n",
			"wrong curve certificate": "printf '%s\\n' " + shq(fakeCardReplyLine(p256DER)) + "\n",
		}
		for name, body := range cases {
			dir := t.TempDir()
			invocations := filepath.Join(dir, "invocations.log")
			helper := writeFakeCardHelper(t, "2\\n",
				recordPreamble(invocations, "", "")+body)
			signer := newTestCardSigner(t, helper, dir, cardTestPIN)
			_, _, err := signer.Sign(context.Background(), origin, nonce)
			if err == nil || err.Error() != "the card helper did not give a clear answer" {
				t.Errorf("%s did not map to the ambiguous-helper error (err=%v)", name, err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "card.lock")); statErr != nil {
				t.Errorf("%s did not leave the global suspension marker", name)
			}
			if _, _, err := signer.Sign(context.Background(), origin, nonce); err == nil ||
				err.Error() != "card automation is suspended; run tara-brokerd card unlock" {
				t.Errorf("%s did not suspend later signing", name)
			}
			if got := countInvocations(t, invocations); got != 1 {
				t.Errorf("%s invoked the helper %d time(s) after suspension, want 1", name, got)
			}
		}
	})

	t.Run("protocol validation", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := newCardSigner(filepath.Join(dir, "no-such-helper"), dir, nil, nil, time.Now); err == nil {
			t.Error("a missing helper was accepted")
		}
		bad := writeFakeCardHelper(t, "1\\n", "")
		if _, err := newCardSigner(bad, dir, nil, nil, time.Now); err == nil {
			t.Error("a helper reporting an incompatible protocol was accepted")
		}
	})
}

func TestCardSignerTimeout(t *testing.T) {
	dir := t.TempDir()
	const secretStderr = "SYNTHETIC-STDERR-NEVER-PRINT-9137"
	invocations := filepath.Join(dir, "invocations.log")
	helper := writeFakeCardHelper(t, "2\\n",
		recordPreamble(invocations, "", "")+
			"printf '%s' "+shq(secretStderr)+" >&2\n"+
			"sleep 5\n")
	signer := newTestCardSigner(t, helper, dir, cardTestPIN)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	nonce := strings.Repeat("t", 44)

	// Capture the process standard error: a helper diagnostic must not reach
	// it even when the execution times out.
	oldStderr := os.Stderr
	pr, pw, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("capturing stderr: %v", pipeErr)
	}
	os.Stderr = pw
	start := time.Now()
	_, _, err := signer.Sign(ctx, "https://tara.ria.ee", nonce)
	elapsed := time.Since(start)
	os.Stderr = oldStderr
	_ = pw.Close()
	var captured bytes.Buffer
	_, _ = io.Copy(&captured, pr)
	_ = pr.Close()

	if err == nil {
		t.Fatal("a hanging helper returned no error")
	}
	if strings.Contains(captured.String(), secretStderr) {
		t.Error("the helper diagnostic reached the process standard error")
	}
	if err.Error() != "the card helper timed out" {
		t.Errorf("timeout error = %q, want the fixed timeout message", err.Error())
	}
	if strings.Contains(err.Error(), secretStderr) {
		t.Error("the timeout error carries the helper's stderr text")
	}
	if strings.Contains(err.Error(), nonce) {
		t.Error("the timeout error carries the signing nonce")
	}
	if elapsed >= 2*time.Second {
		t.Errorf("the timeout call returned after %v, want it stopped promptly", elapsed)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "card.lock")); statErr != nil {
		t.Errorf("a timed-out helper did not suspend automation globally: %v", statErr)
	}
	if got := countInvocations(t, invocations); got != 1 {
		t.Errorf("the helper was invoked %d time(s) after the timeout, want 1", got)
	}

	_, _, err = signer.Sign(context.Background(), "https://tara.ria.ee", nonce)
	if err == nil || err.Error() != "card automation is suspended; run tara-brokerd card unlock" {
		t.Errorf("the signer did not stay suspended after a timeout")
	}
	if got := countInvocations(t, invocations); got != 1 {
		t.Errorf("the helper was invoked %d time(s) while suspended, want 1", got)
	}
}

func TestOneCardAcrossServices(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "serial.log")
	releasePath := filepath.Join(dir, "release")
	invocations := filepath.Join(dir, "invocations.log")
	certDER := syntheticCardCertDER(t, elliptic.P384())
	helper := writeFakeCardHelper(t, "2\\n",
		recordPreamble(invocations, "", "")+
			"echo start >> "+shq(logPath)+"\n"+
			"while [ ! -e "+shq(releasePath)+" ]; do sleep 0.01; done\n"+
			"echo end >> "+shq(logPath)+"\n"+
			"printf '%s\\n' "+shq(fakeCardReplyLine(certDER))+"\n")
	t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("go\n"), 0o600) })

	signer := newTestCardSigner(t, helper, dir, cardTestPIN)
	const origin = "https://tara.ria.ee"
	nonceA := strings.Repeat("a", 44)
	nonceB := strings.Repeat("b", 44)

	type topResult struct {
		cert []byte
		sig  []byte
		err  error
	}
	doneA := make(chan topResult, 1)
	go func() {
		cert, sig, err := signer.Sign(context.Background(), origin, nonceA)
		doneA <- topResult{cert: cert, sig: sig, err: err}
	}()
	waitForLogLine(t, logPath, "start")

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	doneB := make(chan topResult, 1)
	go func() {
		cert, sig, err := signer.Sign(ctxB, origin, nonceB)
		doneB <- topResult{cert: cert, sig: sig, err: err}
	}()

	// The second service must wait rather than run a second helper.
	select {
	case res := <-doneB:
		t.Fatalf("the second signing call returned before the first finished (err=%v)", res.err)
	case <-time.After(100 * time.Millisecond):
	}
	if got := countInvocations(t, invocations); got != 1 {
		t.Errorf("the helper was invoked %d time(s) while the first call was active, want 1", got)
	}
	cancelB()
	select {
	case res := <-doneB:
		if res.err == nil || res.err.Error() != "the card operation was cancelled" {
			t.Errorf("the cancelled wait returned %v, want the fixed cancellation error", res.err)
		}
	case <-time.After(time.Second):
		t.Fatal("a cancelled wait did not return promptly")
	}
	if got := countInvocations(t, invocations); got != 1 {
		t.Errorf("the cancelled wait invoked the helper (%d invocations, want 1)", got)
	}

	if err := os.WriteFile(releasePath, []byte("go\n"), 0o600); err != nil {
		t.Fatalf("releasing the first helper: %v", err)
	}
	select {
	case res := <-doneA:
		if res.err != nil {
			t.Fatalf("the first signing call failed: %v", res.err)
		}
		if !bytes.Equal(res.cert, certDER) || !bytes.Equal(res.sig, fakeCardSigBytes()) {
			t.Error("the first signing call returned the wrong certificate or signature bytes")
		}
	case <-time.After(time.Second):
		t.Fatal("the first signing call did not finish after release")
	}

	// Now the second service may run its own helper alone.
	certB, sigB, errB := signer.Sign(context.Background(), origin, nonceB)
	if errB != nil {
		t.Fatalf("the second signing call failed after the first finished: %v", errB)
	}
	if !bytes.Equal(certB, certDER) || !bytes.Equal(sigB, fakeCardSigBytes()) {
		t.Error("the second signing call returned the wrong certificate or signature bytes")
	}
	wantLog := []string{"start", "end", "start", "end"}
	if got := invokeLines(t, logPath); !reflect.DeepEqual(got, wantLog) {
		t.Errorf("helper serialization log = %q, want %q", got, wantLog)
	}
	if got := countInvocations(t, invocations); got != 2 {
		t.Errorf("the helper was invoked %d time(s), want 2", got)
	}
}

type cardTestProvider struct {
	service.Provider
	name string
}

func (p cardTestProvider) Name() string               { return p.name }
func (p cardTestProvider) Title() string              { return p.name }
func (p cardTestProvider) Origin() string             { return "https://health.example" }
func (p cardTestProvider) Endpoints() []tara.Endpoint { return nil }
func (p cardTestProvider) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (p cardTestProvider) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

// cardTestAuthProvider implements the local-card adapter capability.
type cardTestAuthProvider struct {
	id, binding string
}

func (p cardTestAuthProvider) ID() string { return p.id }
func (p cardTestAuthProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: p.binding, Provider: p.id,
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}, {
		Binding: p.binding, Provider: p.id,
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}}
}
func (p cardTestAuthProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, nil
}
func (p cardTestAuthProvider) LocalCardOffer() (authn.Offer, bool) {
	return authn.Offer{
		Binding: p.binding, Provider: p.id,
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}, true
}
func (p cardTestAuthProvider) LocalCardOrigin() string { return "https://tara.ria.ee" }
func (p cardTestAuthProvider) LocalCardRoutes() []authn.Route {
	return []authn.Route{{Key: "card-init", Method: "POST", Path: "/auth/id/init"}}
}

// plainCardTestAuthProvider offers QR only and has no local-card adapter.
type plainCardTestAuthProvider struct {
	id, binding string
}

func (p plainCardTestAuthProvider) ID() string { return p.id }
func (p plainCardTestAuthProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: p.binding, Provider: p.id,
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}}
}
func (p plainCardTestAuthProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, nil
}

func cardTestPolicy(provider authn.Provider, allowed []authn.Method) tara.Policy {
	return tara.Policy{Login: tara.LoginPlan{Bindings: []authn.Binding{{
		Key: "govsso", Provider: provider, Allowed: allowed,
	}}}}
}

func TestCardServiceValidationAndWiring(t *testing.T) {
	providers := []service.Provider{
		cardTestProvider{name: "health"},
		cardTestProvider{name: "fines"},
		cardTestProvider{name: "nocap"},
		cardTestProvider{name: "notallowed"},
	}
	cardProvider := cardTestAuthProvider{id: "govsso", binding: "govsso"}
	policies := map[string]tara.Policy{
		"health": cardTestPolicy(cardProvider, []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}),
		"fines":  cardTestPolicy(cardProvider, []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}),
		"nocap": cardTestPolicy(plainCardTestAuthProvider{id: "govsso", binding: "govsso"},
			[]authn.Method{authn.MethodSmartIDQR}),
		"notallowed": cardTestPolicy(cardProvider, []authn.Method{authn.MethodSmartIDQR}),
	}

	valid, err := validateCardServices([]string{"fines", "health", "fines"}, providers, policies)
	if err != nil {
		t.Fatalf("validateCardServices on known card services: %v", err)
	}
	if want := []string{"fines", "health"}; !reflect.DeepEqual(valid, want) {
		t.Errorf("validateCardServices = %q, want %q", valid, want)
	}
	if _, err := validateCardServices([]string{"nope"}, providers, policies); err == nil ||
		err.Error() != `unknown card service "nope"` {
		t.Errorf("validateCardServices did not refuse an unknown service with the fixed message")
	}
	if _, err := validateCardServices([]string{"nocap"}, providers, policies); err == nil ||
		err.Error() != `service "nocap" cannot log in with an ID card` {
		t.Error("validateCardServices accepted a service without a local-card login binding")
	}
	if _, err := validateCardServices([]string{"notallowed"}, providers, policies); err == nil ||
		err.Error() != `service "notallowed" cannot log in with an ID card` {
		t.Error("validateCardServices accepted a service whose binding forbids the ID card")
	}

	if got := cardHelperBeside("/opt/tara/tara-brokerd"); got != "/opt/tara/tara-cardsign" {
		t.Errorf("cardHelperBeside = %q, want %q", got, "/opt/tara/tara-cardsign")
	}

	// No configured services means no helper lookup and no card signer.
	executableCalled := false
	signer, services, err := cardOptionsFor(nil, "", t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { executableCalled = true; return "", nil }, nil)
	if err != nil || signer != nil || len(services) != 0 {
		t.Errorf("empty card services: signer present %t, services count %d, err %v; want nothing",
			signer != nil, len(services), err)
	}
	if executableCalled {
		t.Error("the executable was looked up with no card services configured")
	}

	// Unknown and incapable services fail the daemon start.
	if _, _, err := cardOptionsFor([]string{"nope"}, "", t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return "", nil }, nil); err == nil ||
		err.Error() != `unknown card service "nope"` {
		t.Error("cardOptionsFor did not refuse an unknown service")
	}
	if _, _, err := cardOptionsFor([]string{"nocap"}, "", t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return "", nil }, nil); err == nil ||
		err.Error() != `service "nocap" cannot log in with an ID card` {
		t.Error("cardOptionsFor did not refuse a service without local-card capability")
	}

	// A missing helper hides card without an error.
	missingDir := t.TempDir()
	signer, services, err = cardOptionsFor([]string{"health"}, filepath.Join(missingDir, "absent"), missingDir, nil, nil, nil,
		providers, policies, func() (string, error) { return "", nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || signer != nil || len(services) != 0 {
		t.Errorf("a missing helper: signer present %t, services count %d, err %v; want card hidden without error",
			signer != nil, len(services), err)
	}

	// A valid helper beside the executable is found and wired.
	exeDir := t.TempDir()
	helper := filepath.Join(exeDir, "tara-cardsign")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '2\\n'\n"), 0o755); err != nil {
		t.Fatalf("writing the fake helper beside the executable: %v", err)
	}
	signer, services, err = cardOptionsFor([]string{"health", "fines"}, "", t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return filepath.Join(exeDir, "tara-brokerd"), nil }, nil)
	if err != nil {
		t.Fatalf("cardOptionsFor with a valid helper: %v", err)
	}
	if signer == nil {
		t.Fatal("a valid helper produced no card signer")
	}
	if want := []string{"health", "fines"}; !reflect.DeepEqual(services, want) {
		t.Errorf("cardOptionsFor services = %q, want %q", services, want)
	}

	// An incompatible protocol hides card without failing the daemon.
	badHelper := writeFakeCardHelper(t, "1\\n", "")
	signer, services, err = cardOptionsFor([]string{"health"}, badHelper, t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return "", nil }, nil)
	if err != nil || signer != nil || len(services) != 0 {
		t.Errorf("an incompatible helper: signer present %t, services count %d, err %v; want card hidden without error",
			signer != nil, len(services), err)
	}
}

func TestHelperProtocolMismatch(t *testing.T) {
	providers := []service.Provider{cardTestProvider{name: "health"}}
	cardProvider := cardTestAuthProvider{id: "govsso", binding: "govsso"}
	policy := tara.Policy{
		Session: tara.SessionPolicy{Mode: tara.Passive},
		Login: tara.LoginPlan{Bindings: []authn.Binding{{
			Key:      "govsso",
			Provider: cardProvider,
			Allowed:  []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard},
			Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
				return authn.Start{}, nil
			},
			Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		}}},
	}
	policies := map[string]tara.Policy{"health": policy}

	offersFor := func(t *testing.T, signer *cardSigner, services []string) []authn.Method {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(filepath.Join(dir, "state"))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		core, err := tara.New(tara.Options{
			Store:        st,
			Services:     []tara.Service{providers[0]},
			Policies:     policies,
			Card:         signer,
			CardServices: services,
		})
		if err != nil {
			t.Fatalf("tara.New: %v", err)
		}
		if err := core.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(core.Close)
		if err := core.Enable("health", "admin"); err != nil {
			t.Fatalf("Enable: %v", err)
		}
		status, err := core.Status("health")
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		methods := make([]authn.Method, 0, len(status.Offers))
		for _, o := range status.Offers {
			methods = append(methods, o.Method)
		}
		return methods
	}

	check := func(t *testing.T, name, helper string, wantCard bool) {
		t.Helper()
		dir := t.TempDir()
		signer, services, err := cardOptionsFor([]string{"health"}, helper, dir, nil, nil, nil, providers, policies,
			func() (string, error) { return "", nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("%s: cardOptionsFor returned an error", name)
		}
		if wantCard {
			if signer == nil || !reflect.DeepEqual(services, []string{"health"}) {
				t.Fatalf("%s: card options not wired (signer present %t, services %q)", name, signer != nil, services)
			}
			if got, want := offersFor(t, signer, services),
				[]authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}; !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: offers = %v, want %v", name, got, want)
			}
			return
		}
		if signer != nil || len(services) != 0 {
			t.Fatalf("%s: card not disabled (signer present %t, services %q)", name, signer != nil, services)
		}
		if got, want := offersFor(t, signer, services),
			[]authn.Method{authn.MethodSmartIDQR}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: offers = %v, want only %v", name, got, want)
		}
	}

	t.Run("valid helper offers card and other methods", func(t *testing.T) {
		helper := writeFakeCardHelper(t, "2\\n", "")
		check(t, "valid helper", helper, true)
	})
	t.Run("absent helper hides card only", func(t *testing.T) {
		helper := filepath.Join(t.TempDir(), "missing-tara-cardsign")
		check(t, "absent helper", helper, false)
	})
	t.Run("incompatible protocol hides card only", func(t *testing.T) {
		helper := writeFakeCardHelper(t, "1\\n", "")
		check(t, "incompatible protocol", helper, false)
	})
	t.Run("empty protocol hides card only", func(t *testing.T) {
		helper := writeFakeCardHelper(t, "", "")
		check(t, "empty protocol", helper, false)
	})
}

// TestCardSetupDiscoversHelperWithEmptyFlag covers the separate helper
// discovery for card-capable bindings: an empty flag still finds a compatible
// helper and lists the card-capable services, while flag validation stays on
// the legacy flag path.
func TestCardSetupDiscoversHelperWithEmptyFlag(t *testing.T) {
	providers := []service.Provider{
		cardTestProvider{name: "health"},
		cardTestProvider{name: "plain"},
	}
	cardProvider := cardTestAuthProvider{id: "govsso", binding: "govsso"}
	policies := map[string]tara.Policy{
		"health": cardTestPolicy(cardProvider, []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}),
		"plain": cardTestPolicy(plainCardTestAuthProvider{id: "govsso", binding: "govsso"},
			[]authn.Method{authn.MethodSmartIDQR}),
	}
	helper := writeFakeCardHelper(t, "2\\n", "")
	signer, flag, capable, err := cardSetupFor(nil, helper, t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return "", nil }, nil)
	if err != nil {
		t.Fatalf("cardSetupFor with an empty flag: %v", err)
	}
	if signer == nil {
		t.Fatal("an empty flag still did not discover the compatible helper")
	}
	if len(flag) != 0 {
		t.Fatalf("cardSetupFor returned flag services %q with an empty flag", flag)
	}
	if want := []string{"health"}; !reflect.DeepEqual(capable, want) {
		t.Errorf("card-capable services = %q, want %q", capable, want)
	}
	if _, _, _, err := cardSetupFor([]string{"nope"}, helper, t.TempDir(), nil, nil, nil, providers, policies,
		func() (string, error) { return "", nil }, nil); err == nil {
		t.Fatal("cardSetupFor accepted an unknown flag service")
	}
}

// TestCardSignerReportsOwnerOutcome covers the owner attempt result carried
// out of daemon/card.go instead of being dropped, and survives a fresh signer
// reading the durable lock marker.
func TestCardSignerReportsOwnerOutcome(t *testing.T) {
	dir := t.TempDir()
	helper := writeFakeCardHelper(t, "2\\n", "printf '%s\\n' '{\"error\":\"wrong_pin\"}'; exit 1\n")
	st, keys := newCardTestStore(t, dir)
	seedTestCardPIN(t, st, keys, cardTestPIN)
	signer, err := newCardSigner(helper, dir, st, keys, time.Now)
	if err != nil {
		t.Fatalf("newCardSigner: %v", err)
	}
	if _, _, err := signer.Sign(context.Background(), "https://tara.ria.ee", strings.Repeat("n", 44)); err == nil {
		t.Fatal("the helper failure returned no error")
	} else {
		var coder interface{ CardResultCode() string }
		if !errors.As(err, &coder) || coder.CardResultCode() != "wrong_pin" {
			t.Fatal("the signer failure dropped its fixed result code")
		}
	}
	// A fresh signer sees a durable lock marker in the state directory.
	if err := os.WriteFile(filepath.Join(dir, "card.lock"), []byte("tara-brokerd\n"), 0o600); err != nil {
		t.Fatalf("writing card.lock: %v", err)
	}
	restarted, err := newCardSigner(writeFakeCardHelper(t, "2\\n", ""), dir, st, keys, time.Now)
	if err != nil {
		t.Fatalf("newCardSigner after restart: %v", err)
	}
	if !restarted.CardLocked() {
		t.Fatal("a fresh signer did not report an existing card.lock marker")
	}
}

// TestDaemonMissingHelperHidesCard covers daemon startup with a stored switch
// or forced -card-services opt-in when the helper is missing or incompatible:
// Core must receive no signer, and the dashboard must show no switch, offer,
// false global lock or enrollment.
func TestDaemonMissingHelperHidesCard(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-tara-cardsign")
	incompatible := writeFakeCardHelper(t, "1\\n", "")
	cases := []struct {
		name   string
		helper string
		stored bool
		forced bool
	}{
		{"stored switch, missing helper", missing, true, false},
		{"stored switch, incompatible helper", incompatible, true, false},
		{"forced flag, missing helper", missing, false, true},
		{"forced flag, incompatible helper", incompatible, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			dir := seedDir(t, func(st *store.Store) {
				if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
					t.Fatalf("SetAdminHash: %v", err)
				}
				if err := st.SetServiceEnabled("health", true, nil); err != nil {
					t.Fatalf("SetServiceEnabled: %v", err)
				}
				if tc.stored {
					if err := st.SetCardEnabled("health", true, nil); err != nil {
						t.Fatalf("SetCardEnabled: %v", err)
					}
				}
			})
			var liveStore *store.Store
			var gotCard tara.CardSigner
			d := testDepsWith(p, func(st *store.Store) { liveStore = st })
			baseHook := d.core
			d.core = func(o *tara.Options) {
				baseHook(o)
				gotCard = o.Card
			}
			cfg := testConfig(dir)
			cfg.CardHelper = tc.helper
			if tc.forced {
				cfg.CardServices = []string{"health"}
			}
			h := startRun(t, cfg, d)
			info := h.waitReady(t)
			if gotCard != nil {
				t.Fatal("the daemon wired a nil signer into Options.Card")
			}
			page := newE2EDashboard(t, info.DashboardURL)
			page.login()
			servicesPage := page.page("/")
			for _, notWant := range []string{
				`action="/services/health/card"`,
				"Log in by ID card",
				"locked for all portals",
				"the shared card lock",
			} {
				if strings.Contains(servicesPage, notWant) {
					t.Errorf("the services page contains %q without a helper", notWant)
				}
			}
			loginPage := page.page("/services/health/login")
			for _, notWant := range []string{
				`value="id-card"`,
				"Log in by ID card",
				"Only the owner can start an ID card login",
				"locked for all portals",
				"the shared card lock",
			} {
				if strings.Contains(loginPage, notWant) {
					t.Errorf("the connect page contains %q without a helper", notWant)
				}
			}
			cs, err := liveStore.CardState("health")
			if err != nil {
				t.Fatalf("CardState: %v", err)
			}
			if cs.Owner != "" || cs.State != "off" || cs.Stop != "" || cs.LastResult != "" {
				t.Fatal("a missing helper left card enrollment or a result behind")
			}
			if cs.Enabled != tc.stored {
				t.Errorf("stored switch = %v, want %v", cs.Enabled, tc.stored)
			}
			if err := h.stop(t); err != nil {
				t.Fatalf("daemon stop: %v", err)
			}
		})
	}
}
