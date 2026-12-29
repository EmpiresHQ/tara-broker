package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/catalog"
	"github.com/EmpiresHQ/tara-broker/router"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

type nativeCardTestSigner struct {
	key  *ecdsa.PrivateKey
	cert []byte

	mu      sync.Mutex
	origins []string
	sources []tara.LoginSource
	call    tara.CardAttempt
	calls   int
}

func (s *nativeCardTestSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	attempt, _ := tara.CardAttemptFromContext(ctx)
	s.mu.Lock()
	s.calls++
	s.origins = append(s.origins, origin)
	s.sources = append(s.sources, attempt.Source)
	s.call = attempt
	s.mu.Unlock()
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, cardLoopDigest(origin, nonce))
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	sv.FillBytes(sig[48:])
	return append([]byte(nil), s.cert...), sig, nil
}

type nativeCardTestAccess struct{}

func (nativeCardTestAccess) Ready() (bool, string) { return true, "" }
func (nativeCardTestAccess) Locked() bool          { return false }
func (nativeCardTestAccess) Busy() bool            { return false }

type nativeEperTransport struct {
	method string
	ctx    []byte

	mu     sync.Mutex
	hosts  []string
	paths  []string
	others []string
}

func (t *nativeEperTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.hosts = append(t.hosts, r.URL.Hostname())
	t.paths = append(t.paths, r.Method+" "+r.URL.Path)
	if r.URL.Hostname() != "eperearstikeskus.ee" {
		t.others = append(t.others, r.URL.Hostname()+"/"+r.URL.Path)
	}
	t.mu.Unlock()
	if r.URL.Hostname() != "eperearstikeskus.ee" {
		return nil, fmt.Errorf("unexpected request host %q", r.URL.Hostname())
	}
	reply := func(body []byte, cookies ...*http.Cookie) *http.Response {
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		for _, c := range cookies {
			h.Add("Set-Cookie", c.String())
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     h,
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    r,
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
		}
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/egp_core/rest/authenticate/id-card/challenge":
		body := []byte(`{"nonce":"` + strings.Repeat("n", 44) + `"}`)
		return reply(body, &http.Cookie{
			Name: "JSESSIONID", Value: "synthetic-native-session",
			Path: "/egp_core", Secure: true, HttpOnly: true,
		}), nil
	case r.Method == http.MethodPost && r.URL.Path == "/egp_core/rest/authenticate/id-card/auth":
		return reply([]byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null}}`)), nil
	case r.Method == http.MethodGet && r.URL.Path == "/egp_core/rest/get-session-context/":
		return reply(t.ctx), nil
	default:
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 64<<10))
			_ = r.Body.Close()
		}
		return &http.Response{
			StatusCode: http.StatusNotFound, Status: "404 Not Found",
			Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")),
			Request: r, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		}, nil
	}
}

func loadNativeEperContext(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "services", "health", "providers", "eperearstikeskus", "testdata", "context.json"))
	if err != nil {
		t.Fatalf("reading the synthetic eper context fixture: %v", err)
	}
	var top struct {
		Self struct {
			Body json.RawMessage `json:"body"`
		} `json:"self"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top.Self.Body) == 0 {
		t.Fatalf("the synthetic eper context fixture is malformed")
	}
	return top.Self.Body
}

func TestLoginWithCardNativeEperBindingFromMCP(t *testing.T) {
	var eper service.Provider
	for _, p := range catalog.Providers() {
		if p.Name() == "eperearstikeskus" {
			eper = p
			break
		}
	}
	if eper == nil {
		t.Fatal("catalog has no eperearstikeskus provider")
	}
	policies, err := service.Compile([]service.Provider{eper})
	if err != nil {
		t.Fatalf("service.Compile: %v", err)
	}
	key, certDER, _ := newCardLoopTestKey(t)
	signer := &nativeCardTestSigner{key: key, cert: certDER}
	tr := &nativeEperTransport{ctx: loadNativeEperContext(t)}
	clock := fakeportal.NewFakeClock(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC))

	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	unlockDaemonStore(t, st)
	if err := st.SetServiceEnabled("eperearstikeskus", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := clock.Now().Unix()
	err = st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: "Mari Maasikas"}, store.Session{
		Service: "eperearstikeskus", UserAgent: tara.DefaultUserAgent, Cookies: []store.Cookie{},
		ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now,
		LoginPerson: true, EnrollCard: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := st.DeleteSession("eperearstikeskus"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	if _, err := st.CreateTokenWithAccess("eper-card", hash, store.Access{
		Grants: []store.Grant{{
			Service: "eperearstikeskus", PrincipalID: cardLoopPersonCode, ActorID: cardLoopPersonCode,
		}},
		MayLogin: false,
	}, now, nil); err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}

	core, err := tara.New(tara.Options{
		Store:        st,
		Services:     []tara.Service{eper},
		Policies:     policies,
		Clock:        clock,
		Transport:    tr,
		Card:         signer,
		CardServices: []string{"eperearstikeskus"},
	})
	if err != nil {
		t.Fatalf("tara.New: %v", err)
	}
	if err := core.Start(); err != nil {
		t.Fatalf("core.Start: %v", err)
	}
	t.Cleanup(core.Close)

	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	rt, err := router.New(router.Options{
		Broker:   core,
		Store:    st,
		Services: []service.Provider{eper},
		Clock:    clock,
		Hosts:    []string{host},
		Card:     nativeCardTestAccess{},
	})
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	srv.Config.Handler = rt.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	sess := connectMCP(t, srv.URL+"/mcp", token)
	type reply struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "login_with_card", Arguments: map[string]any{"service": "eperearstikeskus"},
		})
		ch <- reply{res, err}
	}()
	var res *mcp.CallToolResult
	deadline := time.Now().Add(1500 * time.Millisecond)
	for res == nil {
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("login_with_card call failed: %v", r.err)
			}
			res = r.res
		default:
			if !time.Now().Before(deadline) {
				t.Fatal("login_with_card did not answer within 1.5s")
			}
			clock.Advance(tara.LoginPoll)
			time.Sleep(time.Millisecond)
		}
	}
	if res.IsError {
		t.Fatalf("login_with_card failed: %s", cardMCPText(t, res))
	}
	if got := cardMCPText(t, res); !strings.Contains(got, `"connected"`) {
		t.Fatalf("login_with_card answer = %q, want connected", got)
	}

	signer.mu.Lock()
	calls := signer.calls
	origins := append([]string(nil), signer.origins...)
	sources := append([]tara.LoginSource(nil), signer.sources...)
	call := signer.call
	signer.mu.Unlock()
	if calls != 1 {
		t.Fatalf("native card signer calls = %d, want 1", calls)
	}
	if len(origins) != 1 || origins[0] != eper.Origin() || origins[0] != "https://eperearstikeskus.ee" {
		t.Fatalf("native card signer origins = %v, want the portal's own origin", origins)
	}
	if len(sources) != 1 || sources[0] != tara.AgentCard || call.Source != tara.AgentCard {
		t.Fatalf("native card attempt source = %v/%v, want AgentCard", sources, call.Source)
	}
	if call.Service != "eperearstikeskus" {
		t.Fatalf("native card attempt service = %q, want eperearstikeskus", call.Service)
	}

	tr.mu.Lock()
	others := append([]string(nil), tr.others...)
	paths := append([]string(nil), tr.paths...)
	tr.mu.Unlock()
	if len(others) != 0 {
		t.Fatalf("native card login made requests outside the portal: %v", others)
	}
	joined := strings.Join(paths, ",")
	for _, want := range []string{
		"GET /egp_core/rest/authenticate/id-card/challenge",
		"POST /egp_core/rest/authenticate/id-card/auth",
		"GET /egp_core/rest/get-session-context/",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("native card login requests %v do not contain %q", paths, want)
		}
	}
	if strings.Contains(joined, "tara") {
		t.Fatalf("native card login made a TARA request: %v", paths)
	}
	status, err := core.Status("eperearstikeskus")
	if err != nil || status.State != tara.StateConnected || status.Principal == nil ||
		status.Principal.ID != cardLoopPersonCode {
		t.Fatal("the native card login did not connect the enrolled owner")
	}
	if _, err := st.LoadSession("eperearstikeskus"); err != nil {
		t.Fatalf("the native card login stored no session: %v", err)
	}
	cs, err := st.CardState("eperearstikeskus")
	if err != nil || cs.State != "enrolled" || cs.Owner != cardLoopPersonCode {
		t.Fatalf("native card state = %+v, %v", cs, err)
	}
}
