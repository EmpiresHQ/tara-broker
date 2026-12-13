package health

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeProber answers canned bodies by URL substring and records headers.
type fakeProber struct {
	responses map[string]resp // key: URL substring
	seen      []string
	headers   []map[string]string

	lastMethod string
	lastHdr    map[string]string
	lastBody   []byte
	putBodies  [][]byte
}

func (f *fakeProber) Do(ctx context.Context, method, raw string, hdr map[string]string, body []byte) (int, []byte, string, error) {
	f.lastMethod, f.lastHdr, f.lastBody = method, hdr, body
	if method == "PUT" {
		f.putBodies = append(f.putBodies, body)
	}
	return f.ProbeH(ctx, raw, hdr)
}

type resp struct {
	status int
	body   string
}

func (f *fakeProber) ProbeH(ctx context.Context, raw string, hdr map[string]string) (int, []byte, string, error) {
	f.seen = append(f.seen, raw)
	f.headers = append(f.headers, hdr)
	for k, v := range f.responses {
		if strings.Contains(raw, k) {
			return v.status, []byte(v.body), raw, nil
		}
	}
	return 200, []byte("{}"), raw, nil
}

func newFake() *fakeProber {
	return &fakeProber{responses: map[string]resp{
		"/sso/token-info":        {200, `{"expiresAt":1797164035,"amr":"smartid"}`},
		"/api/auth/current-user": {200, `{"idCode":"38408043721"}`},
		"/api/prescriptions":     {200, `[]`},
		"/api/appointments":      {200, `{"result":[]}`},
	}}
}

func TestTokenInfoParsesUnixExpiry(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	ti, err := c.TokenInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := ti.ExpiresAt.UTC().Format("15:04"); got != "12:13" {
		t.Errorf("expiry = %s, want 12:13 UTC", got)
	}
	if ti.AMR != "smartid" {
		t.Errorf("amr = %q", ti.AMR)
	}
}

func TestRefreshHitsRefreshThenTokenInfo(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.seen) != 2 || !strings.HasSuffix(f.seen[0], "/sso/refresh") || !strings.HasSuffix(f.seen[1], "/sso/token-info") {
		t.Errorf("unexpected call order: %v", f.seen)
	}
}

func TestEveryAPICallCarriesPersonalCode(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	if _, err := c.Appointments(context.Background()); err != nil {
		t.Fatal(err)
	}
	var apiHeaders map[string]string
	for i, u := range f.seen {
		if strings.Contains(u, "/api/appointments") {
			apiHeaders = f.headers[i]
		}
	}
	if apiHeaders == nil {
		t.Fatalf("appointments not called: %v", f.seen)
	}
	if got := apiHeaders["x-upp-personal-code"]; got != "38408043721" {
		t.Errorf("x-upp-personal-code = %q, want the isikukood", got)
	}
}

func TestExpiredSessionIsAnAPIErrorWithHint(t *testing.T) {
	f := &fakeProber{responses: map[string]resp{
		"/api/auth/current-user": {403, ""},
	}}
	c := &Client{Base: "https://x", Do: f}
	_, err := c.CurrentUser(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("error is %T, want *APIError", err)
	}
	if apiErr.Status != 403 {
		t.Errorf("status = %d", apiErr.Status)
	}
	if !strings.Contains(err.Error(), "session expired") {
		t.Errorf("no hint in %q", err.Error())
	}
}

func TestPrescriptionsUsesVendorMediaType(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	from := time.Date(2025, 12, 13, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	if _, err := c.Prescriptions(context.Background(), from, to); err != nil {
		t.Fatal(err)
	}
	want := "/api/prescriptions?endDate=2026-12-13&requestTypes=SOLD%2CWRITTEN&startDate=2025-12-13"
	var last map[string]string
	for i, u := range f.seen {
		if strings.HasSuffix(u, want) {
			last = f.headers[i]
		}
	}
	if last == nil {
		t.Fatalf("prescriptions called with %v, want suffix %s", f.seen, want)
	}
	if last["Accept"] != PrescriptionAccept {
		t.Errorf("Accept = %q, want %q", last["Accept"], PrescriptionAccept)
	}
}

func TestSwitchSendsTheRepresentativeObject(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	if err := c.Switch(context.Background(), "62108250154"); err != nil {
		t.Fatal(err)
	}
	if f.lastMethod != "PUT" {
		t.Errorf("method = %s, want PUT", f.lastMethod)
	}
	if got := f.lastHdr["Content-Type"]; got != currentUserPut {
		t.Errorf("Content-Type = %q", got)
	}
	var body struct {
		ID struct{ Root, Extension string } `json:"id"`
	}
	if err := json.Unmarshal(f.lastBody, &body); err != nil {
		t.Fatalf("body %q: %v", f.lastBody, err)
	}
	if body.ID.Root != RepresentativeRoot || body.ID.Extension != "62108250154" {
		t.Errorf("body = %s", f.lastBody)
	}
	// Switching invalidates the cached personal code.
	if c.personCode != "" {
		t.Errorf("personCode still %q after switch", c.personCode)
	}
}

func TestAsSwitchesForTheCallAndRestores(t *testing.T) {
	f := newFake()
	c := &Client{Base: "https://x", Do: f}
	ran := false
	if err := c.As(context.Background(), "62108250154", func() error { ran = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("fn did not run")
	}
	if len(f.putBodies) != 2 {
		t.Fatalf("PUTs = %d, want 2 (switch + restore)", len(f.putBodies))
	}
	for i, want := range []string{"62108250154", "38408043721"} {
		var body struct {
			ID struct{ Extension string } `json:"id"`
		}
		if err := json.Unmarshal(f.putBodies[i], &body); err != nil {
			t.Fatalf("PUT %d: %v", i, err)
		}
		if body.ID.Extension != want {
			t.Errorf("PUT %d extension = %s, want %s", i, body.ID.Extension, want)
		}
	}
}

func TestSwitchRejectsANonRepresentedAdult(t *testing.T) {
	f := &fakeProber{responses: map[string]resp{
		"/api/auth/current-user": {404, `{"code":"","params":{}}`},
	}}
	c := &Client{Base: "https://x", Do: f}
	err := c.Switch(context.Background(), "47702220250")
	if !errors.Is(err, ErrNotRepresentable) {
		t.Fatalf("err = %v, want ErrNotRepresentable", err)
	}
}

func TestEmptyBodyIsNullJSON(t *testing.T) {
	f := &fakeProber{responses: map[string]resp{
		"/api/auth/current-user":       {200, `{"idCode":"38408043721"}`},
		"/api/benefits/dental-benefit": {204, ""},
	}}
	c := &Client{Base: "https://x", Do: f}
	raw, err := c.DentalBenefit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "null" {
		t.Errorf("body = %q, want null", raw)
	}
}
