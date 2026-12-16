package health

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// requestCount returns how many requests with this method and path the fake
// portal received.
func requestCount(p *fakeportal.Portal, method, path string) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			count++
		}
	}
	return count
}

// capturedRecord is one log line kept by logCapture.
type capturedRecord struct {
	Message string
	Attrs   map[string]slog.Value
}

// logCapture is a slog.Handler that keeps what the core logged, without any
// portal answer of its own.
type logCapture struct {
	mu      sync.Mutex
	records []capturedRecord
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	rec := capturedRecord{Message: r.Message, Attrs: make(map[string]slog.Value)}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs[a.Key] = a.Value
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, rec)
	c.mu.Unlock()
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) messages(msg string) []capturedRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var found []capturedRecord
	for _, rec := range c.records {
		if rec.Message == msg {
			found = append(found, rec)
		}
	}
	return found
}

func (c *logCapture) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = nil
}

// newLoggedIntegrationCore is newIntegrationCore with the core logging into
// logger. It duplicates the small setup so that integration_test.go stays
// untouched.
func newLoggedIntegrationCore(t *testing.T, logger *slog.Logger) (*tara.Core, *fakeportal.Portal, *Service) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(integrationPrincipalID, integrationPrincipalName)
	p.AddPerson(integrationChildID, integrationChildName)
	p.AddChild(integrationPrincipalID, integrationChildID)
	p.SetTTL(integrationTTL)

	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(Options{Origin: p.URL})
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      p.Clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("tara.New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(integrationService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	return c, p, svc
}

// TestRefusalDeadSessionNotConnected checks that a 401 part whose liveness
// check confirms the session dead fails the whole tool as not_connected.
func TestRefusalDeadSessionNotConnected(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	p.SetData("/api/settings/practitioner", integrationPrincipalID, testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationPrincipalID, testdata(t, "contact-details.json"))
	p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card",
		http.StatusUnauthorized, "TOPSECRET")
	p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusUnauthorized, "")
	p.ResetRequests()

	profile := integrationTool(t, svc, "profile")
	result, _, err := c.Run(context.Background(), integrationService, "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return profile.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if tara.CodeOf(err) != tara.CodeNotConnected {
		t.Fatalf("profile on a dead session gave code %q, want %q",
			tara.CodeOf(err), tara.CodeNotConnected)
	}
	if err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("profile on a dead session did not give the expired-session error")
	}
	if result != nil {
		t.Fatalf("profile on a dead session returned a result")
	}
	if got := requestCount(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Errorf("the core checked the session %d time(s), want once", got)
	}
	if got := integrationStatus(t, c).State; got != tara.StateNotConnected {
		t.Errorf("after the dead refusal the service is in state %q, want %q",
			got, tara.StateNotConnected)
	}
}

// TestRefusalLiveSessionPartDenied checks that profile as a represented child
// returns the practitioner and the contact details and marks only the refused
// ehic part.
func TestRefusalLiveSessionPartDenied(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	p.SetData("/api/settings/practitioner", integrationChildID, testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationChildID, testdata(t, "contact-details.json"))
	p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card",
		http.StatusForbidden, "TOPSECRET")
	p.ResetRequests()

	profile := integrationTool(t, svc, "profile")
	result, subject, err := c.Run(context.Background(), integrationService, integrationChildID,
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return profile.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("profile as a child returned an error (code %q)", tara.CodeOf(err))
	}
	if subject.ID != integrationChildID {
		t.Fatalf("profile reported a subject that is not the child")
	}
	if result == nil {
		t.Fatalf("profile as a child returned no result")
	}
	want, ok := decodeJSON(t, testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["ehic"] = decodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, result)), want) {
		t.Errorf("profile as a child does not match the expected projection with ehic refused")
	}
	if strings.Contains(jsonText(t, result), "TOPSECRET") {
		t.Errorf("profile result repeats the portal body")
	}
	if got := requestCount(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Errorf("the core checked the session %d time(s), want once", got)
	}
}

// TestRefusalCheckedOnce checks that two refused parts of one operation share
// one liveness check and both keep their placeholders.
func TestRefusalCheckedOnce(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	p.SetData("/api/settings/contact-details", integrationPrincipalID, testdata(t, "contact-details.json"))
	p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
	p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card",
		http.StatusForbidden, "TOPSECRET")
	p.ResetRequests()

	profile := integrationTool(t, svc, "profile")
	result, _, err := c.Run(context.Background(), integrationService, "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return profile.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("profile with two refused parts returned an error (code %q)", tara.CodeOf(err))
	}
	if result == nil {
		t.Fatalf("profile with two refused parts returned no result")
	}
	want, ok := decodeJSON(t, testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["practitioner"] = decodeJSON(t, `{"error":"resource_denied"}`)
	want["ehic"] = decodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, result)), want) {
		t.Errorf("profile with two refused parts does not match the expected projection")
	}
	if got := requestCount(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Errorf("two refused parts made %d liveness check(s), want one", got)
	}
}

// TestRefusalLogsToleratedPart checks that a successful partial result logs the
// refused part with its service, code, endpoint and status.
func TestRefusalLogsToleratedPart(t *testing.T) {
	sink := &logCapture{}
	c, p, svc := newLoggedIntegrationCore(t, slog.New(sink))
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	p.SetData("/api/settings/practitioner", integrationChildID, testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationChildID, testdata(t, "contact-details.json"))
	p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card",
		http.StatusForbidden, "TOPSECRET")
	p.ResetRequests()
	sink.reset()

	profile := integrationTool(t, svc, "profile")
	result, _, err := c.Run(context.Background(), integrationService, integrationChildID,
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return profile.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("profile as a child returned an error (code %q)", tara.CodeOf(err))
	}
	want, ok := decodeJSON(t, testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["ehic"] = decodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, result)), want) {
		t.Errorf("profile as a child does not match the expected projection with ehic refused")
	}

	records := sink.messages("operation failed")
	if len(records) != 1 {
		t.Fatalf("the core logged %d refusal line(s) for the tolerated part, want one", len(records))
	}
	rec := records[0]
	value, ok := rec.Attrs["service"]
	if !ok || value.Kind() != slog.KindString || value.String() != integrationService {
		t.Errorf("the refusal log service is not %q", integrationService)
	}
	value, ok = rec.Attrs["code"]
	if !ok || value.Kind() != slog.KindString || value.String() != string(tara.CodeResourceDenied) {
		t.Errorf("the refusal log code is not %q", tara.CodeResourceDenied)
	}
	value, ok = rec.Attrs["endpoint"]
	if !ok || value.Kind() != slog.KindString || value.String() != "ehic" {
		t.Errorf("the refusal log endpoint is not %q", "ehic")
	}
	status, ok := rec.Attrs["status"]
	if !ok || status.Kind() != slog.KindInt64 || status.Int64() != http.StatusForbidden {
		t.Errorf("the refusal log status is not %d", http.StatusForbidden)
	}
	if len(rec.Attrs) != 4 {
		t.Errorf("the refusal log line has %d attribute(s), want 4", len(rec.Attrs))
	}
}
