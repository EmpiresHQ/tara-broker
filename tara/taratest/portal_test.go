package taratest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// Synthetic values of the lifecycle fixture. None is a real person, portal or
// secret; no failure message prints any of them.
const (
	kitOrigin      = "https://portal.test"
	kitTARA        = "https://tara.test"
	kitService     = "kitportal"
	kitPrincipalID = "KIT-PRIN-8f2c1a"
	kitOtherID     = "KIT-OTHER-3a91d7"
	kitBodyMarker  = "KIT-BODY-MARKER-55d0"
	kitCookieName  = "__Host-SESSION"
	kitCookiePref  = "kitsess-"
)

// kitConfig chooses the variant of the lifecycle fixture.
type kitConfig struct {
	brokenRenewal              bool
	lyingLiveness              bool
	swapOnCall                 bool
	wrongLoginOffer            bool
	noopAdvance                bool
	skipRefreshCall            bool
	concurrentCall             bool
	rotateOnLiveness           bool
	raceCancel                 bool
	noProgressRefresh          bool
	unchangedRenewalAfterFirst bool
	margin                     time.Duration
	ttl                        time.Duration
	unhandled                  authn.Method
	extraOffer                 bool
	mode                       tara.Maintenance
	onCheck                    func(string)
}

// kitSession is one portal session of the fixture.
type kitSession struct {
	principal string
	subject   string
	expires   time.Time
}

// kitBackend is the in-memory portal of the lifecycle fixture, served through
// fakeportal.Transport on the exact portal origin.
type kitBackend struct {
	mu               sync.Mutex
	clock            *fakeportal.FakeClock
	ttl              time.Duration
	reportTTL        time.Duration
	sessions         map[string]kitSession
	refreshExtends   bool
	extendFirstOnly  bool
	refreshCount     int
	rotateOnLiveness bool
	rotations        int
	logins           []string
	paths            []string
	counter          int
}

func newKitBackend(clock *fakeportal.FakeClock, ttl time.Duration) *kitBackend {
	return &kitBackend{
		clock:          clock,
		ttl:            ttl,
		sessions:       make(map[string]kitSession),
		refreshExtends: true,
	}
}

func (b *kitBackend) cookieValue(r *http.Request) string {
	c, err := r.Cookie(kitCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// session returns the live session the request carries. b.mu must be held.
func (b *kitBackend) liveSessionLocked(r *http.Request) (kitSession, bool) {
	value := b.cookieValue(r)
	s, ok := b.sessions[value]
	if !ok || !b.clock.Now().Before(s.expires) {
		return kitSession{}, false
	}
	return s, true
}

func (b *kitBackend) newCookieLocked() string {
	b.counter++
	return kitCookiePref + strconv.Itoa(b.counter)
}

func (b *kitBackend) writeCookie(w http.ResponseWriter, value string) {
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name:     kitCookieName,
		Value:    value,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
	}).String())
}

func writeKitJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// swap changes the subject of every live session to the other person.
func (b *kitBackend) swap() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for value, s := range b.sessions {
		s.subject = kitOtherID
		b.sessions[value] = s
	}
}

// requestPaths returns every path the backend answered, in order.
func (b *kitBackend) requestPaths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.paths...)
}

// loginMethods returns the login methods the backend issued sessions for.
func (b *kitBackend) loginMethods() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.logins...)
}

func (b *kitBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.paths = append(b.paths, r.URL.Path)
	b.mu.Unlock()

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/test/login":
		b.serveLogin(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/current":
		b.serveCurrent(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/liveness":
		b.serveLiveness(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/refresh":
		b.serveRefresh(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/data":
		b.serveData(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (b *kitBackend) serveLogin(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.logins = append(b.logins, r.URL.Query().Get("method"))
	value := b.newCookieLocked()
	b.sessions[value] = kitSession{
		principal: kitPrincipalID,
		subject:   kitPrincipalID,
		expires:   b.clock.Now().Add(b.ttl),
	}
	b.mu.Unlock()
	b.writeCookie(w, value)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "<html>kit</html>")
}

func (b *kitBackend) serveCurrent(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	s, ok := b.liveSessionLocked(r)
	b.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	writeKitJSON(w, http.StatusOK, struct {
		IDCode string `json:"idCode"`
		Name   string `json:"name"`
	}{IDCode: s.subject, Name: "Kit Person"})
}

func (b *kitBackend) serveLiveness(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	old := b.cookieValue(r)
	s, ok := b.liveSessionLocked(r)
	if !ok {
		b.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	newValue := ""
	if b.rotateOnLiveness {
		delete(b.sessions, old)
		newValue = b.newCookieLocked()
		b.sessions[newValue] = s
		b.rotations++
	}
	exp := s.expires
	if b.reportTTL > 0 {
		if reported := b.clock.Now().Add(b.reportTTL); reported.Before(exp) {
			exp = reported
		}
	}
	b.mu.Unlock()
	if newValue != "" {
		b.writeCookie(w, newValue)
	}
	writeKitJSON(w, http.StatusOK, struct {
		ExpiresAt int64 `json:"expiresAt"`
	}{ExpiresAt: exp.Unix()})
}

func (b *kitBackend) serveRefresh(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	old := b.cookieValue(r)
	s, ok := b.liveSessionLocked(r)
	if !ok {
		b.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	b.refreshCount++
	if !b.refreshExtends || (b.extendFirstOnly && b.refreshCount > 1) {
		b.mu.Unlock()
		writeKitJSON(w, http.StatusOK, struct{}{})
		return
	}
	delete(b.sessions, old)
	value := b.newCookieLocked()
	s.expires = b.clock.Now().Add(b.ttl)
	b.sessions[value] = s
	b.rotations++
	b.mu.Unlock()
	b.writeCookie(w, value)
	writeKitJSON(w, http.StatusOK, struct{}{})
}

func (b *kitBackend) serveData(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	s, ok := b.liveSessionLocked(r)
	b.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("x-upp-personal-code") != s.subject {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	writeKitJSON(w, http.StatusOK, struct {
		ID      string `json:"id"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}{ID: "REC-1", Subject: s.subject, Body: kitBodyMarker})
}

// kitProvider is the minimal login provider of the lifecycle fixture. Its Run
// opens the approved portal start URL, the handler sets the session cookie and
// answers 200 on the portal origin, which supports a landed proof.
type kitProvider struct {
	offers []authn.Offer
}

func (p *kitProvider) ID() string { return "kitprov" }

func (p *kitProvider) Offers() []authn.Offer {
	return append([]authn.Offer(nil), p.offers...)
}

func kitOffers(extra bool) []authn.Offer {
	offers := []authn.Offer{{
		Binding:  "kit",
		Provider: "kitprov",
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}}
	if extra {
		offers = append(offers, authn.Offer{
			Binding:  "kit",
			Provider: "kitprov",
			Method:   authn.MethodSmartIDCode,
			Input:    authn.InputPersonalCode,
			Surface:  authn.SurfaceCompare,
		})
	}
	return offers
}

func (p *kitProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if ctx == nil || rt == nil {
		return authn.Proof{}, errors.New("kitprovider: missing context or runtime")
	}
	if offer.Binding != "kit" || offer.Provider != "kitprov" {
		return authn.Proof{}, errors.New("kitprovider: foreign offer")
	}
	if start.Redirect == "" {
		return authn.Proof{}, errors.New("kitprovider: no start")
	}
	reply, err := rt.Request(ctx, authn.Request{URL: start.Redirect, Follow: true})
	if err != nil {
		return authn.Proof{}, err
	}
	if reply.Status != http.StatusOK {
		return authn.Proof{}, errors.New("kitprovider: login start did not answer")
	}
	return authn.Proof{Kind: authn.Landed}, nil
}

func kitPrepare(_ context.Context, _ authn.PortalIO, offer authn.Offer) (authn.Start, error) {
	return authn.Start{
		Redirect: kitOrigin + "/test/login?method=" + url.QueryEscape(string(offer.Method)),
	}, nil
}

func kitFinalize(context.Context, authn.PortalIO, authn.Proof) error { return nil }

// kitPlugin is a self-only plugin with a current-person check, one read tool
// and the policy under test.
type kitPlugin struct {
	backend             *kitBackend
	clock               *fakeportal.FakeClock
	provider            *kitProvider
	sessionPolicy       tara.SessionPolicy
	brokenRenewal       bool
	lyingLiveness       bool
	skipRefresh         bool
	noProgressRefresh   bool
	unchangedAfterFirst bool
	refreshMu           sync.Mutex
	refreshCalls        int
}

var (
	_ service.Plugin    = (*kitPlugin)(nil)
	_ tara.Refresher    = (*kitPlugin)(nil)
	_ tara.SelfVerifier = (*kitPlugin)(nil)
)

func (p *kitPlugin) Name() string         { return kitService }
func (p *kitPlugin) Title() string        { return "Kit portal" }
func (p *kitPlugin) Origin() string       { return kitOrigin }
func (p *kitPlugin) LoginStart() string   { return kitOrigin + "/test/login" }
func (p *kitPlugin) LoginHosts() []string { return nil }

func (p *kitPlugin) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "current-user", Method: "GET", Path: "/api/current"},
		{Name: "liveness", Method: "GET", Path: "/api/liveness"},
		{Name: "refresh", Method: "GET", Path: "/api/refresh", StateChanging: true},
		{Name: "data", Method: "GET", Path: "/api/data", AgentReadable: true},
	}
}

func (p *kitPlugin) Manifest() service.Manifest {
	allowed := make([]authn.Method, 0, len(p.provider.offers))
	for _, o := range p.provider.offers {
		allowed = append(allowed, o.Method)
	}
	return service.Manifest{
		Category: "state",
		Icon:     "kit",
		Order:    1,
		Policy: tara.Policy{
			Login: tara.LoginPlan{Bindings: []authn.Binding{{
				Key:      "kit",
				Provider: p.provider,
				Allowed:  allowed,
				Prepare:  kitPrepare,
				Finalize: kitFinalize,
			}}},
			Session: p.sessionPolicy,
			Cookies: []tara.CookieRule{{Name: kitCookieName, Path: "/", Required: true}},
		},
	}
}

func kitStatus(ctx context.Context, c tara.Client, endpoint string) (*tara.Response, error) {
	if ctx == nil {
		return nil, tara.Errf(tara.CodeBadRequest, "context is nil")
	}
	resp, err := c.Do(ctx, tara.Request{Endpoint: endpoint})
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized:
		return nil, tara.ErrExpired
	case http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	return resp, nil
}

func (p *kitPlugin) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	resp, err := kitStatus(ctx, c, "current-user")
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	var cur struct {
		IDCode string `json:"idCode"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(resp.Body, &cur); err != nil || cur.IDCode == "" {
		return tara.Actor{}, time.Time{}, tara.Errf(tara.CodeUpstream, "malformed current user")
	}
	live, err := kitStatus(ctx, c, "liveness")
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	var lv struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	if err := json.Unmarshal(live.Body, &lv); err != nil || lv.ExpiresAt <= 0 {
		return tara.Actor{}, time.Time{}, tara.Errf(tara.CodeUpstream, "malformed liveness")
	}
	return tara.Actor{ID: cur.IDCode, Name: cur.Name, Kind: "person", Relation: "SELF"},
		time.Unix(lv.ExpiresAt, 0), nil
}

func (p *kitPlugin) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	if p.brokenRenewal || p.lyingLiveness {
		// The broken variant claims a false expiry without asking the portal.
		return p.clock.Now().Add(24 * time.Hour), nil
	}
	resp, err := kitStatus(ctx, c, "liveness")
	if err != nil {
		return time.Time{}, err
	}
	var lv struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	if err := json.Unmarshal(resp.Body, &lv); err != nil || lv.ExpiresAt <= 0 {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "malformed liveness")
	}
	return time.Unix(lv.ExpiresAt, 0), nil
}

func (p *kitPlugin) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	if p.brokenRenewal {
		// The broken variant asks for a refresh the portal does not extend and
		// reports a false extended expiry.
		if _, err := kitStatus(ctx, c, "refresh"); err != nil {
			return time.Time{}, err
		}
		return p.clock.Now().Add(24 * time.Hour), nil
	}
	if p.skipRefresh {
		// This variant never reaches the portal and claims a false expiry.
		return p.clock.Now().Add(24 * time.Hour), nil
	}
	if p.noProgressRefresh {
		// This variant refreshes the portal without extending its session and
		// returns the unchanged expiry.
		if _, err := kitStatus(ctx, c, "refresh"); err != nil {
			return time.Time{}, err
		}
		return p.Liveness(ctx, c)
	}
	if p.unchangedAfterFirst {
		p.refreshMu.Lock()
		p.refreshCalls++
		call := p.refreshCalls
		p.refreshMu.Unlock()
		if call > 1 {
			if _, err := kitStatus(ctx, c, "refresh"); err != nil {
				return time.Time{}, err
			}
			return p.Liveness(ctx, c)
		}
	}
	if _, err := kitStatus(ctx, c, "refresh"); err != nil {
		return time.Time{}, err
	}
	return p.Liveness(ctx, c)
}

func (p *kitPlugin) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	resp, err := kitStatus(ctx, c, "current-user")
	if err != nil {
		return tara.Actor{}, err
	}
	var cur struct {
		IDCode string `json:"idCode"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(resp.Body, &cur); err != nil || cur.IDCode == "" {
		return tara.Actor{}, tara.Errf(tara.CodeUpstream, "malformed current user")
	}
	return tara.Actor{ID: cur.IDCode, Name: cur.Name, Kind: "person", Relation: "SELF"}, nil
}

func (p *kitPlugin) Tools() []service.Tool {
	return []service.Tool{{
		Name:         "read",
		Description:  "Reads one record from the kit portal.",
		InputSchema:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","description":"Record id"}}}`),
		Handler:      kitRead,
	}}
}

func kitRead(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if op == nil || op.Client == nil {
		return nil, tara.Errf(tara.CodeBadRequest, "operation is missing")
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "data",
		Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
	})
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	var doc struct {
		ID      string `json:"id"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc.ID == "" {
		return nil, tara.Errf(tara.CodeUpstream, "malformed record")
	}
	if doc.Subject != op.Subject.ID {
		return nil, tara.Errf(tara.CodeUpstream, "the record belongs to another patient")
	}
	return map[string]string{"id": doc.ID}, nil
}

// kitMakeCase builds a fresh lifecycle case for one variant.
func kitMakeCase(cfg kitConfig) func(*testing.T) PortalCase {
	return func(t *testing.T) PortalCase {
		t.Helper()
		clock := fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
		backend := newKitBackend(clock, 15*time.Minute)
		backend.refreshExtends = !(cfg.brokenRenewal || cfg.noProgressRefresh)
		backend.extendFirstOnly = cfg.unchangedRenewalAfterFirst
		backend.rotateOnLiveness = cfg.rotateOnLiveness
		if cfg.ttl > 0 {
			backend.ttl = cfg.ttl
		}
		if cfg.skipRefreshCall {
			backend.ttl = 2 * time.Hour
			backend.reportTTL = 15 * time.Minute
		}
		mode := cfg.mode
		if mode == 0 {
			mode = tara.Renew
		}
		sessionPolicy := tara.SessionPolicy{Mode: mode}
		switch mode {
		case tara.Renew:
			sessionPolicy.Margin = tara.RefreshMargin
			if cfg.margin > 0 {
				sessionPolicy.Margin = cfg.margin
			}
		case tara.Probe:
			sessionPolicy.Every = 9 * time.Minute
		}
		plugin := &kitPlugin{
			backend:             backend,
			clock:               clock,
			provider:            &kitProvider{offers: kitOffers(cfg.extraOffer)},
			sessionPolicy:       sessionPolicy,
			brokenRenewal:       cfg.brokenRenewal,
			lyingLiveness:       cfg.lyingLiveness,
			skipRefresh:         cfg.skipRefreshCall,
			noProgressRefresh:   cfg.noProgressRefresh,
			unchangedAfterFirst: cfg.unchangedRenewalAfterFirst,
		}
		routes := map[string]http.Handler{kitOrigin: backend}
		return PortalCase{
			Plugin: plugin,
			Options: tara.Options{
				Clock:      clock,
				Transport:  fakeportal.Transport(routes),
				TARABase:   kitTARA,
				GovSSOHost: "govsso.test",
			},
			Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
				t.Helper()
				if cfg.unhandled != "" && offer.Method == cfg.unhandled {
					// This variant simulates a fixture that advertises a
					// modality its login callback never drives.
					return
				}
				opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
				if cfg.wrongLoginOffer {
					opts = tara.LoginOptions{Binding: "kit", Method: authn.MethodSmartIDQR}
				}
				if opts.Method != authn.MethodSmartIDQR {
					opts.IDCode = kitPrincipalID
				}
				if _, err := broker.BeginLogin(kitService, opts); err != nil {
					t.Fatalf("BeginLogin failed with code %q", tara.CodeOf(err))
				}
			},
			Call: func(t *testing.T, broker tara.Broker) {
				t.Helper()
				if cfg.swapOnCall {
					backend.swap()
				}
				tool := plugin.Tools()[0]
				hooks := tara.RunHooks{ToolName: tool.Name, Write: tool.Write}
				call := func() {
					_, _, _ = broker.Run(context.Background(), kitService, "", hooks,
						func(ctx context.Context, op *tara.Op) (any, error) {
							return tool.Handler(ctx, op, json.RawMessage(`{}`))
						})
				}
				if cfg.concurrentCall {
					var wg sync.WaitGroup
					for i := 0; i < 2; i++ {
						wg.Add(1)
						go func() {
							defer wg.Done()
							call()
						}()
					}
					wg.Wait()
					return
				}
				call()
			},
			Advance: func(t *testing.T, d time.Duration) {
				t.Helper()
				if !cfg.noopAdvance {
					clock.Advance(d)
				}
			},
			Check: func(t *testing.T, label string, broker tara.Broker) {
				t.Helper()
				if cfg.onCheck != nil {
					cfg.onCheck(label)
				}
				if cfg.raceCancel && label == "recovery" {
					started := make(chan struct{})
					release := make(chan struct{})
					done := make(chan struct{})
					ctx, cancel := context.WithCancel(context.Background())
					raceTool := plugin.Tools()[0]
					raceHooks := tara.RunHooks{
						ToolName: raceTool.Name, Write: raceTool.Write,
						Authorize: func(tara.Actor) error {
							close(started)
							<-release
							return nil
						},
					}
					go func() {
						<-started
						cancel()
						close(release)
					}()
					_, _, _ = broker.Run(ctx, kitService, "", raceHooks,
						func(ctx context.Context, op *tara.Op) (any, error) {
							defer close(done)
							return raceTool.Handler(ctx, op, json.RawMessage(`{}`))
						})
					<-done
				}
				st, err := broker.Status(kitService)
				if err != nil {
					t.Fatalf("Status failed with code %q at label %q", tara.CodeOf(err), label)
				}
				switch label {
				case "login", "call", "recovery":
					if st.State != tara.StateConnected {
						t.Fatalf("state at label %q is %q, want connected", label, st.State)
					}
					if st.Principal == nil || st.Principal.ID != kitPrincipalID {
						t.Fatalf("principal at label %q is not the logged-in person", label)
					}
				case "disable":
					if st.State != tara.StateDisabled {
						t.Fatalf("state at label %q is %q, want disabled", label, st.State)
					}
				}
			},
		}
	}
}

// kitFailureMessages returns every failure message as one string for substring
// assertions.
func kitFailureMessages(failures []Failure) string {
	parts := make([]string, 0, len(failures))
	for _, f := range failures {
		parts = append(parts, f.Subtest+": "+f.Msg)
	}
	return strings.Join(parts, "\n")
}

// assertNoKitSecrets checks that no failure message repeats a fixture secret.
func assertNoKitSecrets(t *testing.T, failures []Failure) {
	t.Helper()
	for _, f := range failures {
		for _, secret := range []string{kitPrincipalID, kitOtherID, kitBodyMarker, kitCookiePref} {
			if strings.Contains(f.Msg, secret) || strings.Contains(f.Subtest, secret) {
				t.Fatal("a kit failure message repeats a fixture secret")
			}
		}
	}
}

// TestKitLifecycle checks that a correct fixture passes the whole lifecycle
// and that the kit really drove login, a call, maintenance, restart and
// disable.
func TestKitLifecycle(t *testing.T) {
	var backend *kitBackend
	var labels []string
	failures := checkPortal(t, func(t *testing.T) PortalCase {
		c := kitMakeCase(kitConfig{onCheck: func(label string) {
			labels = append(labels, label)
		}})(t)
		backend = c.Plugin.(*kitPlugin).backend
		return c
	})
	if len(failures) != 0 {
		t.Fatalf("the correct fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
	paths := backend.requestPaths()
	methods := backend.loginMethods()
	if len(methods) == 0 || methods[0] != string(authn.MethodSmartIDQR) {
		t.Fatalf("the kit did not log in through the advertised QR offer: %d login(s)", len(methods))
	}
	wantLabels := []string{"login", "call", "recovery", "expiry", "disable"}
	if len(labels) != len(wantLabels) {
		t.Fatalf("the kit called Check with %d label(s) (%s), want %d", len(labels), strings.Join(labels, ","), len(wantLabels))
	}
	for i, want := range wantLabels {
		if labels[i] != want {
			t.Fatalf("Check label %d = %q, want %q", i, labels[i], want)
		}
	}
	if backend.rotations == 0 {
		t.Fatal("the lifecycle fixture never rotated its session cookie during maintenance")
	}
	wantPaths := []string{"/api/current", "/api/data", "/api/liveness", "/api/refresh"}
	joined := strings.Join(paths, ",")
	for _, want := range wantPaths {
		if !strings.Contains(joined, want) {
			t.Fatalf("the kit lifecycle never requested %s", want)
		}
	}
}

// TestKitMaintenanceModes checks the lifecycle on a passive portal and a
// liveness-probing portal: both pass and neither claims a renewal.
func TestKitMaintenanceModes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        tara.Maintenance
		wantRefresh bool
	}{
		{"passive", tara.Passive, false},
		{"probe", tara.Probe, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var backend *kitBackend
			failures := checkPortal(t, func(t *testing.T) PortalCase {
				c := kitMakeCase(kitConfig{mode: tc.mode})(t)
				backend = c.Plugin.(*kitPlugin).backend
				return c
			})
			if len(failures) != 0 {
				t.Fatalf("the %s fixture failed the kit:\n%s", tc.name, kitFailureMessages(failures))
			}
			sawRefresh := strings.Contains(strings.Join(backend.requestPaths(), ","), "/api/refresh")
			if sawRefresh != tc.wantRefresh {
				t.Fatalf("refresh requested = %v, want %v", sawRefresh, tc.wantRefresh)
			}
		})
	}
}

// TestKitChecksEveryOffer proves the kit drives every advertised login
// modality and reports the one the fixture does not handle.
func TestKitChecksEveryOffer(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{
		extraOffer: true,
		unhandled:  authn.MethodSmartIDCode,
	}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a portal whose promoted modality was never logged in")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "kit/smartid-code") {
		t.Fatalf("the kit did not name the unhandled offer in its failures:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitDetectsRoleSwap proves the kit catches a portal whose session
// resolves to another patient before a verified call.
func TestKitDetectsRoleSwap(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{swapOnCall: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a portal that swapped the patient")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "code") || !strings.Contains(msg, "upstream_failure") {
		t.Fatalf("the kit did not report the failed verified call after the swap:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitFindsBrokenRenewal proves the kit catches a Renew portal whose
// Refresh and Liveness claim a false expiry the portal does not honour.
func TestKitFindsBrokenRenewal(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{brokenRenewal: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a portal that reported a false expiry")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "expiry") {
		t.Fatalf("the kit did not relate the failure to the session expiry:\n%s", msg)
	}
	if !strings.Contains(msg, string(tara.CodeResourceDenied)) &&
		!strings.Contains(msg, string(tara.CodeNotConnected)) {
		t.Fatalf("the kit did not report the operation outcome after expiry:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitVerifiesLoginOffer proves the kit compares the actual login binding
// and method with the advertised offer.
func TestKitVerifiesLoginOffer(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{
		extraOffer:      true,
		wrongLoginOffer: true,
	}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a portal that logged in with QR for the classic offer")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "kit/smartid-code") {
		t.Fatalf("the kit did not report the mismatched offer:\n%s", msg)
	}
	if !strings.Contains(msg, "method") && !strings.Contains(msg, "binding") {
		t.Fatalf("the kit did not relate the failure to the login binding or method:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitDetectsRevokedSession proves the kit revokes a live portal session
// and requires the next access to be refused.
func TestKitDetectsRevokedSession(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{lyingLiveness: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a portal that kept serving after upstream revocation")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "revoked") {
		t.Fatalf("the kit did not report the upstream revocation refusal:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitDetectsNoopAdvance proves the kit checks the clock really moved.
func TestKitDetectsNoopAdvance(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{noopAdvance: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a fixture whose Advance did not move the clock")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "clock") {
		t.Fatalf("the kit did not report the clock progression:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitDetectsSkippedMaintenance proves the kit requires scheduled
// maintenance to reach the portal.
func TestKitDetectsSkippedMaintenance(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{skipRefreshCall: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a Renew portal whose scheduled refresh never reached the portal")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "refresh") || !strings.Contains(msg, "expiry") {
		t.Fatalf("the kit did not report the skipped scheduled refresh:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitConcurrentCalls proves the kit observation and failure collection is
// safe under concurrent Run calls.
func TestKitConcurrentCalls(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{concurrentCall: true}))
	if len(failures) != 0 {
		t.Fatalf("the concurrent fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
}

// TestKitDetectsStaleRotatedCookie checks the post-restart cookie comparison.
func TestKitDetectsStaleRotatedCookie(t *testing.T) {
	problems := staleRotatedCookieProblems(
		map[string]string{"__Host-SESSION": "fresh-value"},
		[]kitRequestObservation{{
			origin:  kitOrigin,
			cookies: map[string]string{"__Host-SESSION": "stale-value"},
		}},
	)
	if len(problems) == 0 {
		t.Fatal("the rotation check accepted a request that carried a stale rotated cookie")
	}
	if strings.Contains(strings.Join(problems, " "), "stale-value") ||
		strings.Contains(strings.Join(problems, " "), "fresh-value") {
		t.Fatal("the rotation check repeated a cookie value")
	}

	// A response that issues a replacement before the saved cookie was ever
	// observed must not make the next request carrying only the replacement
	// acceptable.
	problems = staleRotatedCookieProblems(
		map[string]string{"__Host-SESSION": "saved-value"},
		[]kitRequestObservation{
			{origin: kitOrigin, set: map[string]string{"__Host-SESSION": "replacement"}},
			{origin: kitOrigin, cookies: map[string]string{"__Host-SESSION": "replacement"}},
		},
	)
	if len(problems) == 0 {
		t.Fatal("the rotation check accepted a rotation whose saved cookie was never observed")
	}
	if strings.Contains(strings.Join(problems, " "), "saved-value") ||
		strings.Contains(strings.Join(problems, " "), "replacement") {
		t.Fatal("the rotation check repeated a cookie value")
	}
}

// TestKitShortLivedRenewal checks that a Renew session whose expiry is
// already inside its margin is renewed at max(now+RetryMin, expiry-Margin)
// instead of being failed before any refresh is due.
func TestKitShortLivedRenewal(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{ttl: 3 * time.Minute}))
	if len(failures) != 0 {
		t.Fatalf("the short-lived Renew fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
}

// TestKitTracksRecoveryCookieRotation checks that a second cookie rotation
// issued during recovery is accepted as the new expected value instead of
// being rejected as a stale cookie.
func TestKitTracksRecoveryCookieRotation(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{rotateOnLiveness: true}))
	if len(failures) != 0 {
		t.Fatalf("the rotating fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
}

// TestKitCancellationRace exercises a caller that gives up while the worker
// still runs the operation: the race detector must find no race on the kit's
// operation observations.
func TestKitCancellationRace(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{raceCancel: true}))
	if len(failures) != 0 {
		t.Fatalf("the cancellation fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
}

// TestKitLongMarginRenewal checks a valid Renew policy whose margin is longer
// than the portal session lifetime: the core renews at now+RetryMin and the
// kit must follow those refreshes without deadlocking.
func TestKitLongMarginRenewal(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{margin: 16 * time.Minute}))
	if len(failures) != 0 {
		t.Fatalf("the long-margin Renew fixture failed the kit:\n%s", kitFailureMessages(failures))
	}
}

// TestKitDetectsUnchangedRenewal checks that a completed renewal which
// schedules a retry without advancing the expiry fails the maintenance check.
func TestKitDetectsUnchangedRenewal(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{noProgressRefresh: true}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted a renewal that did not advance the expiry")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "maintenance") || !strings.Contains(msg, "expiry") {
		t.Fatalf("the kit did not report the unchanged renewal as a maintenance failure:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}

// TestKitDetectsUnchangedAfterRestart checks that a successful first renewal
// followed by an unchanged expiry after restart is reported as a failed
// maintenance check during the expiry advance instead of deadlocking.
func TestKitDetectsUnchangedAfterRestart(t *testing.T) {
	failures := checkPortal(t, kitMakeCase(kitConfig{
		unchangedRenewalAfterFirst: true,
		ttl:                        3 * time.Minute,
	}))
	if len(failures) == 0 {
		t.Fatal("the kit accepted an unchanged renewal after restart")
	}
	msg := kitFailureMessages(failures)
	if !strings.Contains(msg, "maintenance") || !strings.Contains(msg, "expiry") {
		t.Fatalf("the kit did not report the unchanged renewal after restart:\n%s", msg)
	}
	assertNoKitSecrets(t, failures)
}
