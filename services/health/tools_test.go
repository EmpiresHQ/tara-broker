package health

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math/rand"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// listResultLinear is the old linear-scan implementation of listResult, kept
// here so that TestListResultMatchesLinearScan can compare the two byte for
// byte.
func listResultLinear(items []any, offset, max int) (map[string]any, error) {
	total := len(items)
	if offset < 0 || offset > total {
		return nil, errOffsetOutOfRange()
	}
	if offset == total {
		return listEnvelope(nil, total, offset), nil
	}

	var window map[string]any
	fitted := 0
	for end := offset; end < total; end++ {
		candidate := listEnvelope(items[offset:end], total, offset)
		size, err := jsonSize(candidate)
		if err != nil {
			return nil, err
		}
		if size > max {
			break
		}
		window, fitted = candidate, end-offset
	}

	rest := listEnvelope(items[offset:], total, offset)
	size, err := jsonSize(rest)
	if err != nil {
		return nil, err
	}
	if size <= max {
		return rest, nil
	}
	if fitted == 0 {
		return nil, tara.Errf(tara.CodeUpstream, "item too large")
	}
	return window, nil
}

// TestListResultMatchesLinearScan checks a deterministic pseudo-random table
// of lists that the binary-search paging gives byte-identical answers to the
// old linear scan.
func TestListResultMatchesLinearScan(t *testing.T) {
	rng := rand.New(rand.NewSource(0x48463331))
	for c := 0; c < 600; c++ {
		count := rng.Intn(9)
		items := make([]any, count)
		for i := range items {
			switch rng.Intn(3) {
			case 0:
				items[i] = map[string]any{
					"id":   i,
					"text": strings.Repeat("x", rng.Intn(120)),
				}
			case 1:
				items[i] = []any{i, strings.Repeat("y", rng.Intn(300))}
			default:
				items[i] = map[string]any{
					"n":       rng.Intn(100000),
					"payload": strings.Repeat("z", rng.Intn(40)),
				}
			}
		}

		total := len(items)
		var offset int
		switch rng.Intn(10) {
		case 0:
			offset = -1
		case 1:
			offset = total + 1 + rng.Intn(3)
		case 2:
			offset = total
		default:
			if total == 0 {
				offset = 0
			} else {
				offset = rng.Intn(total + 1)
			}
		}

		fullSize := 0
		if full, err := listResultLinear(items, offset, 1<<30); err == nil {
			if encoded, err := json.Marshal(full); err == nil {
				fullSize = len(encoded)
			}
		}
		var max int
		switch rng.Intn(6) {
		case 0:
			max = 1 + rng.Intn(40)
		case 1:
			max = fullSize
		case 2:
			max = fullSize - 1
		case 3:
			max = fullSize + 1
		case 4:
			max = 1 + rng.Intn(600)
		default:
			max = 1 + rng.Intn(400)
		}
		if max < 0 {
			max = 0
		}

		got, gotErr := listResult(items, offset, max)
		want, wantErr := listResultLinear(items, offset, max)
		if (gotErr == nil) != (wantErr == nil) {
			t.Errorf("case %d (items=%d, offset=%d, max=%d): error presence differs: gotErr=%t, wantErr=%t",
				c, total, offset, max, gotErr != nil, wantErr != nil)
			continue
		}
		if gotErr != nil {
			if gotErr.Error() != wantErr.Error() {
				t.Errorf("case %d (items=%d, offset=%d, max=%d): error = %q, want %q",
					c, total, offset, max, gotErr.Error(), wantErr.Error())
			}
			if got != nil || want != nil {
				t.Errorf("case %d (items=%d, offset=%d, max=%d): returned envelope together with an error",
					c, total, offset, max)
			}
			continue
		}
		gotJSON, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("case %d: cannot encode listResult output", c)
		}
		wantJSON, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("case %d: cannot encode linear-scan output", c)
		}
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Errorf("case %d (items=%d, offset=%d, max=%d): output differs from linear scan (got %d bytes, want %d bytes)",
				c, total, offset, max, len(gotJSON), len(wantJSON))
		}
	}
}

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
		Policies:   map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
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
	p.SetData("/api/settings/practitioner", integrationPrincipalID, taratest.Testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationPrincipalID, taratest.Testdata(t, "contact-details.json"))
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
	p.SetData("/api/settings/practitioner", integrationChildID, taratest.Testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationChildID, taratest.Testdata(t, "contact-details.json"))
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
	want, ok := taratest.DecodeJSON(t, taratest.Testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["ehic"] = taratest.DecodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, result)), want) {
		t.Errorf("profile as a child does not match the expected projection with ehic refused")
	}
	if strings.Contains(taratest.JSONText(t, result), "TOPSECRET") {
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
	p.SetData("/api/settings/contact-details", integrationPrincipalID, taratest.Testdata(t, "contact-details.json"))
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
	want, ok := taratest.DecodeJSON(t, taratest.Testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["practitioner"] = taratest.DecodeJSON(t, `{"error":"resource_denied"}`)
	want["ehic"] = taratest.DecodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, result)), want) {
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
	p.SetData("/api/settings/practitioner", integrationChildID, taratest.Testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationChildID, taratest.Testdata(t, "contact-details.json"))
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
	want, ok := taratest.DecodeJSON(t, taratest.Testdata(t, "expected/profile.json")).(map[string]any)
	if !ok {
		t.Fatalf("the expected profile fixture is not an object")
	}
	want["ehic"] = taratest.DecodeJSON(t, `{"error":"resource_denied"}`)
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, result)), want) {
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

// TestToolRefusalPerPart checks that only the practitioner part reports a
// confirmed refusal, that a denied sibling reports none, and that the whole
// tool's final result is never used to classify a refusal.
func TestToolRefusalPerPart(t *testing.T) {
	t.Run("profile practitioner denied", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("practitioner", http.StatusNotFound, "TOPSECRET")
		fc.On("contact-details", http.StatusOK, contactDetailsBody)
		fc.On("ehic", http.StatusOK, ehicBody)
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Client = rec
		got, err := callTool(t, op, "profile", "")
		if err != nil {
			t.Fatalf("profile with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := got.(map[string]any)
		if !ok {
			t.Fatal("profile did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("profile practitioner is not the resource_denied placeholder")
		}
		if rec.refusals != 0 {
			t.Errorf("profile reported %d refusal(s), want 0 for a raw 404", rec.refusals)
		}
		if len(rec.reports) != 0 {
			t.Errorf("profile with a denied practitioner reported %d care observation(s), want 0", len(rec.reports))
		}
	})

	t.Run("profile sibling denied", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("practitioner", http.StatusOK, taratest.Testdata(t, "practitioner.json"))
		fc.On("contact-details", http.StatusOK, contactDetailsBody)
		fc.On("ehic", http.StatusNotFound, "TOPSECRET")
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Client = rec
		got, err := callTool(t, op, "profile", "")
		if err != nil {
			t.Fatalf("profile with a denied sibling returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := got.(map[string]any)
		if !ok {
			t.Fatal("profile did not return an object")
		}
		if !reflect.DeepEqual(output["ehic"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("profile ehic is not the resource_denied placeholder")
		}
		if rec.refusals != 0 {
			t.Errorf("a denied sibling reported %d refusal(s), want 0", rec.refusals)
		}
		if len(rec.reports) != 1 {
			t.Errorf("profile with a denied sibling reported %d care observation(s), want 1", len(rec.reports))
		}
	})

	t.Run("overview practitioner denied", func(t *testing.T) {
		fc := newToolClient(t)
		overviewOKBodies(fc)
		fc.On("practitioner", http.StatusNotFound, "TOPSECRET")
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
		op.Client = rec
		got, err := callTool(t, op, "overview", "")
		if err != nil {
			t.Fatalf("overview with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := got.(map[string]any)
		if !ok {
			t.Fatal("overview did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("overview practitioner is not the resource_denied placeholder")
		}
		if rec.refusals != 0 {
			t.Errorf("overview reported %d refusal(s), want 0 for a raw 404", rec.refusals)
		}
		if len(rec.reports) != 0 {
			t.Errorf("overview with a denied practitioner reported %d care observation(s), want 0", len(rec.reports))
		}
	})

	t.Run("overview sibling denied", func(t *testing.T) {
		fc := newToolClient(t)
		overviewOKBodies(fc)
		fc.On("dental-benefit", http.StatusNotFound, "TOPSECRET")
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
		op.Client = rec
		got, err := callTool(t, op, "overview", "")
		if err != nil {
			t.Fatalf("overview with a denied sibling returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := got.(map[string]any)
		if !ok {
			t.Fatal("overview did not return an object")
		}
		if !reflect.DeepEqual(output["dental-benefit"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("overview dental-benefit is not the resource_denied placeholder")
		}
		if rec.refusals != 0 {
			t.Errorf("a denied sibling reported %d refusal(s), want 0", rec.refusals)
		}
		if len(rec.reports) != 1 {
			t.Errorf("overview with a denied sibling reported %d care observation(s), want 1", len(rec.reports))
		}
	})
}
