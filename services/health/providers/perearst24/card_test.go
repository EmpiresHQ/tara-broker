package perearst24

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
	"errors"
	"html"
	"math/big"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func newPerearstCardIdentity(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generating synthetic P-384 key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic perearst card"},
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

func perearstCardDigest(origin, nonce string) [48]byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	return sha512.Sum384(buf)
}

type perearstCardSigner struct {
	mu            sync.Mutex
	key           *ecdsa.PrivateKey
	cert          []byte
	signAs        string
	calls         int
	origins       []string
	signedOrigins []string
	nonces        []string
}

func (s *perearstCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, nil, context.Canceled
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
	key, cert := s.key, append([]byte(nil), s.cert...)
	s.mu.Unlock()
	digest := perearstCardDigest(signed, nonce)
	r, sv, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	sv.FillBytes(sig[48:])
	return cert, sig, nil
}

func (s *perearstCardSigner) snapshot() (calls int, origins, signed, nonces []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls,
		append([]string(nil), s.origins...),
		append([]string(nil), s.signedOrigins...),
		append([]string(nil), s.nonces...)
}

var errPerearstCardProof = errors.New("synthetic card proof did not verify")

func perearstCardVerifyToken(tok authn.WebEIDToken, certDER []byte, origin, nonce string) error {
	if len(certDER) == 0 || nonce == "" {
		return errPerearstCardProof
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return errPerearstCardProof
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return errPerearstCardProof
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(tok.Signature)
	if err != nil || len(sig) != 96 {
		return errPerearstCardProof
	}
	r := new(big.Int).SetBytes(sig[:48])
	s := new(big.Int).SetBytes(sig[48:])
	digest := perearstCardDigest(origin, nonce)
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return errPerearstCardProof
	}
	return nil
}

func perearstCardNonce(index int) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(index)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func perearstCardSecret(index int) string {
	prefix := "SYNTHETIC-CARD-SECRET-" + strconv.Itoa(index) + "-"
	if len(prefix) >= 64 {
		return prefix[:64]
	}
	return prefix + strings.Repeat("0", 64-len(prefix))
}

// setCardConfig overrides the synthetic form config HTML for all tokens.
func (d *fakeDokobit) setCardConfig(fn func(token string) string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cardConfig = fn
}

// setCardChallenge overrides the challenge answer status and body; a zero
// status means HTTP 200.
func (d *fakeDokobit) setCardChallenge(status int, answer string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cardChallengeStatus = status
	d.cardChallengeAnswer = answer
}

// setCardLogin overrides the login answer status and body; a zero status
// means HTTP 200.
func (d *fakeDokobit) setCardLogin(status int, answer string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cardLoginStatus = status
	d.cardLoginAnswer = answer
}

// cardConfigFor returns the configured synthetic form config. It runs with
// d.mu held.
func (d *fakeDokobit) cardConfigFor(token string) string {
	if d.cardConfig != nil {
		return d.cardConfig(token)
	}
	return perearst24DokobitHTML(token)
}

func fakeCardConfig(methodsJSON, challengeURL, loginURL string) func(token string) string {
	return func(token string) string {
		challenge := strings.ReplaceAll(challengeURL, "{token}", token)
		login := strings.ReplaceAll(loginURL, "{token}", token)
		webEID, _ := json.Marshal(map[string]string{
			"loginUrl":       login,
			"challengeUrl":   challenge,
			"mobileLoginUrl": "/api/authentication/" + token + "/mobile/login",
		})
		return `<div id="dokobit-identity-config"` +
			` data-supported-methods="` + html.EscapeString(methodsJSON) + `"` +
			` data-web-e-id-config="` + html.EscapeString(string(webEID)) + `"></div>`
	}
}

// serveCardLocked answers the two measured Web eID card routes of the fake
// Dokobit host. It runs with d.mu held.
func (d *fakeDokobit) serveCardLocked(r *http.Request, token, op string, body []byte) *http.Response {
	if d.cardOrigin == "" || r.Header.Get("Origin") != d.cardOrigin ||
		r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	q := r.URL.Query()
	if len(q) != 1 || q.Get("locale") != "et" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	a := d.attemptLocked(token)
	switch op {
	case "challenge":
		if r.Method != http.MethodGet || len(body) != 0 {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil)
		}
		a.challengeCalls++
		if a.challengeCalls != 1 {
			return fakeResponse(r, http.StatusConflict, nil)
		}
		if d.cardChallengeStatus != 0 || d.cardChallengeAnswer != "" {
			status := d.cardChallengeStatus
			if status == 0 {
				status = http.StatusOK
			}
			return fakeResponse(r, status, []byte(d.cardChallengeAnswer))
		}
		nonce := perearstCardNonce(a.index)
		a.cardNonce = nonce
		out, err := json.Marshal(map[string]string{"status": "ok", "nonce": nonce})
		if err != nil {
			return fakeResponse(r, http.StatusInternalServerError, nil)
		}
		return fakeResponse(r, http.StatusOK, out)
	case "login":
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil)
		}
		a.logins++
		if a.logins != 1 {
			return fakeResponse(r, http.StatusConflict, nil)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(body, &doc); err != nil || len(doc) != 1 {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		raw, ok := doc["authToken"]
		if !ok {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		var encoded string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		tokenRaw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		var tok authn.WebEIDToken
		if err := json.Unmarshal(tokenRaw, &tok); err != nil {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		if err := authn.ValidateWebEIDToken(tok); err != nil {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		if err := perearstCardVerifyToken(tok, d.cardCert, d.cardOrigin, a.cardNonce); err != nil {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		if d.cardLoginStatus != 0 || d.cardLoginAnswer != "" {
			status := d.cardLoginStatus
			if status == 0 {
				status = http.StatusOK
			}
			return fakeResponse(r, status, []byte(d.cardLoginAnswer))
		}
		secret := perearstCardSecret(a.index)
		a.cardSecret = secret
		if d.onCardLogin != nil {
			d.onCardLogin(token, secret)
		}
		out, err := json.Marshal(map[string]string{"status": "ok", "secretToken": secret})
		if err != nil {
			return fakeResponse(r, http.StatusInternalServerError, nil)
		}
		return fakeResponse(r, http.StatusOK, out)
	default:
		return fakeResponse(r, http.StatusNotFound, nil)
	}
}

func (d *fakeDokobit) cardCounts() (challenge, login int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range d.attempts {
		challenge += a.challengeCalls
		login += a.logins
	}
	return challenge, login
}

type perearstCardCoreOpts struct {
	dir       string
	clock     *fakeportal.FakeClock
	signer    *perearstCardSigner
	transport http.RoundTripper
	forceCard bool
}

func openPerearstCardCore(t *testing.T, f *fakePortal, d *fakeDokobit, opt perearstCardCoreOpts) (*tara.Core, *store.Store) {
	t.Helper()
	if opt.dir == "" {
		opt.dir = filepath.Join(t.TempDir(), "state")
	}
	if opt.clock == nil {
		opt.clock = fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))
	}
	st, err := store.Open(opt.dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	svc := newService(f.Origin())
	tr := opt.transport
	if tr == nil {
		tr = &perearst24Transport{f: f, d: d}
	}
	topt := tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
		Clock:     opt.clock,
		Transport: tr,
		Card:      opt.signer,
	}
	if opt.forceCard {
		topt.CardServices = []string{portalName}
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

func perearstCardView(c *tara.Core) tara.LoginView { return c.Login(portalName) }

func perearstCardLoginOver(view tara.LoginView) bool {
	return view.State == "done" || view.State == "failed"
}

func beginPerearstOwnerCard(t *testing.T, c *tara.Core) string {
	t.Helper()
	id, err := c.BeginLogin(portalName, tara.LoginOptions{Source: tara.Owner, Method: tara.LoginIDCard})
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	return id
}

func newPerearstCardReady(t *testing.T) (*fakePortal, *fakeDokobit, *perearstCardSigner) {
	t.Helper()
	f := newFakePortal(t)
	d := newFakeDokobit(t)
	key, cert := newPerearstCardIdentity(t)
	signer := &perearstCardSigner{key: key, cert: cert}
	d.setCardProof(cert, f.Origin(), func(token, secret string) {
		f.ApproveDokobitCard(token, fakeOwnerCode, secret)
	})
	return f, d, signer
}

func TestPerearstCardLoginRestartAndPersonCheck(t *testing.T) {
	f, d, signer := newPerearstCardReady(t)
	dir := filepath.Join(t.TempDir(), "state")
	clock := fakeportal.NewFakeClock(time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC))
	core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{
		dir: dir, clock: clock, signer: signer, forceCard: true,
	})
	closed := false
	defer func() {
		if !closed {
			core.Close()
			st.Close()
		}
	}()

	id := beginPerearstOwnerCard(t, core)
	fakeportal.Eventually(t, func() bool { return perearstCardLoginOver(perearstCardView(core)) })
	view := perearstCardView(core)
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
		t.Fatal("the signer did not sign over the portal origin")
	}
	if len(nonces[0]) < 44 || len(nonces[0]) > 128 {
		t.Fatal("the signer did not receive a bounded nonce")
	}

	dreqs := d.Requests()
	if len(dreqs) != 3 {
		t.Fatalf("the card login sent %d Dokobit request(s), want 3", len(dreqs))
	}
	token := strings.TrimPrefix(dreqs[0].Path, "/auth/")
	if token == "" || strings.Contains(token, "/") {
		t.Fatal("the first Dokobit request is not the templated form config path")
	}
	if dreqs[0].Method != http.MethodGet || dreqs[0].Query != "locale=et&version=2" ||
		dreqs[0].Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		dreqs[0].Header.Get("Origin") != f.Origin() {
		t.Fatal("the card form config request does not carry the measured shape and headers")
	}
	if dreqs[1].Method != http.MethodGet ||
		dreqs[1].Path != "/api/authentication/"+token+"/web-eid/challenge" ||
		dreqs[1].Query != "locale=et" || len(dreqs[1].Body) != 0 ||
		dreqs[1].Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		dreqs[1].Header.Get("Origin") != f.Origin() {
		t.Fatal("the card challenge request does not carry the measured shape and headers")
	}
	if dreqs[2].Method != http.MethodPost ||
		dreqs[2].Path != "/api/authentication/"+token+"/web-eid/login" ||
		dreqs[2].Query != "locale=et" ||
		dreqs[2].Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		dreqs[2].Header.Get("Origin") != f.Origin() ||
		dreqs[2].Header.Get("Content-Type") != "application/json" {
		t.Fatal("the card login request does not carry the measured shape and headers")
	}
	var loginBody map[string]json.RawMessage
	if err := json.Unmarshal(dreqs[2].Body, &loginBody); err != nil || len(loginBody) != 1 {
		t.Fatal("the card login body is not the one-key authToken object")
	}
	var encoded string
	if raw, ok := loginBody["authToken"]; !ok || json.Unmarshal(raw, &encoded) != nil {
		t.Fatal("the card login body does not carry a string authToken")
	}
	rawToken, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal("the card login authToken is not standard base64")
	}
	var tok authn.WebEIDToken
	if err := json.Unmarshal(rawToken, &tok); err != nil {
		t.Fatal("the decoded authToken is not a Web eID token object")
	}
	if err := authn.ValidateWebEIDToken(tok); err != nil {
		t.Fatal("the decoded authToken is not a valid Web eID token")
	}

	attempt := fakePortalLatestFinishedAttempt(t, f)
	recs := f.Requests()
	if len(recs) < 4 {
		t.Fatalf("the card login made %d portal request(s), want config, mint, finish and person check", len(recs))
	}
	if recs[0].Method != http.MethodGet || recs[0].Path != "/api/config" {
		t.Fatal("the card login did not start with the portal config check")
	}
	if recs[1].Method != http.MethodPost || recs[1].Path != "/api/dokobit-session" || len(recs[1].Body) != 0 {
		t.Fatal("the card mint is not the empty-body POST /api/dokobit-session")
	}
	if recs[2].Method != http.MethodPost || recs[2].Path != "/api/login/dokobit" {
		t.Fatal("the card finish is not POST /api/login/dokobit")
	}
	wantFinish := `{"dokobitReturnToken":"` + attempt.secret + `","locale":"et"}`
	if string(recs[2].Body) != wantFinish {
		t.Fatal("the card finish body is not the exact return token and locale")
	}
	requireCookieValue(t, "the card finish request", recs[2].Header.Get("Cookie"),
		"CERTIFIC_SESSION_ID", attempt.preauth)
	var personCheck *fakeRequest
	for i := range recs {
		if i >= 3 && recs[i].Method == http.MethodGet && recs[i].Path == "/api/config" {
			personCheck = &recs[i]
		}
	}
	if personCheck == nil {
		t.Fatal("the card login made no config person check after finish")
	}
	requireCookieValue(t, "the card person check", personCheck.Header.Get("Cookie"),
		"CERTIFIC_SESSION_ID", attempt.rotated)
	requireCookieValue(t, "the card person check", personCheck.Header.Get("Cookie"),
		"x-auth", attempt.xauth)

	status, err := core.Status(portalName)
	if err != nil || status.State != tara.StateConnected || status.Principal == nil ||
		status.Principal.ID != fakeOwnerCode || status.Principal.Kind != "person" ||
		status.Principal.Relation != "SELF" {
		t.Fatal("the card login did not connect the verified owner principal")
	}
	state, err := st.CardState(portalName)
	if err != nil || state.Owner != fakeOwnerCode || state.State != "enrolled" {
		t.Fatal("the owner card login did not enroll the owner on the portal")
	}

	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store failed: %v", err)
	}
	closed = true
	reopened, st2 := openPerearstCardCore(t, f, d, perearstCardCoreOpts{
		dir: dir, clock: clock, signer: signer, forceCard: true,
	})
	t.Cleanup(func() {
		reopened.Close()
		st2.Close()
	})
	fakeportal.Eventually(t, func() bool {
		st, serr := reopened.Status(portalName)
		return serr == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == fakeOwnerCode
	})
	if calls, _, _, _ := signer.snapshot(); calls != 1 {
		t.Fatalf("restart called the signer again: %d calls, want 1", calls)
	}
	if got := len(d.Requests()); got != 3 {
		t.Fatalf("restart made %d extra Dokobit request(s), want none", got-3)
	}
}

func TestPerearstCardWrongOriginRejected(t *testing.T) {
	f, d, signer := newPerearstCardReady(t)
	signer.signAs = perearst24DokobitOrigin
	core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{signer: signer, forceCard: true})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	beginPerearstOwnerCard(t, core)
	fakeportal.Eventually(t, func() bool { return perearstCardLoginOver(perearstCardView(core)) })
	if view := perearstCardView(core); view.State != "failed" {
		t.Fatalf("a proof signed for another origin ended in state %q, want failed", view.State)
	}
	calls, origins, signed, _ := signer.snapshot()
	if calls != 1 || origins[0] != f.Origin() || signed[0] == f.Origin() {
		t.Fatal("the mismatched-origin test did not keep the portal origin separate from the signature origin")
	}
	if _, err := st.LoadSession(portalName); err == nil {
		t.Fatal("a mismatched-origin card proof stored a session")
	}
}

func TestPerearstCardFinishChecked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   []byte
	}{
		{"empty 200", http.StatusOK, []byte{}},
		{"missing key", http.StatusOK, []byte(`{"expiration":"SYNTHETIC","subject":"SYNTHETIC"}`)},
		{"malformed json", http.StatusOK, []byte(`{"expiration":`)},
		{"201 with all keys", http.StatusCreated, []byte(`{"expiration":"SYNTHETIC","subject":"SYNTHETIC","userClaim":"SYNTHETIC"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d, signer := newPerearstCardReady(t)
			f.SetFinishResponse(tc.status, tc.body)
			core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{signer: signer, forceCard: true})
			t.Cleanup(func() {
				core.Close()
				st.Close()
			})
			beginPerearstOwnerCard(t, core)
			fakeportal.Eventually(t, func() bool { return perearstCardLoginOver(perearstCardView(core)) })
			if view := perearstCardView(core); view.State != "failed" {
				t.Fatalf("card finish %s ended in state %q, want failed", tc.name, view.State)
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatalf("card finish %s published a session", tc.name)
			}
			if calls, _, _, _ := signer.snapshot(); calls != 1 {
				t.Fatalf("card finish %s called the signer %d time(s), want 1", tc.name, calls)
			}
		})
	}
}

type perearstCardHoldTransport struct {
	base    http.RoundTripper
	hit     chan struct{}
	release chan struct{}
	done    chan struct{}
	once    sync.Once
}

func (tr *perearstCardHoldTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/web-eid/challenge") {
		tr.once.Do(func() { close(tr.hit) })
		<-tr.release
		resp, err := tr.base.RoundTrip(r)
		close(tr.done)
		return resp, err
	}
	return tr.base.RoundTrip(r)
}

func TestPerearstCardCancellation(t *testing.T) {
	f, d, signer := newPerearstCardReady(t)
	tr := &perearstCardHoldTransport{
		base:    &perearst24Transport{f: f, d: d},
		hit:     make(chan struct{}),
		release: make(chan struct{}),
		done:    make(chan struct{}),
	}
	core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{
		signer: signer, transport: tr, forceCard: true,
	})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	beginPerearstOwnerCard(t, core)
	fakeportal.Eventually(t, func() bool {
		select {
		case <-tr.hit:
			return true
		default:
			return false
		}
	})
	core.CancelLogin(portalName)
	close(tr.release)
	fakeportal.Eventually(t, func() bool {
		select {
		case <-tr.done:
			return true
		default:
			return false
		}
	})
	if calls, _, _, _ := signer.snapshot(); calls != 0 {
		t.Fatalf("cancelled card login called the signer %d time(s), want 0", calls)
	}
	challenge, login := d.cardCounts()
	if challenge != 1 || login != 0 {
		t.Fatalf("cancelled card login made challenge=%d login=%d Dokobit calls, want 1 and 0", challenge, login)
	}
	if _, err := st.LoadSession(portalName); err == nil {
		t.Fatal("cancelled card login stored a session")
	}
}

func TestPerearstCardOffersAndAgentRefused(t *testing.T) {
	f, d, signer := newPerearstCardReady(t)
	core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{signer: signer})
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	status, err := core.Status(portalName)
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	if len(status.Offers) != 1 || status.Offers[0].Method != authn.MethodSmartIDCode ||
		status.Offers[0].LocalCard {
		t.Fatal("ordinary offers include the card before the portal switch is on")
	}
	if err := core.SetCardEnabled(portalName, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled returned an error with code %q", tara.CodeOf(err))
	}
	status, err = core.Status(portalName)
	if err != nil {
		t.Fatalf("Status after switch returned an error with code %q", tara.CodeOf(err))
	}
	if len(status.Offers) != 2 {
		t.Fatalf("enabled offers has %d entries, want classic Smart-ID and local card", len(status.Offers))
	}
	foundCard := false
	for _, o := range status.Offers {
		if o.Method == authn.MethodIDCard {
			foundCard = true
			if o.Binding != bindingKey || o.Provider != "dokobit" || o.Input != authn.InputNone ||
				o.Surface != authn.SurfaceNone || !o.LocalCard || o.StoredPush {
				t.Fatal("the Dokobit local-card offer does not have the local-card shape")
			}
		}
	}
	if !foundCard {
		t.Fatal("the enabled Dokobit binding does not advertise the local-card offer")
	}
	if _, err := core.BeginLogin(portalName, tara.LoginOptions{
		Source: tara.Agent, Method: tara.LoginIDCard, TokenID: 1, ExpectedPrincipal: fakeOwnerCode,
	}); err == nil {
		t.Fatal("an agent card login was admitted")
	}
	if calls, _, _, _ := signer.snapshot(); calls != 0 {
		t.Fatal("an agent card login reached the signer")
	}
}

func perearstCardPortalFinishRequests(f *fakePortal) int {
	n := 0
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/login/dokobit" {
			n++
		}
	}
	return n
}

// TestPerearstCardDokobitRefusalsThroughCore drives the real core with the
// fake signer through every Dokobit card refusal: invalid config or nonce must
// stop before signing, and status or non-200 refusals must publish no session
// and make no portal finish request.
func TestPerearstCardDokobitRefusalsThroughCore(t *testing.T) {
	defaultChallenge := "/api/authentication/{token}/web-eid/challenge"
	defaultLogin := "/api/authentication/{token}/web-eid/login"
	cases := []struct {
		name          string
		setup         func(*fakeDokobit)
		wantSignature int
		wantChallenge int
		wantLogin     int
	}{
		{
			name: "absent smartcard",
			setup: func(d *fakeDokobit) {
				d.setCardConfig(fakeCardConfig(`[{"id":"mobile"},{"id":"smartid"}]`, defaultChallenge, defaultLogin))
			},
			wantSignature: 0, wantChallenge: 0, wantLogin: 0,
		},
		{
			name: "foreign challenge path",
			setup: func(d *fakeDokobit) {
				d.setCardConfig(fakeCardConfig(
					`[{"id":"mobile"},{"id":"smartid"},{"id":"smartcard"}]`,
					"/api/authentication/{token}/web-eid/other", defaultLogin))
			},
			wantSignature: 0, wantChallenge: 0, wantLogin: 0,
		},
		{
			name: "mismatched login path",
			setup: func(d *fakeDokobit) {
				d.setCardConfig(fakeCardConfig(
					`[{"id":"mobile"},{"id":"smartid"},{"id":"smartcard"}]`,
					defaultChallenge, "/api/authentication/other-token/web-eid/login"))
			},
			wantSignature: 0, wantChallenge: 0, wantLogin: 0,
		},
		{
			name: "missing nonce",
			setup: func(d *fakeDokobit) {
				d.setCardChallenge(http.StatusOK, `{"status":"ok"}`)
			},
			wantSignature: 0, wantChallenge: 1, wantLogin: 0,
		},
		{
			name: "invalid short nonce",
			setup: func(d *fakeDokobit) {
				d.setCardChallenge(http.StatusOK, `{"status":"ok","nonce":"short"}`)
			},
			wantSignature: 0, wantChallenge: 1, wantLogin: 0,
		},
		{
			name: "challenge status error",
			setup: func(d *fakeDokobit) {
				d.setCardChallenge(http.StatusOK, `{"status":"error","message":"SYNTHETIC-PORTAL-TEXT-MARKER"}`)
			},
			wantSignature: 0, wantChallenge: 1, wantLogin: 0,
		},
		{
			name: "challenge 201",
			setup: func(d *fakeDokobit) {
				d.setCardChallenge(http.StatusCreated, "")
			},
			wantSignature: 0, wantChallenge: 1, wantLogin: 0,
		},
		{
			name: "challenge 500",
			setup: func(d *fakeDokobit) {
				d.setCardChallenge(http.StatusInternalServerError, "")
			},
			wantSignature: 0, wantChallenge: 1, wantLogin: 0,
		},
		{
			name: "login status error",
			setup: func(d *fakeDokobit) {
				d.setCardLogin(http.StatusOK, `{"status":"error","message":"SYNTHETIC-PORTAL-TEXT-MARKER"}`)
			},
			wantSignature: 1, wantChallenge: 1, wantLogin: 1,
		},
		{
			name: "login 201",
			setup: func(d *fakeDokobit) {
				d.setCardLogin(http.StatusCreated, "")
			},
			wantSignature: 1, wantChallenge: 1, wantLogin: 1,
		},
		{
			name: "login 500",
			setup: func(d *fakeDokobit) {
				d.setCardLogin(http.StatusInternalServerError, "")
			},
			wantSignature: 1, wantChallenge: 1, wantLogin: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, d, signer := newPerearstCardReady(t)
			tc.setup(d)
			core, st := openPerearstCardCore(t, f, d, perearstCardCoreOpts{
				signer: signer, forceCard: true,
			})
			t.Cleanup(func() {
				core.Close()
				st.Close()
			})
			beginPerearstOwnerCard(t, core)
			fakeportal.Eventually(t, func() bool { return perearstCardLoginOver(perearstCardView(core)) })
			if view := perearstCardView(core); view.State != "failed" {
				t.Fatalf("%s ended in state %q, want failed", tc.name, view.State)
			}
			if calls, _, _, _ := signer.snapshot(); calls != tc.wantSignature {
				t.Fatalf("%s called the signer %d time(s), want %d", tc.name, calls, tc.wantSignature)
			}
			challenge, login := d.cardCounts()
			if challenge != tc.wantChallenge || login != tc.wantLogin {
				t.Fatalf("%s made challenge=%d login=%d Dokobit calls, want %d and %d",
					tc.name, challenge, login, tc.wantChallenge, tc.wantLogin)
			}
			if got := perearstCardPortalFinishRequests(f); got != 0 {
				t.Fatalf("%s made %d portal finish request(s), want none", tc.name, got)
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatalf("%s published a session", tc.name)
			}
		})
	}
}
