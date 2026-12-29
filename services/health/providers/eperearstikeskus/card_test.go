package eperearstikeskus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func newEperCardIdentity(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generating synthetic P-384 key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic eper card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating synthetic certificate: %v", err)
	}
	return key, der
}

func eperCardToken(t *testing.T, key *ecdsa.PrivateKey, cert []byte, origin, nonce string) authn.WebEIDToken {
	t.Helper()
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	digest := sha512.Sum384(buf)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("signing synthetic card proof: %v", err)
	}
	raw := make([]byte, 96)
	r.FillBytes(raw[:48])
	s.FillBytes(raw[48:])
	return authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString(cert),
		Algorithm:             "ES384",
		Signature:             base64.StdEncoding.EncodeToString(raw),
		Format:                "web-eid:1.0",
		AppVersion:            "https://github.com/EmpiresHQ/tara-broker",
	}
}

type eperCardSigner struct {
	mu            sync.Mutex
	key           *ecdsa.PrivateKey
	cert          []byte
	signAs        string
	calls         int
	origins       []string
	signedOrigins []string
	nonces        []string
}

func (s *eperCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	if ctx == nil {
		return nil, nil, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	signed := origin
	if s.signAs != "" {
		signed = s.signAs
	}
	s.mu.Lock()
	s.calls++
	s.origins = append(s.origins, origin)
	s.signedOrigins = append(s.signedOrigins, signed)
	s.nonces = append(s.nonces, nonce)
	s.mu.Unlock()
	o := sha512.Sum384([]byte(signed))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	digest := sha512.Sum384(buf)
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, digest[:])
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	sv.FillBytes(sig[48:])
	return append([]byte(nil), s.cert...), sig, nil
}

func (s *eperCardSigner) snapshot() (calls int, origins, signed, nonces []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls,
		append([]string(nil), s.origins...),
		append([]string(nil), s.signedOrigins...),
		append([]string(nil), s.nonces...)
}

type cardCoreOptions struct {
	dir       string
	clock     *fakeportal.FakeClock
	signer    *eperCardSigner
	forced    []string
	transport http.RoundTripper
}

func openCardCore(t *testing.T, f *fakePortal, opt cardCoreOptions) (*tara.Core, *store.Store) {
	t.Helper()
	if opt.dir == "" {
		opt.dir = filepath.Join(t.TempDir(), "state")
	}
	if opt.clock == nil {
		opt.clock = fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))
	}
	f.SetNow(opt.clock.Now)
	st, err := store.Open(opt.dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	svc := newService(f.Origin())
	policy := tara.Policy{
		Session: sessionPolicy(),
		Cookies: sessionCookies(),
		Login:   tara.LoginPlan{Bindings: []authn.Binding{svc.loginBinding()}},
	}
	topt := tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): policy},
		Clock:     opt.clock,
		Transport: f.Transport(),
	}
	if opt.transport != nil {
		topt.Transport = opt.transport
	}
	if opt.signer != nil {
		topt.Card = opt.signer
	}
	if len(opt.forced) > 0 {
		topt.CardServices = append([]string(nil), opt.forced...)
	}
	core, err := tara.New(topt)
	if err != nil {
		st.Close()
		t.Fatalf("tara.New returned an error: code %q", tara.CodeOf(err))
	}
	if err := core.Start(); err != nil {
		core.Close()
		st.Close()
		t.Fatalf("Start returned an error: code %q", tara.CodeOf(err))
	}
	if err := core.Enable(portalName, "admin"); err != nil {
		core.Close()
		st.Close()
		t.Fatalf("Enable returned an error: code %q", tara.CodeOf(err))
	}
	return core, st
}

func newCardReadyPortal(t *testing.T) (*fakePortal, *eperCardSigner) {
	t.Helper()
	f := newFakePortal(t)
	key, cert := newEperCardIdentity(t)
	f.SetCardCert(cert)
	return f, &eperCardSigner{key: key, cert: cert}
}

func beginOwnerCard(t *testing.T, c *tara.Core, source tara.LoginSource) string {
	t.Helper()
	opt := tara.LoginOptions{Source: source}
	if source != tara.AutomaticCard {
		opt.Method = tara.LoginIDCard
	}
	id, err := c.BeginLogin(portalName, opt)
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	return id
}

func TestNativeCardPortal(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	dir := filepath.Join(t.TempDir(), "state")
	clock := fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))
	core, st := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer, forced: []string{portalName}})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})

	id := beginOwnerCard(t, core, tara.Owner)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
	view := loginView(core)
	if view.State != "done" || view.Error != "" {
		t.Fatalf("owner card login ended in state %q with error %q, want done", view.State, view.Error)
	}
	if view.AttemptID != id || view.Method != tara.LoginIDCard || view.Source != tara.Owner ||
		view.Surface != authn.SurfaceNone || view.Need != authn.InputNone {
		t.Fatal("owner card login view does not carry the local-card attempt")
	}
	calls, origins, signed, nonces := signer.snapshot()
	if calls != 1 || len(origins) != 1 || origins[0] != f.Origin() {
		t.Fatalf("signer calls = %d with origins %v, want one for the portal origin", calls, origins)
	}
	if signed[0] != f.Origin() {
		t.Fatal("the signer did not sign for the portal origin")
	}
	if len(nonces[0]) < 44 || len(nonces[0]) > 128 {
		t.Fatal("signer did not receive a bounded nonce")
	}
	if f.Count(opCardChallenge) != 1 || f.Count(opCardAuth) != 1 || f.Count(opContext) < 2 {
		t.Fatalf("card login made challenge=%d auth=%d context=%d calls", f.Count(opCardChallenge), f.Count(opCardAuth), f.Count(opContext))
	}
	recs := f.Requests()
	if len(recs) < 4 || recs[0].Path != cardChallengePath || recs[0].Method != http.MethodGet || len(recs[0].Body) != 0 {
		t.Fatal("the card login did not start with the declared challenge GET")
	}
	if recs[1].Path != cardAuthPath || recs[1].Method != http.MethodPost {
		t.Fatal("the card login did not submit on the declared auth route")
	}
	var outer map[string]json.RawMessage
	if err := json.Unmarshal(recs[1].Body, &outer); err != nil || !exactJSONKeys(outer, "application", "uiModule", "authToken") {
		t.Fatal("the card auth body is not the exact three-key object")
	}
	if app, ok := decodeJSONString(outer["application"]); !ok || app != "PATIENT" {
		t.Fatal("the card auth application is not PATIENT")
	}
	if ui, ok := decodeJSONString(outer["uiModule"]); !ok || ui != "DESKTOP" {
		t.Fatal("the card auth uiModule is not DESKTOP")
	}
	inner, ok := decodeJSONString(outer["authToken"])
	if !ok {
		t.Fatal("the card auth authToken is not a JSON string")
	}
	var token map[string]json.RawMessage
	if err := json.Unmarshal([]byte(inner), &token); err != nil || len(token) == 0 {
		t.Fatal("the card auth authToken string is not a JSON token object")
	}
	for _, rec := range recs {
		if rec.Header.Get("Accept") != acceptJSON || rec.Header.Get("Content-Type") != contentTypeJSON ||
			rec.Header.Get("Origin") != f.Origin() {
			t.Fatalf("the card login request %s did not send the portal headers", rec.Path)
		}
	}
	if recs[1].Header.Get("Cookie") == "" {
		t.Fatal("the card auth request did not carry the challenge session cookie")
	}
	status, err := core.Status(portalName)
	if err != nil || status.State != tara.StateConnected || status.Principal == nil || status.Principal.ID != testOwnerCode {
		t.Fatal("the native card login did not connect the verified owner")
	}
	state, err := st.CardState(portalName)
	if err != nil || state.Owner != testOwnerCode || state.State != "enrolled" {
		t.Fatal("the owner card login did not enroll the owner on the portal")
	}

	// A restart recovers the saved session without another login or proof.
	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}
	reopened, st2 := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer})
	t.Cleanup(func() {
		reopened.Close()
		st2.Close()
	})
	fakeportal.Eventually(t, func() bool {
		st, serr := reopened.Status(portalName)
		return serr == nil && st.State == tara.StateConnected && st.Principal != nil && st.Principal.ID == testOwnerCode
	})
	if calls, _, _, _ := signer.snapshot(); calls != 1 {
		t.Fatalf("restart called the signer again: %d calls, want 1", calls)
	}
}

func TestNativeCardOfferSnapshot(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	core, st := openCardCore(t, f, cardCoreOptions{signer: signer})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	status, err := core.Status(portalName)
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	if len(status.Offers) != 1 || status.Offers[0].Method != authn.MethodSmartIDQR || status.Offers[0].LocalCard {
		t.Fatal("ordinary offers include a card before the portal switch is on")
	}
	if err := core.SetCardEnabled(portalName, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled on returned an error with code %q", tara.CodeOf(err))
	}
	status, err = core.Status(portalName)
	if err != nil {
		t.Fatalf("Status after switch returned an error with code %q", tara.CodeOf(err))
	}
	if len(status.Offers) != 2 {
		t.Fatalf("enabled offers has %d entries, want QR and local card", len(status.Offers))
	}
	foundCard := false
	for _, o := range status.Offers {
		if o.Method == authn.MethodIDCard {
			foundCard = true
			if o.Binding != bindingKey || o.Provider != "direct" || o.Input != authn.InputNone ||
				o.Surface != authn.SurfaceNone || !o.LocalCard || o.StoredPush {
				t.Fatal("the native local-card offer does not have the local-card shape")
			}
		}
	}
	if !foundCard {
		t.Fatal("the enabled native binding does not advertise the local-card offer")
	}
}

func TestNativeCardChallengeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode fakeCardMode
	}{
		{"malformed", fakeCardChallengeMalformed},
		{"missing nonce", fakeCardChallengeMissingNonce},
		{"short nonce", fakeCardChallengeShortNonce},
		{"long nonce", fakeCardChallengeLongNonce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, signer := newCardReadyPortal(t)
			f.SetCardMode(tc.mode)
			core, st := openCardCore(t, f, cardCoreOptions{signer: signer, forced: []string{portalName}})
			t.Cleanup(func() {
				core.Close()
				st.Close()
			})
			beginOwnerCard(t, core, tara.Owner)
			fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
			if view := loginView(core); view.State != "failed" {
				t.Fatalf("bad challenge ended in state %q, want failed", view.State)
			}
			if calls, _, _, _ := signer.snapshot(); calls != 0 {
				t.Fatalf("bad challenge called the signer %d time(s), want 0", calls)
			}
			if f.Count(opCardAuth) != 0 || f.Count(opContext) != 0 {
				t.Fatal("bad challenge reached auth or context")
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatal("bad challenge stored a session")
			}
		})
	}
}

func TestNativeCardRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode fakeCardMode
	}{
		{"ERR", fakeCardAuthERR},
		{"REJ", fakeCardAuthREJ},
		{"201 with ACC", fakeCardAuth201},
		{"500 with ACC", fakeCardAuth500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, signer := newCardReadyPortal(t)
			f.SetCardMode(tc.mode)
			core, st := openCardCore(t, f, cardCoreOptions{signer: signer, forced: []string{portalName}})
			t.Cleanup(func() {
				core.Close()
				st.Close()
			})
			beginOwnerCard(t, core, tara.Owner)
			fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
			if view := loginView(core); view.State != "failed" {
				t.Fatalf("refused submit ended in state %q, want failed", view.State)
			}
			if calls, origins, _, _ := signer.snapshot(); calls != 1 || len(origins) != 1 || origins[0] != f.Origin() {
				t.Fatal("refused submit did not request exactly one proof for the portal origin")
			}
			if f.Count(opCardAuth) != 1 || f.Count(opContext) != 0 {
				t.Fatal("refused submit reached context or retried auth")
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatal("refused submit stored a session")
			}
		})
	}
}

func TestNativeCardMismatchedOrigin(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	signer.signAs = "https://tara.ria.ee"
	core, st := openCardCore(t, f, cardCoreOptions{signer: signer, forced: []string{portalName}})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	beginOwnerCard(t, core, tara.Owner)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
	if view := loginView(core); view.State != "failed" {
		t.Fatalf("a proof signed for another origin ended in state %q, want failed", view.State)
	}
	if calls, origins, signed, _ := signer.snapshot(); calls != 1 || origins[0] != f.Origin() || signed[0] == f.Origin() {
		t.Fatal("the mismatched-origin test did not keep the portal origin separate from the signature origin")
	}
	if f.Count(opCardAuth) != 1 || f.Count(opContext) != 0 {
		t.Fatal("a mismatched-origin proof reached context")
	}
	if _, err := st.LoadSession(portalName); err == nil {
		t.Fatal("a mismatched-origin proof stored a session")
	}
}

type cardChallengeSignalTransport struct {
	base http.RoundTripper
	done atomic.Bool
}

func (tr *cardChallengeSignalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tr.base.RoundTrip(r)
	if r.URL.Path == cardChallengePath {
		tr.done.Store(true)
	}
	return resp, err
}

func TestNativeCardCancellation(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	release := f.HoldNextCardChallenge()
	t.Cleanup(release)
	tr := &cardChallengeSignalTransport{base: f.Transport()}
	core, st := openCardCore(t, f, cardCoreOptions{signer: signer, forced: []string{portalName}, transport: tr})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	beginOwnerCard(t, core, tara.Owner)
	fakeportal.Eventually(t, func() bool {
		for _, rec := range f.Requests() {
			if rec.Path == cardChallengePath {
				return true
			}
		}
		return false
	})
	core.CancelLogin(portalName)
	release()
	fakeportal.Eventually(t, func() bool { return tr.done.Load() })
	if calls, _, _, _ := signer.snapshot(); calls != 0 {
		t.Fatalf("cancelled card login called the signer %d time(s), want 0", calls)
	}
	if f.Count(opCardAuth) != 0 || f.Count(opContext) != 0 {
		t.Fatal("cancelled card login continued to auth or context")
	}
}

func TestNativeCardAgentRefused(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	core, st := openCardCore(t, f, cardCoreOptions{signer: signer, forced: []string{portalName}})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	_, err := core.BeginLogin(portalName, tara.LoginOptions{
		Source: tara.Agent, Method: tara.LoginIDCard, TokenID: 1, ExpectedPrincipal: testOwnerCode,
	})
	if err == nil || err.Error() != "bad_request: an agent may not use local signing" {
		t.Fatalf("agent card login returned %v, want the fixed refusal", err)
	}
	if calls, _, _, _ := signer.snapshot(); calls != 0 {
		t.Fatal("agent card login reached the signer")
	}
}

func TestNativeNonceSingleUse(t *testing.T) {
	f := newFakePortal(t)
	key, cert := newEperCardIdentity(t)
	f.SetCardCert(cert)
	client := f.newClient(t)

	challengeResp := fakeDo(t, f, client, http.MethodGet, cardChallengePath, nil)
	challengeBody := fakeReadBody(t, challengeResp)
	if challengeResp.StatusCode != http.StatusOK {
		t.Fatalf("challenge status = %d, want 200", challengeResp.StatusCode)
	}
	nonce, err := parseCardNonce(challengeBody)
	if err != nil {
		t.Fatal("challenge did not return a readable nonce")
	}
	body, err := json.Marshal(cardAuthBodyWire{
		Application: "PATIENT",
		UIModule:    "DESKTOP",
		AuthToken:   mustMarshalCardToken(t, eperCardToken(t, key, cert, f.Origin(), nonce)),
	})
	if err != nil {
		t.Fatal("building the card auth body failed")
	}
	first := fakeDo(t, f, client, http.MethodPost, cardAuthPath, body)
	firstBody := fakeReadBody(t, first)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("card auth status = %d, want 200", first.StatusCode)
	}
	if !bytesContains(firstBody, `"ACC"`) {
		t.Fatal("card auth did not answer ACC")
	}
	replay := fakeDo(t, f, client, http.MethodPost, cardAuthPath, body)
	replay.Body.Close()
	if replay.StatusCode == http.StatusOK {
		t.Fatal("a replayed card auth carrying the consumed nonce was accepted")
	}
	if f.Count(opCardAuth) != 2 {
		t.Fatal("the fake did not count the replayed auth attempt")
	}
}

func mustMarshalCardToken(t *testing.T, tok authn.WebEIDToken) string {
	t.Helper()
	raw, err := json.Marshal(tok)
	if err != nil {
		t.Fatal("marshalling the synthetic token failed")
	}
	return string(raw)
}

func bytesContains(body []byte, want string) bool {
	return strings.Contains(string(body), want)
}

func TestNativeCardAutomatic(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	dir := filepath.Join(t.TempDir(), "state")
	clock := fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))
	core, st := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer})
	if err := core.SetCardEnabled(portalName, "admin", true); err != nil {
		st.Close()
		core.Close()
		t.Fatalf("SetCardEnabled returned an error with code %q", tara.CodeOf(err))
	}
	beginOwnerCard(t, core, tara.Owner)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
	if view := loginView(core); view.State != "done" {
		st.Close()
		core.Close()
		t.Fatalf("owner card login ended in state %q with error %q", view.State, view.Error)
	}
	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store failed: %v", err)
	}
	if err := st2.SetCardState(portalName, store.CardState{
		Owner: testOwnerCode, State: "eligible", Stop: "",
	}); err != nil {
		st2.Close()
		t.Fatalf("SetCardState eligible failed: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}

	restarted, st3 := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer})
	t.Cleanup(func() {
		restarted.Close()
		st3.Close()
	})
	beginOwnerCard(t, restarted, tara.AutomaticCard)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(restarted)) })
	view := loginView(restarted)
	if view.State != "done" || view.Source != tara.AutomaticCard || view.Error != "" {
		t.Fatalf("automatic card login ended in state %q source %v error %q, want done", view.State, view.Source, view.Error)
	}
	calls, origins, signed, _ := signer.snapshot()
	if calls != 2 {
		t.Fatalf("signer calls = %d, want owner and automatic proofs", calls)
	}
	for i := 0; i < 2; i++ {
		if origins[i] != f.Origin() || signed[i] != f.Origin() {
			t.Fatal("owner and automatic card logins did not both sign for the portal origin")
		}
	}
	status, err := restarted.Status(portalName)
	if err != nil || status.State != tara.StateConnected || status.Principal == nil || status.Principal.ID != testOwnerCode {
		t.Fatal("the automatic card login did not connect the enrolled owner")
	}
	state, err := st3.CardState(portalName)
	if err != nil || state.Owner != testOwnerCode || state.State != "enrolled" || state.Stop != "" {
		t.Fatal("the automatic card login did not keep the enrolled owner")
	}
}

func TestNativeCardAutomaticDifferentPerson(t *testing.T) {
	f, signer := newCardReadyPortal(t)
	dir := filepath.Join(t.TempDir(), "state")
	clock := fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))
	core, st := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer})
	if err := core.SetCardEnabled(portalName, "admin", true); err != nil {
		st.Close()
		core.Close()
		t.Fatalf("SetCardEnabled returned an error with code %q", tara.CodeOf(err))
	}
	beginOwnerCard(t, core, tara.Owner)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(core)) })
	if view := loginView(core); view.State != "done" {
		st.Close()
		core.Close()
		t.Fatalf("owner card login ended in state %q with error %q", view.State, view.Error)
	}
	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store failed: %v", err)
	}
	if err := st2.SetCardState(portalName, store.CardState{
		Owner: testOwnerCode, State: "eligible", Stop: "",
	}); err != nil {
		st2.Close()
		t.Fatalf("SetCardState eligible failed: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}

	f.SetContextRole(fakeContextOtherSelf)
	restarted, st3 := openCardCore(t, f, cardCoreOptions{dir: dir, clock: clock, signer: signer})
	t.Cleanup(func() {
		restarted.Close()
		st3.Close()
	})
	beginOwnerCard(t, restarted, tara.AutomaticCard)
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(restarted)) })
	view := loginView(restarted)
	if view.State != "failed" || view.Error != "the login was confirmed by a different person" {
		t.Fatalf("automatic login as another person ended in state %q with error %q", view.State, view.Error)
	}
	state, err := st3.CardState(portalName)
	if err != nil || state.Owner != testOwnerCode || state.State != "suspended" || state.Stop != "owner_changed" {
		t.Fatalf("automatic different person left card state owner=%q state=%q stop=%q", state.Owner, state.State, state.Stop)
	}
	if calls, _, _, _ := signer.snapshot(); calls != 2 {
		t.Fatalf("signer calls = %d, want owner and automatic attempt", calls)
	}
}
