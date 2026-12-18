package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

var (
	baseToolNames  = []string{"call", "describe_service", "list_services"}
	loginToolNames = []string{"call", "describe_service", "list_services", "login", "login_status"}
)

// newRouterHTTPServer serves a router handler over loopback httptest and
// returns the router, store and server. useLive controls whether the one-time
// viewer issuer is configured.
func newRouterHTTPServer(t *testing.T, s *store.Store, broker tara.Broker,
	providers []service.Provider, live *fakeLoginIssuer, useLive bool) (*Router, *httptest.Server) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	opt := Options{
		Broker:   broker,
		Store:    s,
		Services: providers,
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{host},
	}
	if useLive {
		opt.Live = live
	}
	r, err := New(opt)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return r, srv
}

func connectMCP(t *testing.T, srv *httptest.Server, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "router-e16-test", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func listedToolNames(t *testing.T, sess *mcp.ClientSession) []string {
	t.Helper()
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// TestToolsListTokenIsolation alternates two tokens against the one stateless
// handler: the eligible MayLogin token sees five tools and eligible offers,
// the plain token sees three tools and no offers.
func TestToolsListTokenIsolation(t *testing.T) {
	s := openTestStore(t)
	seedRuleLogin(t, s)
	nonStoredClassic := authn.Offer{
		Binding: "classic", Provider: "direct", Method: authn.MethodSmartIDCode,
		Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare,
	}
	nonStoredMobile := authn.Offer{
		Binding: "mobile", Provider: "direct", Method: authn.MethodMobileID,
		Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
	}
	broker := healthLoginBrokerWith(tara.StateNotConnected,
		[]authn.Offer{qrToolOffer, pushToolOffer, nonStoredClassic, nonStoredMobile}, standardOwnerActor())
	live := &fakeLoginIssuer{}
	_, srv := newRouterHTTPServer(t, s, broker, []service.Provider{testProvider{}}, live, true)

	eligibleToken, _ := loginTokenWithGrants(t, s, "laptop", true,
		[]store.Grant{ownerGrant(testProviderName)})
	plainToken, _ := loginTokenWithGrants(t, s, "plain", false,
		[]store.Grant{ownerGrant(testProviderName)})
	eligible := connectMCP(t, srv, eligibleToken)
	plain := connectMCP(t, srv, plainToken)

	for round := 0; round < 2; round++ {
		if got := listedToolNames(t, eligible); !slices.Equal(got, loginToolNames) {
			t.Errorf("round %d: eligible token tools = %v, want %v", round, got, loginToolNames)
		}
		if got := listedToolNames(t, plain); !slices.Equal(got, baseToolNames) {
			t.Errorf("round %d: plain token tools = %v, want %v", round, got, baseToolNames)
		}
	}

	res, err := eligible.CallTool(context.Background(), &mcp.CallToolParams{Name: toolListServices})
	if err != nil {
		t.Fatalf("list_services through the eligible token: %v", err)
	}
	if res.IsError {
		t.Fatal("list_services answered an error for the eligible token")
	}
	var listed struct {
		Services []struct {
			Name   string `json:"name"`
			Offers []struct {
				Binding    string `json:"binding"`
				Provider   string `json:"provider"`
				Method     string `json:"method"`
				Input      string `json:"input"`
				Surface    string `json:"surface"`
				StoredPush bool   `json:"stored_push"`
			} `json:"offers"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &listed); err != nil {
		t.Fatalf("list_services answer is not JSON: %v", err)
	}
	if len(listed.Services) != 1 || listed.Services[0].Name != testProviderName {
		t.Fatalf("list_services returned %d services, want only %s", len(listed.Services), testProviderName)
	}
	offers := listed.Services[0].Offers
	if len(offers) != 2 {
		t.Fatalf("list_services returned %d offers, want the 2 eligible offers", len(offers))
	}
	if offers[0].Binding != "govsso" || offers[0].Provider != "govsso" ||
		offers[0].Method != string(authn.MethodSmartIDQR) || offers[0].Input != string(authn.InputNone) ||
		offers[0].Surface != string(authn.SurfaceQRLink) || offers[0].StoredPush {
		t.Error("the first advertised offer does not match the QR offer")
	}
	if offers[1].Binding != "smit" || offers[1].Provider != "direct" ||
		offers[1].Method != string(authn.MethodSmartIDCode) || offers[1].Input != string(authn.InputPersonalCode) ||
		offers[1].Surface != string(authn.SurfaceCompare) || !offers[1].StoredPush {
		t.Error("the second advertised offer does not match the stored-push offer")
	}

	plainRes, err := plain.CallTool(context.Background(), &mcp.CallToolParams{Name: toolListServices})
	if err != nil {
		t.Fatalf("list_services through the plain token: %v", err)
	}
	if plainRes.IsError {
		t.Fatal("list_services answered an error for the plain token")
	}
	var plainListed map[string][]map[string]any
	if err := json.Unmarshal([]byte(resultText(t, plainRes)), &plainListed); err != nil {
		t.Fatalf("plain list_services answer is not JSON: %v", err)
	}
	plainServices := plainListed["services"]
	if len(plainServices) != 1 {
		t.Fatalf("plain list_services returned %d services, want 1", len(plainServices))
	}
	if _, ok := plainServices[0]["offers"]; ok {
		t.Error("an ineligible token received login offers")
	}
}

// TestLoginToolHiddenWithoutPermission covers the three ways the login pair
// stays hidden: no MayLogin flag, no Live issuer, and a stale cached request
// whose token lost its permission. Invoking the handlers directly is still
// refused and audited.
func TestLoginToolHiddenWithoutPermission(t *testing.T) {
	t.Run("token without may-login sees three tools", func(t *testing.T) {
		s := openTestStore(t)
		seedRuleLogin(t, s)
		broker := healthLoginBrokerWith(tara.StateNotConnected,
			[]authn.Offer{qrToolOffer}, standardOwnerActor())
		live := &fakeLoginIssuer{}
		_, srv := newRouterHTTPServer(t, s, broker, []service.Provider{testProvider{}}, live, true)
		token, _ := loginTokenWithGrants(t, s, "plain", false,
			[]store.Grant{ownerGrant(testProviderName)})
		sess := connectMCP(t, srv, token)
		if got := listedToolNames(t, sess); !slices.Equal(got, baseToolNames) {
			t.Errorf("tools = %v, want only %v", got, baseToolNames)
		}
		for _, name := range []string{toolLogin, toolLoginStatus} {
			if _, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name: name, Arguments: map[string]any{"service": testProviderName},
			}); err == nil {
				t.Errorf("%s was callable by a token without MayLogin", name)
			}
		}
		if got := len(brokerCallsWith(broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
		byTool := map[string]int{}
		for _, row := range loginAuditRows(t, s) {
			if row.Kind == "denied" && row.Outcome == "denied" {
				byTool[row.Tool]++
			}
		}
		if byTool[toolLogin] != 1 || byTool[toolLoginStatus] != 1 {
			t.Errorf("hidden login tool denials = login %d, login_status %d, want 1 each",
				byTool[toolLogin], byTool[toolLoginStatus])
		}
	})

	t.Run("missing Live hides both tools and refuses handlers", func(t *testing.T) {
		s := openTestStore(t)
		seedRuleLogin(t, s)
		broker := healthLoginBrokerWith(tara.StateNotConnected,
			[]authn.Offer{qrToolOffer}, standardOwnerActor())
		r, srv := newRouterHTTPServer(t, s, broker, []service.Provider{testProvider{}}, nil, false)
		token, _ := loginTokenWithGrants(t, s, "laptop", true,
			[]store.Grant{ownerGrant(testProviderName)})
		sess := connectMCP(t, srv, token)
		if got := listedToolNames(t, sess); !slices.Equal(got, baseToolNames) {
			t.Errorf("tools without Live = %v, want only %v", got, baseToolNames)
		}
		listRes, lerr := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: toolListServices})
		if lerr != nil {
			t.Fatalf("list_services through the missing-Live fixture: %v", lerr)
		}
		var noLiveListed map[string][]map[string]any
		if err := json.Unmarshal([]byte(resultText(t, listRes)), &noLiveListed); err != nil {
			t.Fatalf("list_services answer is not JSON: %v", err)
		}
		if services := noLiveListed["services"]; len(services) == 1 {
			if _, ok := services[0]["offers"]; ok {
				t.Error("login offers were advertised without a Live issuer")
			}
		}
		a := loginAgent(t, r, token)
		ctx := context.WithValue(context.Background(), agentKey{}, a)
		res, err := r.handleLogin(ctx, callRequest(toolLogin, `{"service":"health"}`))
		if err != nil || res == nil {
			t.Fatal("the login handler did not answer over a missing Live issuer")
		}
		requireLoginErrorText(t, res, "denied: login is not available")

		broker.SetStatus(tara.Status{
			Service: testProviderName, Title: "Terviseportaal",
			State: tara.StateConnected, Principal: standardOwnerActor(),
			Offers: []authn.Offer{qrToolOffer},
		})
		res, err = r.handleLogin(ctx, callRequest(toolLogin, `{"service":"health"}`))
		if err != nil || res == nil {
			t.Fatal("the connected login handler did not answer over a missing Live issuer")
		}
		requireLoginErrorText(t, res, "denied: login is not available")

		status := callLoginStatus(t, r, a, `{"service":"health"}`)
		requireLoginErrorText(t, status, "denied: login is not available")
		for _, name := range []string{toolLogin, toolLoginStatus} {
			if _, herr := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name: name, Arguments: map[string]any{"service": testProviderName},
			}); herr == nil {
				t.Errorf("%s was callable without Live over the transport", name)
			}
		}

		if got := len(brokerCallsWith(broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		rows := loginAuditRows(t, s)
		byTool := map[string]int{}
		denied := 0
		for _, row := range rows {
			if row.Kind == "denied" && row.Outcome == "denied" {
				denied++
				byTool[row.Tool]++
			}
		}
		if denied != 5 {
			t.Errorf("denied audit rows = %d, want 5 for the three handler and two hidden transport refusals", denied)
		}
		if byTool[toolLogin] != 3 || byTool[toolLoginStatus] != 2 {
			t.Errorf("denied rows by tool = login %d, login_status %d, want 3 and 2",
				byTool[toolLogin], byTool[toolLoginStatus])
		}
	})

	t.Run("cached agent loses permission before the handler", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		a := loginAgent(t, env.r, env.token)
		if err := env.s.ReplaceAccess(env.tok.ID, store.Access{
			Grants: []store.Grant{ownerGrant(testProviderName)}, MayLogin: false,
		}, env.clock.Now().Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, status, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})
}
