package perearst24

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
)

func fakeDo(t *testing.T, c *http.Client, method, target string, body []byte) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, r)
	if err != nil {
		t.Fatalf("building %s request: %v", method, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", fakePortalOrigin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s request failed before a response", method)
	}
	return resp
}

func fakeReadBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal("reading the response body failed")
	}
	return b
}

func fakeMint(t *testing.T, f *fakePortal, c *http.Client) string {
	t.Helper()
	resp := fakeDo(t, c, http.MethodPost, f.Origin()+"/api/dokobit-session", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("mint status = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	var out struct {
		SessionToken string `json:"sessionToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal("mint response is not JSON")
	}
	if out.SessionToken == "" {
		t.Fatal("mint returned an empty session token")
	}
	return out.SessionToken
}

func fakeFinish(t *testing.T, f *fakePortal, c *http.Client, token string) *http.Response {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"dokobitReturnToken": token,
		"locale":             "et",
	})
	if err != nil {
		t.Fatal("building the finish body failed")
	}
	return fakeDo(t, c, http.MethodPost, f.Origin()+"/api/login/dokobit", body)
}

func cookieByName(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func fakeLoggedInUser(body []byte) (json.RawMessage, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, false
	}
	raw, ok := top["loggedInUser"]
	return raw, ok
}

func fakeAssertAnonymous(t *testing.T, f *fakePortal, c *http.Client) {
	t.Helper()
	resp := fakeDo(t, c, http.MethodGet, f.Origin()+"/api/config", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("anonymous config status = %d, want 200", resp.StatusCode)
	}
	body := fakeReadBody(t, resp)
	raw, ok := fakeLoggedInUser(body)
	if !ok {
		t.Fatal("anonymous config has no loggedInUser key")
	}
	if string(bytes.TrimSpace(raw)) != "null" {
		t.Fatal("anonymous config loggedInUser is not null")
	}
}

type fakeConfigUserBody struct {
	ID           int64  `json:"id"`
	PersonID     int64  `json:"personId"`
	PersonalCode string `json:"personalCode"`
}

type fakeConfigDecoded struct {
	LoggedInUser *fakeConfigUserBody `json:"loggedInUser"`
}

func fakeConfigUser(t *testing.T, resp *http.Response) *fakeConfigUserBody {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("config status = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	var cfg fakeConfigDecoded
	if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
		t.Fatal("config response is not JSON")
	}
	if cfg.LoggedInUser == nil {
		t.Fatal("config has no logged-in user")
	}
	return cfg.LoggedInUser
}

func fakeOwnerClient(t *testing.T, f *fakePortal) *http.Client {
	t.Helper()
	c := f.NewClient()
	sessionToken := fakeMint(t, f, c)
	secret := f.ApproveDokobit(sessionToken, fakeOwnerCode)
	if secret == "" {
		t.Fatal("fake controller returned no opaque token")
	}
	resp := fakeFinish(t, f, c, secret)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("owner finish status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	return c
}

// TestPreauthCookieRequired checks that a mint sets a pre-auth cookie that is
// not a login, that finish on a fresh jar is rejected, and that the successful
// finish rotates the cookies and yields the owner's self config.
func TestPreauthCookieRequired(t *testing.T) {
	f := newFakePortal(t)
	minting := f.NewClient()

	fakeAssertAnonymous(t, f, minting)

	sessionToken := fakeMint(t, f, minting)
	u, err := url.Parse(f.Origin() + "/api/")
	if err != nil {
		t.Fatalf("parsing the fake origin: %v", err)
	}
	preauth := cookieByName(minting.Jar.Cookies(u), "CERTIFIC_SESSION_ID")
	if preauth == nil {
		t.Fatal("mint did not set CERTIFIC_SESSION_ID")
	}
	if preauth.Value != "synthetic-preauth-1" {
		t.Fatal("mint pre-auth cookie value does not match the fixture")
	}

	// The pre-auth cookie alone is still anonymous and cannot read patients.
	preauthOnly := f.NewClient()
	preauthOnly.Jar.SetCookies(u, []*http.Cookie{preauth})
	fakeAssertAnonymous(t, f, preauthOnly)
	resp := fakeDo(t, preauthOnly, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		resp.Body.Close()
		t.Fatalf("patient list on pre-auth cookie alone status = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	secret := f.ApproveDokobit(sessionToken, fakeOwnerCode)
	if secret == "" {
		t.Fatal("fake controller returned no opaque token")
	}
	if secret == sessionToken {
		t.Fatal("fake controller token equals the minted session token")
	}

	// A new jar has no pre-auth cookie, so finish must be refused there.
	fresh := f.NewClient()
	resp = fakeFinish(t, f, fresh, secret)
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("finish on a fresh jar status = %d, want 400", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		resp.Body.Close()
		t.Fatal("rejected finish set cookies")
	}
	resp.Body.Close()
	if got := fresh.Jar.Cookies(u); len(got) != 0 {
		t.Fatal("rejected finish left cookies in the fresh jar")
	}
	fakeAssertAnonymous(t, f, fresh)

	// The minting jar still finishes once and gets rotated cookies.
	resp = fakeFinish(t, f, minting, secret)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("finish on the minting jar status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	jarCookies := minting.Jar.Cookies(u)
	cert := cookieByName(jarCookies, "CERTIFIC_SESSION_ID")
	if cert == nil || cert.Value != "synthetic-session-1" {
		t.Fatal("finish did not rotate CERTIFIC_SESSION_ID to the fixture value")
	}
	if cert.Value == preauth.Value {
		t.Fatal("finish kept the pre-auth cookie value")
	}
	xauth := cookieByName(jarCookies, "x-auth")
	if xauth == nil || xauth.Value != "synthetic-xauth-1" {
		t.Fatal("finish did not set x-auth to the fixture value")
	}

	resp = fakeDo(t, minting, http.MethodGet, f.Origin()+"/api/config", nil)
	user := fakeConfigUser(t, resp)
	if user.PersonalCode != fakeOwnerCode {
		t.Fatal("self config personalCode does not match the approved code")
	}
	if user.PersonID != fakeOwnerPersonID {
		t.Fatal("self config personId does not match the fixture owner")
	}
	if user.ID != fakeOwnerID {
		t.Fatal("self config id does not match the fixture owner")
	}
	if user.ID == user.PersonID {
		t.Fatal("self config id and personId must stay distinct")
	}

	resp = fakeDo(t, minting, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("patient list after login status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	// Mint accepts only an empty body or {}.
	strict := f.NewClient()
	resp = fakeDo(t, strict, http.MethodPost, f.Origin()+"/api/dokobit-session", []byte(`{"extra":true}`))
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("mint with a non-empty body status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	if len(strict.Jar.Cookies(u)) != 0 {
		t.Fatal("rejected mint set cookies")
	}
	resp = fakeDo(t, strict, http.MethodPost, f.Origin()+"/api/dokobit-session", []byte(`{}`))
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("mint with {} status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	if c := cookieByName(strict.Jar.Cookies(u), "CERTIFIC_SESSION_ID"); c == nil || c.Value != "synthetic-preauth-2" {
		t.Fatal("empty-object mint did not set the second pre-auth cookie")
	}
}

// TestSwappedReturnRejected checks that a return token from another mint is
// refused on the first jar, that the first token stays usable once, and that a
// replayed token is refused.
func TestSwappedReturnRejected(t *testing.T) {
	f := newFakePortal(t)
	jar1 := f.NewClient()
	jar2 := f.NewClient()

	token1 := fakeMint(t, f, jar1)
	token2 := fakeMint(t, f, jar2)
	if token1 == token2 {
		t.Fatal("two mints returned the same session token")
	}
	secret1 := f.ApproveDokobit(token1, fakeOwnerCode)
	secret2 := f.ApproveDokobit(token2, fakeOtherCode)
	if secret1 == "" || secret2 == "" {
		t.Fatal("fake controller returned no opaque token")
	}
	if secret1 == secret2 {
		t.Fatal("two approvals returned the same return token")
	}

	u, err := url.Parse(f.Origin() + "/api/")
	if err != nil {
		t.Fatalf("parsing the fake origin: %v", err)
	}
	preauth1 := cookieByName(jar1.Jar.Cookies(u), "CERTIFIC_SESSION_ID")
	if preauth1 == nil {
		t.Fatal("first mint set no pre-auth cookie")
	}

	// Token from the second mint on the first jar: refused.
	resp := fakeFinish(t, f, jar1, secret2)
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("swapped return status = %d, want 400", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		resp.Body.Close()
		t.Fatal("swapped return set cookies")
	}
	resp.Body.Close()
	fakeAssertAnonymous(t, f, jar1)

	// The refused swap did not consume the first mint's token.
	resp = fakeFinish(t, f, jar1, secret1)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("correct finish after a swapped attempt status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	// Replay on a jar carrying the original pre-auth cookie: refused.
	replayJar := f.NewClient()
	replayJar.Jar.SetCookies(u, []*http.Cookie{preauth1})
	resp = fakeFinish(t, f, replayJar, secret1)
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("replayed return status = %d, want 400", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		resp.Body.Close()
		t.Fatal("replayed return set cookies")
	}
	resp.Body.Close()
	if got := cookieByName(replayJar.Jar.Cookies(u), "CERTIFIC_SESSION_ID"); got == nil || got.Value != preauth1.Value {
		t.Fatal("replayed return changed the replay jar cookies")
	}

	// Replay on the already finished jar: refused too.
	resp = fakeFinish(t, f, jar1, secret1)
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("second finish on the same jar status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// The session token is not the return token: the measured portal answers 500.
	resp = fakeFinish(t, f, jar2, token2)
	if resp.StatusCode != http.StatusInternalServerError {
		resp.Body.Close()
		t.Fatalf("finish with the session token status = %d, want 500", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		resp.Body.Close()
		t.Fatal("finish with the session token set cookies")
	}
	resp.Body.Close()

	// The second attempt was not disturbed by the swap and replay checks.
	resp = fakeFinish(t, f, jar2, secret2)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("second attempt finish status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	resp = fakeDo(t, jar2, http.MethodGet, f.Origin()+"/api/config", nil)
	user := fakeConfigUser(t, resp)
	if user.PersonalCode != fakeOtherCode {
		t.Fatal("other-person config personalCode does not match the approved code")
	}
	if user.PersonID != fakeOtherPersonID {
		t.Fatal("other-person config personId does not match the fixture")
	}
	if user.ID != fakeOtherID {
		t.Fatal("other-person config id does not match the fixture")
	}
}

// TestFakePatientOnly checks that the fake refuses staff and persons paths,
// refuses another brand host, refuses another patient, and rejects the wrong
// personId query.
func TestFakePatientOnly(t *testing.T) {
	f := newFakePortal(t)
	if got := f.Origin(); got != fakePortalOrigin {
		t.Fatal("default fake origin is not the perearst24 origin")
	}
	if got := newFakePortalAt(t, "https://www.emo24.ee").Origin(); got != "https://www.emo24.ee" {
		t.Fatal("fake origin parameter was not kept")
	}

	owner := fakeOwnerClient(t, f)

	// Staff, persons and other unexpected paths are denied.
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/prm/clinic/patients", http.StatusForbidden},
		{http.MethodPost, "/api/prm/clinic/whatever", http.StatusForbidden},
		{http.MethodGet, "/api/prm/misp/patients", http.StatusForbidden},
		{http.MethodGet, "/api/persons", http.StatusForbidden},
		{http.MethodGet, "/api/prm/patient/unknown", http.StatusNotFound},
		{http.MethodPost, "/api/login/extend", http.StatusNotFound},
	} {
		resp := fakeDo(t, owner, tc.method, f.Origin()+tc.path, nil)
		if resp.StatusCode != tc.want {
			resp.Body.Close()
			t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
		body := fakeReadBody(t, resp)
		if bytes.Contains(body, []byte("eContacts")) || bytes.Contains(body, []byte("loggedInUser")) {
			t.Fatalf("%s %s returned portal data", tc.method, tc.path)
		}
	}

	// A wrong Origin header is refused.
	req, err := http.NewRequest(http.MethodGet, f.Origin()+"/api/config", nil)
	if err != nil {
		t.Fatalf("building origin request: %v", err)
	}
	req.Header.Set("Origin", "https://evil.example")
	resp, err := owner.Do(req)
	if err != nil {
		t.Fatal("origin request failed in the transport")
	}
	if resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("wrong origin status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// A missing Origin header is refused too.
	missingReq, err := http.NewRequest(http.MethodGet, f.Origin()+"/api/config", nil)
	if err != nil {
		t.Fatalf("building missing-origin request: %v", err)
	}
	resp, err = owner.Do(missingReq)
	if err != nil {
		t.Fatal("missing-origin request failed in the transport")
	}
	if resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("missing Origin status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// The destination scheme, hostname and port must match the configured origin.
	for _, target := range []string{
		"http://www.perearst24.ee/api/config",
		"https://www.perearst24.ee:8443/api/config",
	} {
		badReq, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatalf("building destination-origin request: %v", err)
		}
		badReq.Header.Set("Accept", "application/json")
		badReq.Header.Set("Content-Type", "application/json")
		badReq.Header.Set("Origin", fakePortalOrigin)
		resp, err := owner.Do(badReq)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("destination %s got a response, want a transport refusal", target)
		}
	}

	// Another brand host is refused by the transport and gets no cookies.
	emo, err := url.Parse("https://www.emo24.ee/api/config")
	if err != nil {
		t.Fatalf("parsing the other brand URL: %v", err)
	}
	brandReq, err := http.NewRequest(http.MethodGet, emo.String(), nil)
	if err != nil {
		t.Fatalf("building the other brand request: %v", err)
	}
	resp, err = owner.Do(brandReq)
	if err == nil {
		resp.Body.Close()
		t.Fatal("request to another brand host got a response")
	}
	if got := owner.Jar.Cookies(emo); len(got) != 0 {
		t.Fatal("another brand host received cookies")
	}

	// The other patient gets their own config but no patient data.
	other := f.NewClient()
	otherToken := fakeMint(t, f, other)
	otherSecret := f.ApproveDokobit(otherToken, fakeOtherCode)
	if otherSecret == "" {
		t.Fatal("fake controller returned no opaque token")
	}
	resp = fakeFinish(t, f, other, otherSecret)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("other patient finish status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp = fakeDo(t, other, http.MethodGet, f.Origin()+"/api/config", nil)
	user := fakeConfigUser(t, resp)
	if user.PersonalCode != fakeOtherCode {
		t.Fatal("config personalCode does not match the other patient")
	}

	for _, path := range []string{
		"/api/prm/patient/e-contacts",
		"/api/prm/patient/clinics?personId=800002&locale=et",
		"/api/prm/patient/e-contact-types?locale=et",
	} {
		resp := fakeDo(t, other, http.MethodGet, f.Origin()+path, nil)
		if resp.StatusCode != http.StatusForbidden {
			resp.Body.Close()
			t.Fatalf("other-patient %s status = %d, want 403", path, resp.StatusCode)
		}
		body := fakeReadBody(t, resp)
		if len(bytes.TrimSpace(body)) != 0 {
			t.Fatalf("other-patient %s returned a body", path)
		}
	}

	// The owner may not query clinics with loggedInUser.id instead of personId.
	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/clinics?personId=900001&locale=et", nil)
	if resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("wrong personId clinics status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestFakePatientBackend asserts the fixture-backed list, paging, timeline,
// clinics and types answers of the local backend.
func TestFakePatientBackend(t *testing.T) {
	f := newFakePortal(t)
	owner := fakeOwnerClient(t, f)

	var page struct {
		EContacts []struct {
			ID int64 `json:"id"`
		} `json:"eContacts"`
	}
	resp := fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts?size=20&page=0", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("contacts status = %d, want 200", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		resp.Body.Close()
		t.Fatal("contacts response is not JSON")
	}
	resp.Body.Close()
	ids := make([]int64, 0, len(page.EContacts))
	for _, c := range page.EContacts {
		ids = append(ids, c.ID)
	}
	if want := []int64{5001, 5002, 5003}; !reflect.DeepEqual(ids, want) {
		t.Fatal("contacts page order or IDs do not match the fixture")
	}

	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts?size=20&page=1", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("empty page status = %d, want 200", resp.StatusCode)
	}
	emptyBody := fakeReadBody(t, resp)
	raw, ok := func() (json.RawMessage, bool) {
		var top map[string]json.RawMessage
		if err := json.Unmarshal(emptyBody, &top); err != nil {
			return nil, false
		}
		v, ok := top["eContacts"]
		return v, ok
	}()
	if !ok || string(bytes.TrimSpace(raw)) != "[]" {
		t.Fatal("empty page eContacts is not an empty array")
	}

	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts?size=1&page=1", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("single-entry page status = %d, want 200", resp.StatusCode)
	}
	var one struct {
		EContacts []struct {
			ID int64 `json:"id"`
		} `json:"eContacts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&one); err != nil {
		resp.Body.Close()
		t.Fatal("single-entry page is not JSON")
	}
	resp.Body.Close()
	if len(one.EContacts) != 1 || one.EContacts[0].ID != 5002 {
		t.Fatal("single-entry page does not contain the second fixture contact")
	}

	// A huge page number must not overflow the offset; it is an empty page.
	for _, page := range []string{"4611686018427387904", "9223372036854775807"} {
		resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts?size=20&page="+page, nil)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("huge page status = %d, want 200", resp.StatusCode)
		}
		hugeBody := fakeReadBody(t, resp)
		var hugeTop map[string]json.RawMessage
		if err := json.Unmarshal(hugeBody, &hugeTop); err != nil {
			t.Fatal("huge page response is not JSON")
		}
		if string(bytes.TrimSpace(hugeTop["eContacts"])) != "[]" {
			t.Fatal("huge page eContacts is not an empty array")
		}
	}

	type timelineAnswer struct {
		EContact struct {
			Status     string  `json:"status"`
			WaitingFor *string `json:"waitingFor"`
		} `json:"eContact"`
		TimelinePoints []json.RawMessage `json:"timelinePoints"`
		LatestAction   struct {
			ID int64 `json:"id"`
		} `json:"latestAction"`
	}
	for _, tc := range []struct {
		id         string
		status     string
		waitingFor string
		waiting    bool
		points     int
		action     int64
	}{
		{id: "5002", status: "SUBMITTED", waitingFor: "PATIENT", waiting: true, points: 2, action: 6004},
		{id: "5001", status: "COMPLETED", waiting: false, points: 0, action: 6002},
		{id: "5003", status: "SUBMITTED", waiting: false, points: 1, action: 6005},
	} {
		resp := fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts/"+tc.id+"/timeline", nil)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("timeline %s status = %d, want 200", tc.id, resp.StatusCode)
		}
		var tl timelineAnswer
		if err := json.NewDecoder(resp.Body).Decode(&tl); err != nil {
			resp.Body.Close()
			t.Fatalf("timeline %s is not JSON", tc.id)
		}
		resp.Body.Close()
		if tl.EContact.Status != tc.status {
			t.Fatalf("timeline %s status mismatch", tc.id)
		}
		if tc.waiting {
			if tl.EContact.WaitingFor == nil || *tl.EContact.WaitingFor != tc.waitingFor {
				t.Fatalf("timeline %s waitingFor mismatch", tc.id)
			}
		} else if tl.EContact.WaitingFor != nil {
			t.Fatalf("timeline %s waitingFor should be null", tc.id)
		}
		if len(tl.TimelinePoints) != tc.points {
			t.Fatalf("timeline %s point count mismatch", tc.id)
		}
		if tl.LatestAction.ID != tc.action {
			t.Fatalf("timeline %s latestAction id mismatch", tc.id)
		}
	}

	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contacts/5999/timeline", nil)
	if resp.StatusCode != http.StatusNotFound {
		resp.Body.Close()
		t.Fatalf("foreign timeline status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/clinics?personId=800002&locale=et", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("clinics status = %d, want 200", resp.StatusCode)
	}
	var clinics struct {
		Clinics []struct {
			ID            int64    `json:"id"`
			Open          bool     `json:"open"`
			Member        bool     `json:"member"`
			EContactTypes []string `json:"eContactTypes"`
		} `json:"clinics"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&clinics); err != nil {
		resp.Body.Close()
		t.Fatal("clinics response is not JSON")
	}
	resp.Body.Close()
	if len(clinics.Clinics) != 2 {
		t.Fatalf("clinics count = %d, want 2", len(clinics.Clinics))
	}
	first := clinics.Clinics[0]
	if first.ID != 7001 || !first.Member || first.Open {
		t.Fatal("first clinic does not match the fixture member/open values")
	}
	if want := []string{"OTHER_PROBLEM", "REQUEST_LABS"}; !reflect.DeepEqual(first.EContactTypes, want) {
		t.Fatal("first clinic types do not match the fixture")
	}
	if clinics.Clinics[1].ID != 7002 || clinics.Clinics[1].Member {
		t.Fatal("second clinic does not match the fixture member values")
	}

	resp = fakeDo(t, owner, http.MethodGet, f.Origin()+"/api/prm/patient/e-contact-types?locale=et", nil)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("contact types status = %d, want 200", resp.StatusCode)
	}
	var types struct {
		Improved []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"eContactTypesImproved"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&types); err != nil {
		resp.Body.Close()
		t.Fatal("contact types response is not JSON")
	}
	resp.Body.Close()
	if len(types.Improved) != 3 || types.Improved[0].ID != "OTHER_PROBLEM" || types.Improved[0].Label != "Synthetic label: other problem" {
		t.Fatal("contact types do not match the fixture")
	}
}

// TestFakeConfigStates checks the synthetic config states used by login
// identity checks and that a disabled or wrong-issuer config blocks minting.
func TestFakeConfigStates(t *testing.T) {
	f := newFakePortal(t)
	c := f.NewClient()

	for _, tc := range []struct {
		state fakeConfigState
		check func(t *testing.T, body []byte)
	}{
		{
			state: fakeConfigAnonymous,
			check: func(t *testing.T, body []byte) {
				raw, ok := fakeLoggedInUser(body)
				if !ok || string(bytes.TrimSpace(raw)) != "null" {
					t.Fatal("anonymous config loggedInUser is not null")
				}
			},
		},
		{
			state: fakeConfigMissingLoggedInUser,
			check: func(t *testing.T, body []byte) {
				if _, ok := fakeLoggedInUser(body); ok {
					t.Fatal("missing-loggedInUser config carries the key")
				}
			},
		},
		{
			state: fakeConfigMissingPersonID,
			check: func(t *testing.T, body []byte) {
				raw, ok := fakeLoggedInUser(body)
				if !ok {
					t.Fatal("missing-personId config has no loggedInUser")
				}
				var user map[string]json.RawMessage
				if err := json.Unmarshal(raw, &user); err != nil {
					t.Fatal("missing-personId loggedInUser is not an object")
				}
				if _, ok := user["personId"]; ok {
					t.Fatal("missing-personId config carries personId")
				}
			},
		},
		{
			state: fakeConfigDokobitDisabled,
			check: func(t *testing.T, body []byte) {
				var cfg struct {
					Features struct {
						Enabled bool `json:"DOKOBIT_LOGIN_ENABLED"`
					} `json:"prmFeatures"`
				}
				if err := json.Unmarshal(body, &cfg); err != nil {
					t.Fatal("disabled config is not JSON")
				}
				if cfg.Features.Enabled {
					t.Fatal("disabled config enables Dokobit login")
				}
			},
		},
		{
			state: fakeConfigWrongDokobitPath,
			check: func(t *testing.T, body []byte) {
				var cfg struct {
					Path string `json:"dokobitApiPath"`
				}
				if err := json.Unmarshal(body, &cfg); err != nil {
					t.Fatal("wrong-issuer config is not JSON")
				}
				if cfg.Path == "https://id.dokobit.com" || cfg.Path == "" {
					t.Fatal("wrong-issuer config does not change dokobitApiPath")
				}
			},
		},
	} {
		f.SetConfigState(tc.state)
		resp := fakeDo(t, c, http.MethodGet, f.Origin()+"/api/config", nil)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("config state %d status = %d, want 200", tc.state, resp.StatusCode)
		}
		body := fakeReadBody(t, resp)
		tc.check(t, body)
	}

	// Disabled features and a wrong issuer refuse a mint.
	for _, state := range []fakeConfigState{fakeConfigDokobitDisabled, fakeConfigWrongDokobitPath} {
		f.SetConfigState(state)
		mintClient := f.NewClient()
		resp := fakeDo(t, mintClient, http.MethodPost, f.Origin()+"/api/dokobit-session", nil)
		if resp.StatusCode != http.StatusForbidden {
			resp.Body.Close()
			t.Fatalf("mint under config state %d status = %d, want 403", state, resp.StatusCode)
		}
		resp.Body.Close()
		if len(resp.Cookies()) != 0 {
			t.Fatalf("refused mint under config state %d set cookies", state)
		}
	}

	f.SetConfigState(fakeConfigAuto)
	fakeAssertAnonymous(t, f, c)
}

// TestFakeWriteOutcomes checks that the local backend records every write with
// its exact body and answers with the fixture outcomes only.
func TestFakeWriteOutcomes(t *testing.T) {
	f := newFakePortal(t)
	owner := fakeOwnerClient(t, f)

	beforeWrites := len(f.Requests())
	writes := []struct {
		path string
		body string
	}{
		{
			path: "/api/prm/patient/e-contacts/5003/info",
			body: `{"infoText":"SYNTHETIC-BODY-MARKER-INFO","infoFileIds":[]}`,
		},
		{
			path: "/api/prm/patient/e-contacts/5001/reopen",
			body: `{"infoText":"SYNTHETIC-BODY-MARKER-REOPEN","infoFileIds":[]}`,
		},
		{
			path: "/api/prm/patient/actions/6004/inquiry/complete",
			body: `{"answer":"SYNTHETIC-BODY-MARKER-ANSWER","answerFileIds":[]}`,
		},
		{
			path: "/api/prm/patient/e-contacts/fallback",
			body: `{"eContactType":"OTHER_PROBLEM","patientPersonId":800002,"clinicId":7001,"text":"SYNTHETIC-BODY-MARKER-NEW","fileIds":[],"aiQuestionnaireId":null,"sickLeaveType":null}`,
		},
	}
	for _, w := range writes {
		resp := fakeDo(t, owner, http.MethodPost, f.Origin()+w.path, []byte(w.body))
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("POST %s status = %d, want 200", w.path, resp.StatusCode)
		}
		body := fakeReadBody(t, resp)
		if string(bytes.TrimSpace(body)) != "{}" {
			t.Fatalf("POST %s accepted body is not {}", w.path)
		}
	}
	reqs := f.Requests()[beforeWrites:]
	if len(reqs) != len(writes) {
		t.Fatalf("recorded %d write requests, want %d", len(reqs), len(writes))
	}
	for i, w := range writes {
		if reqs[i].Method != http.MethodPost || reqs[i].Path != w.path {
			t.Fatalf("recorded request %d has the wrong method or path", i)
		}
		if string(reqs[i].Body) != w.body {
			t.Fatalf("recorded request %d body mismatch", i)
		}
		if reqs[i].Header.Get("Content-Type") != "application/json" {
			t.Fatalf("recorded request %d lost its content type", i)
		}
	}

	f.SetWriteOutcome(fakeWriteRefused)
	resp := fakeDo(t, owner, http.MethodPost, f.Origin()+"/api/prm/patient/e-contacts/5003/info", []byte(writes[0].body))
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("refused outcome status = %d, want 400", resp.StatusCode)
	}
	refusedBody := fakeReadBody(t, resp)
	if !bytes.Contains(refusedBody, []byte("SYNTHETIC-PORTAL-TEXT-MARKER")) {
		t.Fatal("refused outcome body does not match the fixture")
	}

	f.SetWriteOutcome(fakeWriteServerError)
	resp = fakeDo(t, owner, http.MethodPost, f.Origin()+"/api/prm/patient/e-contacts/5003/info", []byte(writes[0].body))
	if resp.StatusCode != http.StatusInternalServerError {
		resp.Body.Close()
		t.Fatalf("server-error outcome status = %d, want 500", resp.StatusCode)
	}
	resp.Body.Close()

	f.SetWriteOutcome(fakeWriteLostReply)
	before := len(f.Requests())
	req, err := http.NewRequest(http.MethodPost, f.Origin()+"/api/prm/patient/e-contacts/5003/info", strings.NewReader(writes[0].body))
	if err != nil {
		t.Fatalf("building lost-reply request: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", fakePortalOrigin)
	resp, err = owner.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("lost-reply outcome returned a response, want a transport error")
	}
	if got := len(f.Requests()); got != before+1 {
		t.Fatalf("lost-reply recorded %d new requests, want 1", got-before)
	}
}

// countingPortalIO records every portal operation a binding attempts and
// answers none, so a refusal can be proven to touch nothing.
type countingPortalIO struct{ calls int }

func (c *countingPortalIO) JSON(context.Context, string, any, any) error {
	c.calls++
	return errors.New("test portal io: no answer")
}

// testPortalCall is one portal operation a binding performed.
type testPortalCall struct {
	Key string
	In  any
	Out any
}

// testPortalIO is the attempt's portal face over the local fake portal and one
// attempt client jar, mirroring the attempt runtime's declared-route JSON call:
// nil input sends no body, nil output is status-only, and a non-2xx answer is
// an error.
type testPortalIO struct {
	t     *testing.T
	f     *fakePortal
	c     *http.Client
	calls []testPortalCall
}

func (p *testPortalIO) JSON(ctx context.Context, key string, in, out any) error {
	if ctx == nil {
		return errors.New("test portal io: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.calls = append(p.calls, testPortalCall{Key: key, In: in, Out: out})
	var method, path string
	switch key {
	case "config":
		method, path = http.MethodGet, "/api/config"
	case "dokobit-mint":
		method, path = http.MethodPost, "/api/dokobit-session"
	case "dokobit-finish", "dokobit-card-finish":
		method, path = http.MethodPost, "/api/login/dokobit"
	default:
		return errors.New("test portal io: unknown route key")
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.f.Origin()+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", p.f.Origin())
	resp, err := p.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("test portal io: unexpected answer status")
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(answer, out)
}

// fakeConfigBodyWith returns one synthetic config body from testdata/config.json
// after applying mutate to its top-level JSON object.
func fakeConfigBodyWith(t *testing.T, name string, mutate func(top map[string]json.RawMessage)) json.RawMessage {
	t.Helper()
	var all map[string]json.RawMessage
	fakeLoadJSON(t, "config.json", &all)
	raw, ok := all[name]
	if !ok {
		t.Fatalf("testdata/config.json has no %s fixture", name)
	}
	var fixture struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Body) == 0 {
		t.Fatalf("testdata/config.json %s fixture is malformed", name)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(fixture.Body, &top); err != nil || top == nil {
		t.Fatalf("testdata/config.json %s body is not an object", name)
	}
	mutate(top)
	out, err := json.Marshal(top)
	if err != nil {
		t.Fatal("could not build the synthetic config body")
	}
	return out
}

// TestDisabledMethodsHidden checks that only the verified headless classic
// Smart-ID stored push is offered, that the unverified embedded widget stays
// unavailable, and that a disabled Dokobit feature prevents the mint.
func TestDisabledMethodsHidden(t *testing.T) {
	f := newFakePortal(t)
	svc := newService(f.Origin())

	t.Run("headless classic offered without browser frame", func(t *testing.T) {
		b := svc.loginBinding()
		if err := authn.ValidateBinding(b, svc.Origin()); err != nil {
			t.Fatalf("the headless binding did not validate without a browser frame: %v", err)
		}
		if b.Key != "dokobit-headless" {
			t.Error("binding key is not the stable dokobit-headless key")
		}
		if b.Provider == nil || b.Provider.ID() != "dokobit" {
			t.Fatal("binding does not carry the dokobit provider")
		}
		if want := []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
			t.Error("binding Allowed does not carry classic Smart-ID and the local ID card")
		}
		offers := b.Provider.Offers()
		if len(offers) != 2 {
			t.Fatalf("headless binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
		}
		offer := offers[0]
		if offer.Method != authn.MethodSmartIDCode || offer.Input != authn.InputPersonalCode ||
			offer.Surface != authn.SurfaceCompare || !offer.StoredPush || offer.LocalCard || len(offer.Choices) != 0 {
			t.Error("offer is not the verified stored headless classic Smart-ID push")
		}
		if offer.Surface == authn.SurfaceWidget || offer.Input == authn.InputWidget {
			t.Error("the unavailable embedded widget is still offered")
		}
		if len(b.ProviderRoutes) != 1 || b.ProviderRoutes[0].Origin != dokobitIssuer {
			t.Error("the headless binding does not declare exactly the Dokobit issuer origin")
		}
	})

	b := svc.loginBinding()
	if err := authn.ValidateBinding(b, svc.Origin()); err != nil {
		t.Errorf("the headless binding did not validate: %v", err)
	}
	if b.Key != "dokobit-headless" {
		t.Error("binding key is not the stable dokobit-headless key")
	}
	if b.Provider == nil {
		t.Fatal("binding has no provider")
	}
	if got := b.Provider.ID(); got != "dokobit" {
		t.Errorf("provider ID = %q, want dokobit", got)
	}
	if want := []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Errorf("binding Allowed has %d method(s), want classic Smart-ID and the local ID card", len(b.Allowed))
	}
	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
	}
	offer := offers[0]
	if offer.Method != authn.MethodSmartIDCode || offer.Input != authn.InputPersonalCode ||
		offer.Surface != authn.SurfaceCompare || !offer.StoredPush || offer.LocalCard || len(offer.Choices) != 0 {
		t.Error("offer is not exactly the stored headless classic Smart-ID push")
	}
	wantRoutes := []authn.Route{
		{Key: "config", Method: http.MethodGet, Path: "/api/config"},
		{Key: "dokobit-mint", Method: http.MethodPost, Path: "/api/dokobit-session"},
		{Key: "dokobit-finish", Method: http.MethodPost, Path: "/api/login/dokobit"},
		{Key: "dokobit-card-finish", Method: http.MethodPost, Path: "/api/login/dokobit", Require200: true},
	}
	if !reflect.DeepEqual(b.Routes, wantRoutes) {
		t.Error("binding routes are not exactly the measured config, mint, finish and card finish routes")
	}
	if b.Prepare == nil {
		t.Fatal("binding has no Prepare")
	}

	// The unverified embedded widget offer is refused before any portal call.
	io := &countingPortalIO{}
	widgetOffer := authn.Offer{
		Binding: b.Key, Provider: b.Provider.ID(), Method: authn.MethodSmartIDCode,
		Input: authn.InputWidget, Surface: authn.SurfaceWidget,
	}
	if _, err := b.Prepare(context.Background(), io, widgetOffer); err == nil {
		t.Error("Prepare accepted the unavailable embedded widget offer")
	}
	if io.calls != 0 {
		t.Errorf("Prepare touched the portal %d time(s) before refusing the widget offer", io.calls)
	}

	// The portal feature DOKOBIT_LOGIN_ENABLED false refuses before the mint.
	f.SetConfigState(fakeConfigDokobitDisabled)
	before := len(f.Requests())
	client := f.NewClient()
	pio := &testPortalIO{t: t, f: f, c: client}
	if _, err := b.Prepare(context.Background(), pio, offer); err == nil {
		t.Fatal("Prepare minted although Dokobit login is disabled")
	}
	reqs := f.Requests()[before:]
	if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/api/config" {
		t.Errorf("disabled feature made %d portal request(s), want only the config check", len(reqs))
	}
	u, err := url.Parse(f.Origin() + "/api/")
	if err != nil {
		t.Fatal("fake origin does not parse")
	}
	if got := client.Jar.Cookies(u); len(got) != 0 {
		t.Error("a disabled-feature config check left cookies in the attempt jar")
	}
}

// TestDifferentBrandNoCookies checks that a portal config naming an impostor
// issuer or any other host is refused before the mint, that the binding only
// declares the measured Dokobit issuer, and that the attempt jar gets no
// cookies from the refusal.
func TestDifferentBrandNoCookies(t *testing.T) {
	f := newFakePortal(t)
	svc := newService(f.Origin())
	b := svc.loginBinding()
	if err := authn.ValidateBinding(b, svc.Origin()); err != nil {
		t.Fatalf("the binding did not validate: %v", err)
	}
	if len(b.ProviderRoutes) != 1 || b.ProviderRoutes[0].Origin != dokobitIssuer {
		t.Error("the binding does not declare exactly the Dokobit issuer origin")
	}
	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
	}
	u, err := url.Parse(f.Origin() + "/api/")
	if err != nil {
		t.Fatal("fake origin does not parse")
	}

	f.SetConfigState(fakeConfigWrongDokobitPath)
	for _, tc := range []struct {
		name   string
		issuer string
	}{
		{"impostor issuer", "https://id.dokobit.example"},
		{"other brand host", "https://www.emo24.ee"},
		{"plain http issuer", "http://id.dokobit.com"},
		{"issuer with a path", "https://id.dokobit.com/auth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fakeConfigBodyWith(t, "wrong_dokobit_path", func(top map[string]json.RawMessage) {
				quoted, err := json.Marshal(tc.issuer)
				if err != nil {
					t.Fatal("could not build the synthetic issuer")
				}
				top["dokobitApiPath"] = quoted
			})
			f.mu.Lock()
			f.configBodies["wrong_dokobit_path"] = body
			f.mu.Unlock()

			before := len(f.Requests())
			client := f.NewClient()
			io := &testPortalIO{t: t, f: f, c: client}
			if _, err := b.Prepare(context.Background(), io, offers[0]); err == nil {
				t.Fatal("Prepare accepted a config naming a different Dokobit issuer")
			}
			reqs := f.Requests()[before:]
			if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/api/config" {
				t.Errorf("a refused issuer made %d portal request(s), want only the config check", len(reqs))
			}
			if got := client.Jar.Cookies(u); len(got) != 0 {
				t.Error("a refused issuer left cookies in the attempt jar")
			}
		})
	}

	// Another brand portal with the correct issuer is refused before any
	// request and gets no cookie, while a local fake origin still works.
	for _, origin := range []string{
		"https://www.emo24.ee",
		"https://earsts.lv",
		"https://eorvosirendelo.hu",
		"https://mojakonsultacja.pl",
		"https://www.perearst24.ee.emo24.ee",
		"https://127.emo24.ee",
	} {
		t.Run("other brand portal "+origin, func(t *testing.T) {
			brand := newFakePortalAt(t, origin)
			brandSvc := newService(brand.Origin())
			brandBinding := brandSvc.loginBinding()
			if err := authn.ValidateBinding(brandBinding, brandSvc.Origin()); err != nil {
				t.Fatalf("the binding did not validate: %v", err)
			}
			offers := brandBinding.Provider.Offers()
			if len(offers) != 2 {
				t.Fatalf("binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
			}
			client := brand.NewClient()
			io := &testPortalIO{t: t, f: brand, c: client}
			if _, err := brandBinding.Prepare(context.Background(), io, offers[0]); err == nil {
				t.Fatal("Prepare minted on another brand portal")
			}
			if got := len(brand.Requests()); got != 0 {
				t.Errorf("a refused brand portal received %d request(s), want none", got)
			}
			bu, err := url.Parse(brand.Origin())
			if err != nil {
				t.Fatal("fake origin does not parse")
			}
			if got := client.Jar.Cookies(bu); len(got) != 0 {
				t.Error("another brand portal received cookies")
			}
		})
	}

	t.Run("local loopback IP fake portal still mints", func(t *testing.T) {
		local := newFakePortalAt(t, "https://127.0.0.1")
		localSvc := newService(local.Origin())
		localBinding := localSvc.loginBinding()
		if err := authn.ValidateBinding(localBinding, localSvc.Origin()); err != nil {
			t.Fatalf("the local loopback binding did not validate: %v", err)
		}
		offers := localBinding.Provider.Offers()
		if len(offers) != 2 {
			t.Fatalf("local binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
		}
		client := local.NewClient()
		io := &testPortalIO{t: t, f: local, c: client}
		start, err := localBinding.Prepare(context.Background(), io, offers[0])
		if err != nil {
			t.Fatalf("Prepare failed on a loopback fake origin: %v", err)
		}
		if start.SessionToken == "" {
			t.Error("loopback fake Prepare returned no session token")
		}
		lu, err := url.Parse(local.Origin() + "/api/")
		if err != nil {
			t.Fatal("fake origin does not parse")
		}
		if c := cookieByName(client.Jar.Cookies(lu), "CERTIFIC_SESSION_ID"); c == nil || c.Value != "synthetic-preauth-1" {
			t.Error("loopback fake Prepare did not receive the pre-auth cookie")
		}
	})

	t.Run("local fake portal still mints", func(t *testing.T) {
		local := newFakePortalAt(t, "https://perearst24.test")
		localSvc := newService(local.Origin())
		localBinding := localSvc.loginBinding()
		if err := authn.ValidateBinding(localBinding, localSvc.Origin()); err != nil {
			t.Fatalf("the local binding did not validate: %v", err)
		}
		offers := localBinding.Provider.Offers()
		if len(offers) != 2 {
			t.Fatalf("local binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
		}
		client := local.NewClient()
		io := &testPortalIO{t: t, f: local, c: client}
		start, err := localBinding.Prepare(context.Background(), io, offers[0])
		if err != nil {
			t.Fatalf("Prepare failed on a local fake origin: %v", err)
		}
		if start.SessionToken == "" {
			t.Error("local fake Prepare returned no session token")
		}
		lu, err := url.Parse(local.Origin() + "/api/")
		if err != nil {
			t.Fatal("fake origin does not parse")
		}
		if c := cookieByName(client.Jar.Cookies(lu), "CERTIFIC_SESSION_ID"); c == nil || c.Value != "synthetic-preauth-1" {
			t.Error("local fake Prepare did not receive the pre-auth cookie")
		}
	})
}

// TestSameJarFinalize checks the measured mint and finish shapes on the same
// attempt jar: an empty mint body, the exact locale finish body, status-only
// finish, and refusal of the same token on a fresh jar.
func TestSameJarFinalize(t *testing.T) {
	f := newFakePortal(t)
	svc := newService(f.Origin())
	b := svc.loginBinding()
	if err := authn.ValidateBinding(b, svc.Origin()); err != nil {
		t.Fatalf("the binding did not validate: %v", err)
	}
	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("binding offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
	}
	offer := offers[0]

	client := f.NewClient()
	pio := &testPortalIO{t: t, f: f, c: client}
	start, err := b.Prepare(context.Background(), pio, offer)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if start.Redirect != "" || start.State != "" {
		t.Error("Prepare returned a redirect or browser state, want the headless login only")
	}
	if start.SessionToken != "synthetic-session-token-1" {
		t.Error("Prepare did not return the minted session token")
	}
	if len(pio.calls) != 2 || pio.calls[0].Key != "config" || pio.calls[1].Key != "dokobit-mint" {
		t.Errorf("Prepare made %d portal call(s), want the config check then the mint", len(pio.calls))
	}
	if len(pio.calls) > 1 && pio.calls[1].In != nil {
		t.Error("Prepare sent a mint body, want the measured empty body")
	}

	reqs := f.Requests()
	if len(reqs) != 2 {
		t.Fatalf("the fake recorded %d request(s) during Prepare, want config and mint", len(reqs))
	}
	if reqs[0].Method != http.MethodGet || reqs[0].Path != "/api/config" {
		t.Error("Prepare did not start with GET /api/config")
	}
	if reqs[1].Method != http.MethodPost || reqs[1].Path != "/api/dokobit-session" {
		t.Error("Prepare did not POST /api/dokobit-session")
	}
	if len(reqs[1].Body) != 0 {
		t.Error("the mint request carried a body, want no body at all")
	}
	u, err := url.Parse(f.Origin() + "/api/")
	if err != nil {
		t.Fatal("fake origin does not parse")
	}
	if preauth := cookieByName(client.Jar.Cookies(u), "CERTIFIC_SESSION_ID"); preauth == nil || preauth.Value != "synthetic-preauth-1" {
		t.Error("Prepare did not leave the mint's pre-auth cookie in the attempt jar")
	}

	secret := f.ApproveDokobit(start.SessionToken, fakeOwnerCode)
	pio.calls = nil
	beforeFinish := len(f.Requests())
	proof := authn.Proof{Kind: authn.ReturnToken, ReturnToken: secret}
	if err := b.Finalize(context.Background(), pio, proof); err != nil {
		t.Fatalf("Finalize failed: %v", err)
	}
	if len(pio.calls) != 1 || pio.calls[0].Key != "dokobit-finish" {
		t.Errorf("Finalize made %d portal call(s), want one finish call", len(pio.calls))
	} else {
		if pio.calls[0].Out != nil {
			t.Error("Finalize asked to decode a finish body, want status-only")
		}
		gotIn, ok := pio.calls[0].In.(map[string]string)
		wantIn := map[string]string{"dokobitReturnToken": secret, "locale": "et"}
		if !ok || !reflect.DeepEqual(gotIn, wantIn) {
			t.Error("Finalize body is not exactly dokobitReturnToken and locale et")
		}
	}
	finishReqs := f.Requests()[beforeFinish:]
	if len(finishReqs) != 1 || finishReqs[0].Method != http.MethodPost || finishReqs[0].Path != "/api/login/dokobit" {
		t.Fatalf("the fake recorded %d finish request(s), want one POST /api/login/dokobit", len(finishReqs))
	}
	wantFinish := `{"dokobitReturnToken":"` + secret + `","locale":"et"}`
	if string(finishReqs[0].Body) != wantFinish {
		t.Error("the finish request body is not the exact measured JSON body")
	}

	jarCookies := client.Jar.Cookies(u)
	if cert := cookieByName(jarCookies, "CERTIFIC_SESSION_ID"); cert == nil || cert.Value != "synthetic-session-1" {
		t.Error("the finish did not rotate CERTIFIC_SESSION_ID in the attempt jar")
	}
	if xauth := cookieByName(jarCookies, "x-auth"); xauth == nil || xauth.Value != "synthetic-xauth-1" {
		t.Error("the finish did not set x-auth in the attempt jar")
	}
	resp := fakeDo(t, client, http.MethodGet, f.Origin()+"/api/config", nil)
	user := fakeConfigUser(t, resp)
	if user.PersonalCode != fakeOwnerCode || user.PersonID != fakeOwnerPersonID {
		t.Error("the finished session does not resolve to the approved owner in config")
	}

	// The same token on a fresh jar is refused: finish needs the minting jar.
	freshClient := f.NewClient()
	fresh := &testPortalIO{t: t, f: f, c: freshClient}
	if err := b.Finalize(context.Background(), fresh, proof); err == nil {
		t.Error("Finalize accepted the return token on a fresh jar")
	}
	if got := cookieByName(freshClient.Jar.Cookies(u), "x-auth"); got != nil {
		t.Error("a refused finish set x-auth on the fresh jar")
	}
}
