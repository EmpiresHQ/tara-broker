package eperearstikeskus

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/direct"
	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestServiceContractAndBinding(t *testing.T) {
	svc := newService("")
	if svc.Name() != portalName || svc.Title() != portalTitle || svc.Origin() != defaultOrigin {
		t.Fatal("service identity differs from the portal constants")
	}
	if !validPortalOrigin(defaultOrigin) {
		t.Fatal("the production origin was refused")
	}
	for _, bad := range []string{
		"http://eperearstikeskus.ee",
		"https://eperearstikeskus.ee/path",
		"https://other.com",
		"https://eperearstikeskus.ee:8443",
	} {
		if validPortalOrigin(bad) {
			t.Errorf("origin %q was accepted", bad)
		}
	}
	if !validPortalOrigin(fakePortalOrigin) {
		t.Fatal("the local fake origin was refused")
	}
	eps := svc.Endpoints()
	wantEndpoints := []struct {
		name, method, path string
		validate           bool
		stateChanging      bool
		writeTool          string
	}{
		{contextEndpoint, "GET", contextPath, false, false, ""},
		{classificatorsEndpoint, "POST", classificatorsPath, true, false, ""},
		{fetchEndpoint, "POST", generalRequestPath, true, false, ""},
		{questionEndpoint, "POST", generalRequestPath, true, true, questionToolName},
	}
	if len(eps) != len(wantEndpoints) {
		t.Fatalf("declared %d endpoints, want %d", len(eps), len(wantEndpoints))
	}
	for i, want := range wantEndpoints {
		ep := eps[i]
		if ep.Name != want.name || ep.Method != want.method || ep.Path != want.path || !ep.SendOrigin {
			t.Errorf("endpoint %d is not the declared %s operation", i, want.name)
		}
		if want.stateChanging {
			if ep.AgentReadable || !ep.StateChanging || ep.AgentWriteTool != want.writeTool {
				t.Errorf("endpoint %s is not the declared %s named write", want.name, want.writeTool)
			}
		} else if !ep.AgentReadable || ep.StateChanging || ep.AgentWriteTool != "" {
			t.Errorf("endpoint %s is not a read-only operation", want.name)
		}
		if (ep.ValidateBody != nil) != want.validate {
			t.Errorf("endpoint %s body validator presence is wrong", want.name)
		}
	}
	wantPolicy := tara.SessionPolicy{Mode: tara.Passive, Estimate: 4 * time.Minute}
	if sessionPolicy() != wantPolicy {
		t.Fatal("session policy is not Passive with the local four-minute estimate")
	}
	wantCookies := []tara.CookieRule{
		{Name: jsessionCookie, Path: cookiePath, Required: true, UpgradeSecure: true},
		{Name: fakeALBCookie, Path: "/", UpgradeSecure: true},
	}
	if !reflect.DeepEqual(sessionCookies(), wantCookies) {
		t.Fatal("cookie rules are not the measured JSESSIONID on /egp_core and optional AWSALB on /")
	}

	b := svc.loginBinding()
	if b.Key != bindingKey || b.Provider == nil || b.Provider.ID() != "direct" {
		t.Fatal("binding is not the direct native binding")
	}
	if !reflect.DeepEqual(b.Allowed, []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}) {
		t.Fatal("binding does not allow exactly Smart-ID QR and ID card")
	}
	wantRoutes := []authn.Route{
		{Key: qrInitKey, Method: "POST", Path: qrInitPath, Require200: true},
		{Key: qrRefreshKey, Method: "POST", Path: qrRefreshPath, Require200: true},
		{Key: qrStatusKey, Method: "POST", Path: qrStatusPath, Require200: true},
		{Key: cardChallengeKey, Method: "GET", Path: cardChallengePath},
		{Key: cardAuthKey, Method: "POST", Path: cardAuthPath, Require200: true},
	}
	if !reflect.DeepEqual(b.Routes, wantRoutes) {
		t.Fatal("binding routes are not the exact QR posts and native card routes")
	}
	if err := authn.ValidateBinding(b, defaultOrigin); err != nil {
		t.Fatalf("binding does not validate: %v", err)
	}
	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("provider offers %d method(s), want Smart-ID QR and ID card", len(offers))
	}
	wantOffers := []authn.Offer{{
		Binding:  bindingKey,
		Provider: "direct",
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRPNG,
	}, {
		Binding:   bindingKey,
		Provider:  "direct",
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}}
	if !reflect.DeepEqual(offers, wantOffers) {
		t.Fatal("offers are not the Smart-ID QR picture and the input-free local ID card")
	}
}

func TestQRBodyFixedAcrossPhases(t *testing.T) {
	ex := direct.Exchange{
		Init:    qrInitKey,
		Refresh: qrRefreshKey,
		Status:  qrStatusKey,
		Body: direct.FixedJSON(map[string]string{
			"application": "PATIENT",
			"uiModule":    "DESKTOP",
		}),
	}
	for _, phase := range []direct.Phase{direct.Init, direct.RefreshFrame, direct.PollStatus} {
		got, err := ex.Body(phase, authn.Input{})
		if err != nil {
			t.Fatalf("body for phase %d returned an error", phase)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal("fixed body does not marshal")
		}
		if string(raw) != fakeQRBody {
			t.Fatalf("body for phase %d = %s, want the measured init body", phase, raw)
		}
	}
}

func qrFixture(t *testing.T, name string) []byte {
	t.Helper()
	return []byte(fixtureBody(t, "qr.json", name))
}

func smartDataString(t *testing.T, raw []byte, key string) string {
	t.Helper()
	var top struct {
		Data map[string]json.RawMessage `json:"smartIdAuthenticateData"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || top.Data == nil {
		t.Fatal("QR fixture has no smartIdAuthenticateData")
	}
	value, ok := decodeJSONString(top.Data[key])
	if !ok {
		t.Fatalf("QR fixture has no string %s", key)
	}
	return value
}

func TestQRParseFixtures(t *testing.T) {
	initBody := qrFixture(t, "init")
	initURI := smartDataString(t, initBody, "qrCodeDataUri")

	step, err := parseQRStep(direct.Init, initBody)
	if err != nil {
		t.Fatalf("init parse returned an error: %v", err)
	}
	if step.Result != direct.Pending || step.PNGDataURI != initURI ||
		step.RefreshEvery != time.Second || step.PollEvery != 3*time.Second {
		t.Fatal("init did not map to pending with the measured picture and cadence")
	}

	refreshBody := qrFixture(t, "refresh")
	refreshURI := smartDataString(t, refreshBody, "qrCodeDataUri")
	step, err = parseQRStep(direct.RefreshFrame, refreshBody)
	if err != nil || step.Result != direct.Pending || step.PNGDataURI != refreshURI ||
		step.RefreshEvery != time.Second || step.PollEvery != 3*time.Second {
		t.Fatal("refresh did not map to a fresh pending picture")
	}

	step, err = parseQRStep(direct.PollStatus, qrFixture(t, "status_pending"))
	if err != nil || step.Result != direct.Pending || step.PNGDataURI != "" ||
		step.RefreshEvery != 0 || step.PollEvery != 0 {
		t.Fatal("pending status did not keep the current cadence without a new frame")
	}

	step, err = parseQRStep(direct.PollStatus, qrFixture(t, "status_authenticated"))
	if err != nil || step.Result != direct.Authenticated {
		t.Fatal("authenticated status did not map to success")
	}

	for _, tc := range []struct {
		fixture string
		phase   direct.Phase
		result  direct.StepResult
		failure direct.LoginFailure
	}{
		{"status_refused", direct.PollStatus, direct.Rejected, direct.LoginFailure("refused")},
		{"status_timeout", direct.PollStatus, direct.Rejected, direct.LoginFailure("expired")},
		{"status_failure", direct.PollStatus, direct.ContextCheck, ""},
		{"status_failure", direct.Init, direct.Rejected, direct.LoginFailure("expired")},
	} {
		step, err := parseQRStep(tc.phase, qrFixture(t, tc.fixture))
		if err != nil {
			t.Fatalf("%s did not map: %v", tc.fixture, err)
		}
		if step.Result != tc.result || step.Failure != tc.failure {
			t.Fatalf("%s mapped to unexpected step result/failure", tc.fixture)
		}
	}

	successLooking := []byte(`{"acknowledgment":{"responseCode":"REJ","acknowledgmentDetailList":[{"message":"SYNTHETIC-MARKER","messageCode":"USER_REFUSED","responseCode":"REJ"}]},"smartIdAuthenticateData":{"status":"USER_AUTHENTICATED","sessionId":"synth-qr"}}`)
	step, err = parseQRStep(direct.PollStatus, successLooking)
	if err != nil || step.Result != direct.Rejected || step.Failure != direct.LoginFailure("refused") {
		t.Fatal("non-ACC refusal did not win over a success-looking payload")
	}

	for _, status := range []struct {
		name   string
		value  string
		result direct.StepResult
		fail   direct.LoginFailure
	}{
		{"cancelled", "USER_CANCELLED", direct.Rejected, direct.LoginFailure("refused")},
		{"timeout", "TIMEOUT", direct.Rejected, direct.LoginFailure("expired")},
		{"other", "OTHER", direct.Rejected, direct.LoginFailure("invalid")},
	} {
		body := []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"smartIdAuthenticateData":{"status":"` + status.value + `","sessionId":"synth-qr"}}`)
		step, err := parseQRStep(direct.PollStatus, body)
		if err != nil || step.Result != status.result || step.Failure != status.fail {
			t.Errorf("status %s did not map as terminal", status.name)
		}
	}
}

func TestQRParseErrorsAreFixed(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"malformed json", `{"` + malformedMarker + `":`},
		{"missing acknowledgment", `{"smartIdAuthenticateData":{"status":"OUTSTANDING_TRANSACTION","sessionId":"synth-qr","qrCodeDataUri":"data:image/png;base64,AA==","qrRefreshIntervalMs":1000,"statusPollIntervalMs":3000}}`},
		{"wrong interval", `{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"smartIdAuthenticateData":{"status":"OUTSTANDING_TRANSACTION","sessionId":"synth-qr","qrCodeDataUri":"data:image/png;base64,AA==","qrRefreshIntervalMs":500,"statusPollIntervalMs":3000}}`},
		{"missing session id", `{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"smartIdAuthenticateData":{"status":"OUTSTANDING_TRANSACTION","qrCodeDataUri":"data:image/png;base64,AA==","qrRefreshIntervalMs":1000,"statusPollIntervalMs":3000}}`},
		{"init authenticated", `{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"smartIdAuthenticateData":{"status":"USER_AUTHENTICATED","sessionId":"synth-qr","qrCodeDataUri":"data:image/png;base64,AA==","qrRefreshIntervalMs":1000,"statusPollIntervalMs":3000}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseQRStep(direct.Init, []byte(tc.body))
			if err == nil {
				t.Fatal("malformed QR answer was accepted")
			}
			if !errors.Is(err, errQRMalformed) {
				t.Fatal("malformed QR answer did not return the fixed error")
			}
			if strings.Contains(err.Error(), malformedMarker) || strings.Contains(err.Error(), "synth-qr") {
				t.Fatal("QR parse error carried a portal value")
			}
		})
	}
}
func TestQuestionEndpointAuthorization(t *testing.T) {
	eps := newService("").Endpoints()
	body, err := buildQuestionBody(101, "Synthetic subject", "Synthetic question.")
	if err != nil {
		t.Fatalf("building the question body returned an error: %v", err)
	}
	readAuthority := tara.Authority{Agent: true}
	if _, _, err := tara.CheckAuthorized(eps, readAuthority, tara.Request{
		Endpoint: questionEndpoint, Body: body,
	}); err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Errorf("a read-only authority was allowed to call the question write (code %q)", tara.CodeOf(err))
	}
	wrongTool := tara.Authority{Agent: true, ToolName: "doctor", Write: true}
	if _, _, err := tara.CheckAuthorized(eps, wrongTool, tara.Request{
		Endpoint: questionEndpoint, Body: body,
	}); err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Errorf("a sibling tool authority was allowed to call the question write (code %q)", tara.CodeOf(err))
	}
	writeAuthority := tara.Authority{Agent: true, ToolName: questionToolName, Write: true}
	ep, path, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: questionEndpoint, Body: body,
	})
	if err != nil {
		t.Errorf("the named send_question authority was refused the question write (code %q)", tara.CodeOf(err))
	} else if ep.Method != "POST" || path != generalRequestPath {
		t.Error("question write did not resolve to the generalized POST path")
	}
	badBody := []byte(`{"mode":"SAVE","items":[{"type":"message","typeCodeId":101,"subject":"Synthetic subject","content":"Synthetic question.","attachmentList":[],"sentToPersonId":500101}]}`)
	if _, _, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: questionEndpoint, Body: badBody,
	}); err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Errorf("question write accepted a routing override (code %q)", tara.CodeOf(err))
	}
}
