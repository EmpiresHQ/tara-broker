package health

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	bookLookupFull = `{"result":{"contacts":[{"type":"PHONE","value":"+3725550001"},{"type":"EMAIL","value":"mari@example.com"}]}}`
	bookFree       = `{"slot_id":"1.2.3_slot-1","service":"AOF001","payor":"ORG","referral_id":"1.2.4_ref-1"}`
	bookPaid       = `{"slot_id":"1.2.3_slot-1","service":"AOF001","payor":"PAT"}`

	// bookListed is the appointments answer that lists the booking of
	// testdata/booking/create.json next to another one.
	bookListed = `{"result":[{"idRoot":"1.2.3.4.5","idExtension":"OTHER","performerNameFamily":"WRONG"},` +
		`{"idRoot":"1.2.3.4.5","idExtension":"BOOKING-1","patientId":"00000000000",` +
		`"effectiveTime":"2026-04-01T09:00:00","performerNameGiven":"JAAN","performerNameFamily":"TAMM",` +
		`"locationName":"Clinic","address":{"streetAddressLine":"Street 1, Tallinn","city":null},` +
		`"serviceDefinition":"Visit","status":"new"}]}`
)

func bookClient(t *testing.T, write bool) *taratest.FakeClient {
	t.Helper()
	fc := taratest.NewToolClient(newTestService(), "book", write)
	on(t, fc, "patient-lookup", 200, bookLookupFull)
	on(t, fc, "dr-create-held", 200, taratest.Testdata(t, "booking/create-held.json"))
	on(t, fc, "dr-create", 200, taratest.Testdata(t, "booking/create.json"))
	on(t, fc, "appointments", 200, bookListed)
	return fc
}

func runBook(t *testing.T, fc *taratest.FakeClient, args string) (any, error) {
	t.Helper()
	return callTool(t, taratest.NewOp(fc, testSubjectActor(), testPrincipalActor()), "book", args)
}

// bookSent is the space-separated endpoints of every request sent.
func bookSent(fc *taratest.FakeClient) string {
	var names []string
	for _, r := range fc.Requests() {
		names = append(names, r.Endpoint)
	}
	return strings.Join(names, " ")
}

const (
	bookReceiptWant = `{"status":"booked","id":"1.2.3.4.5_BOOKING-1","time":"2026-04-01T09:00:00",` +
		`"practitioner":"JAAN TAMM","place":"Clinic","address":"Street 1, Tallinn","service":"Visit",` +
		`"terms":{"et":"Kliiniku tingimused"}`
	bookAllRequests = "patient-lookup dr-create-held dr-create appointments"
)

func requireBookBodies(t *testing.T, fc *taratest.FakeClient, referral, payor string) {
	t.Helper()
	if got := bookSent(fc); got != bookAllRequests {
		t.Fatalf("requests = %s", got)
	}
	reqs := fc.Requests()
	common := `"personalCode":"` + testSubject + `","slotId":{"root":"1.2.3","extension":"slot-1"},` +
		`"serviceCode":"AOF001",` + referral + `"payorCode":"` + payor + `"`
	taratest.RequireJSON(t, "create-held", json.RawMessage(reqs[1].Body), `{`+common+`}`)
	taratest.RequireJSON(t, "create", json.RawMessage(reqs[2].Body), `{`+common+
		`,"telecom":{"mobileCountryCode":"+372","mobileNumber":"5550001","mailto":"mari@example.com"}}`)
	for _, req := range reqs {
		taratest.RequireAccept(t, req.Endpoint, req, "*/*")
	}
	requirePersonalCode(t, "patient-lookup", reqs[0], testSubject)
	requirePersonalCode(t, "appointments", reqs[3], testSubject)
}

func TestBookFreeWithReferral(t *testing.T) {
	fc := bookClient(t, true)
	got, err := runBook(t, fc, bookFree)
	if err != nil {
		t.Fatalf("book failed: %v", err)
	}
	requireBookBodies(t, fc, `"referralId":{"root":"1.2.4","extension":"ref-1"},`, "ORG")
	taratest.RequireJSON(t, "book", got, bookReceiptWant+`}`)
}

func TestBookFreeWithoutReferral(t *testing.T) {
	fc := bookClient(t, true)
	if _, err := runBook(t, fc, `{"slot_id":"1.2.3_slot-1","service":"AOF001","payor":"ORG"}`); err != nil {
		t.Fatalf("book failed: %v", err)
	}
	requireBookBodies(t, fc, "", "ORG")
}

func TestBookPaid(t *testing.T) {
	fc := bookClient(t, true)
	held := strings.Replace(taratest.Testdata(t, "booking/create-held.json"), `"amount": null`, `"amount": 45.5`, 1)
	on(t, fc, "dr-create-held", 200, strings.Replace(held, `"referenceNumber": null`, `"referenceNumber": "REF-1"`, 1))
	got, err := runBook(t, fc, bookPaid)
	if err != nil {
		t.Fatalf("book failed: %v", err)
	}
	requireBookBodies(t, fc, "", "PAT")
	taratest.RequireJSON(t, "book", got, bookReceiptWant+`,"payment":{"amount":45.5,"reference_number":"REF-1"}}`)
}

// TestBookPaymentShapes checks that payment data of a shape nobody measured is
// named and never passed on, and that a bare list entry stays incomplete.
func TestBookPaymentShapes(t *testing.T) {
	fc := bookClient(t, true)
	on(t, fc, "dr-create-held", 200, `{"result":{"bookingStatusCode":"HELD","amount":{"payer":"SECRET"},"referenceNumber":[],`+
		`"paymentInstructions":{"et":"Maksa kohapeal","payer":"SECRET"},"bankAccountsInfo":[{"name":"SECRET"}]}}`)
	on(t, fc, "appointments", 200,
		`{"result":[{"idRoot":"1.2.3.4.5","idExtension":"BOOKING-1","amount":{"payer":"SECRET"}}]}`)
	got, err := runBook(t, fc, bookPaid)
	if err != nil {
		t.Fatalf("book failed: %v", err)
	}
	taratest.RequireJSON(t, "book", got, `{"status":"booked","id":"1.2.3.4.5_BOOKING-1","incomplete":true,`+
		`"payment":{"instructions":{"et":"Maksa kohapeal"},"not_shown":["amount","reference_number","bank_accounts"]}}`)
	if item := projectAppointment(map[string]any{"amount": map[string]any{"payer": "SECRET"}}); item.(map[string]any)["amount"] != nil {
		t.Error("an amount that is an object reached the appointments list")
	}
}

// TestBookPaidMeasured covers the measured hold of a paid time: blank terms and
// an empty list of accounts are left out, the clinic's rule is in the payment.
func TestBookPaidMeasured(t *testing.T) {
	fc := bookClient(t, true)
	on(t, fc, "dr-create-held", 200, `{"result":{"bookingStatusCode":"HELD","amount":"30","referenceNumber":"100",`+
		`"description":{"defaultValue":null,"et":"\n\t","en":"\n\t"},`+
		`"paymentInstructions":{"defaultValue":null,"et":"Kliiniku reegel"},"bankAccountsInfo":[]}}`)
	on(t, fc, "appointments", 200, `{"result":[{"idRoot":"1.2.3.4.5","idExtension":"BOOKING-1"}]}`)
	got, err := runBook(t, fc, bookPaid)
	if err != nil {
		t.Fatalf("book failed: %v", err)
	}
	taratest.RequireJSON(t, "book", got, `{"status":"booked","id":"1.2.3.4.5_BOOKING-1","incomplete":true,`+
		`"payment":{"amount":"30","reference_number":"100","instructions":{"et":"Kliiniku reegel"}}}`)
}

// TestBookReceiptSurvives checks that a confirmed booking is reported as booked
// whatever happens to the read that describes it.
func TestBookReceiptSurvives(t *testing.T) {
	fromHold := `{"status":"booked","id":"1.2.3.4.5_BOOKING-1","time":"2026-04-01T09:00:00",` +
		`"address":"Street 1, Tallinn","terms":{"et":"Kliiniku tingimused"},"incomplete":true}`
	for name, spoil := range map[string]func(*taratest.FakeClient){
		"lost":       func(fc *taratest.FakeClient) { fc.FailTransport("appointments") },
		"expired":    func(fc *taratest.FakeClient) { fc.On("appointments", 401, "") },
		"not json":   func(fc *taratest.FakeClient) { fc.On("appointments", 200, "x") },
		"not listed": func(fc *taratest.FakeClient) { fc.On("appointments", 200, `{"result":[]}`) },
	} {
		t.Run(name, func(t *testing.T) {
			fc := bookClient(t, true)
			spoil(fc)
			got, err := runBook(t, fc, bookFree)
			if err != nil {
				t.Fatalf("a confirmed booking was reported as an error: %v", err)
			}
			taratest.RequireJSON(t, "book", got, fromHold)
		})
	}
	t.Run("too large", func(t *testing.T) {
		fc := bookClient(t, true)
		on(t, fc, "dr-create-held", 200, strings.Replace(taratest.Testdata(t, "booking/create-held.json"),
			"Kliiniku tingimused", strings.Repeat("x", tara.ResultLimit), 1))
		got, err := runBook(t, fc, bookFree)
		if err != nil {
			t.Fatalf("a confirmed booking was reported as an error: %v", err)
		}
		taratest.RequireJSON(t, "book", got, `{"status":"booked","id":"1.2.3.4.5_BOOKING-1","incomplete":true}`)
	})
}

func TestBookContactFromDashboard(t *testing.T) {
	fc := bookClient(t, true)
	on(t, fc, "patient-lookup", 200, taratest.Testdata(t, "booking/patient-lookup.json")) // a phone, no e-mail
	fc.SetContact(tara.OwnerContact{Phone: "+3725550002", Email: "own@example.com"})
	if _, err := runBook(t, fc, bookFree); err != nil {
		t.Fatalf("book failed: %v", err)
	}
	body := string(fc.Requests()[2].Body)
	if !strings.Contains(body, `"5550001"`) || !strings.Contains(body, "own@example.com") {
		t.Error("create does not carry the portal's phone and the dashboard's e-mail")
	}
}

// requireBookRefused checks the error and that no booking request was sent.
func requireBookRefused(t *testing.T, fc *taratest.FakeClient, args, want string) {
	t.Helper()
	got, err := runBook(t, fc, args)
	if got != nil || err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
	if sent := bookSent(fc); sent != "" && sent != "patient-lookup" {
		t.Errorf("requests = %s, want no booking request", sent)
	}
}

func TestBookNoEmail(t *testing.T) {
	fc := bookClient(t, true)
	on(t, fc, "patient-lookup", 200, taratest.Testdata(t, "booking/patient-lookup.json"))
	requireBookRefused(t, fc, bookFree, "bad_request: set the booking e-mail on the dashboard's Login details page")

	fc = bookClient(t, true)
	on(t, fc, "patient-lookup", 200, `{"result":{"contacts":[{"type":"EMAIL","value":"mari@example.com"}]}}`)
	requireBookRefused(t, fc, bookFree, "bad_request: set the booking phone on the dashboard's Login details page")
}

func TestBookForeignPhone(t *testing.T) {
	fc := bookClient(t, true)
	on(t, fc, "patient-lookup", 200, strings.Replace(bookLookupFull, "+372", "+358", 1))
	requireBookRefused(t, fc, bookFree, "bad_request: the booking phone must be an Estonian number starting with +372")
}

func TestBookBadArguments(t *testing.T) {
	for args, want := range map[string]string{
		strings.Replace(bookFree, "1.2.3_slot-1", "slot", 1): "slot_id must be the id of a time from the slots tool",
		strings.Replace(bookFree, "AOF001", "x", 1):          "service must be 3 to 12 capital letters or digits",
		strings.Replace(bookFree, "ORG", "ALL", 1):           "payor must be ORG or PAT",
		strings.Replace(bookFree, "ORG", "PAT", 1):           "a paid time takes no referral_id",
		strings.Replace(bookFree, "1.2.4_ref-1", "ref", 1):   errBadReferralID().(*tara.Error).Msg,
	} {
		fc := bookClient(t, true)
		requireBookRefused(t, fc, args, "bad_request: "+want)
		if sent := bookSent(fc); sent != "" {
			t.Errorf("bad arguments still sent %s", sent)
		}
	}
}

// TestBookTaken covers every way the hold can fail: none reaches create.
func TestBookTaken(t *testing.T) {
	const taken = "bad_request: the time is taken, search again"
	const notHeld = "upstream_failure: the time could not be held; nothing was booked"
	for _, tc := range []struct {
		name   string
		status int // 0: the answer is lost
		body   string
		want   string
	}{
		{"ORCA_520", 409, `{"code":"ORCA_520"}`, taken},
		{"FREE_SLOT_NOT_FOUND", 400, `{"code":"FREE_SLOT_NOT_FOUND"}`, taken},
		{"other code", 500, `{"code":"private text"}`, notHeld},
		{"expired", 401, ``, notHeld},
		{"not json", 200, `private text`, notHeld},
		{"not held", 200, `{"result":{"bookingStatusCode":"OTHER"}}`, notHeld},
		{"lost", 0, ``, notHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := bookClient(t, true)
			if tc.status == 0 {
				fc.FailTransport("dr-create-held")
			} else {
				on(t, fc, "dr-create-held", tc.status, tc.body)
			}
			if got, err := runBook(t, fc, bookFree); got != nil || err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %s", err, tc.want)
			}
			if sent := bookSent(fc); sent != "patient-lookup dr-create-held" {
				t.Errorf("requests = %s, want one hold and nothing after it", sent)
			}
		})
	}
}

// TestBookCreateFailsOnce checks that every answer but a readable success leaves
// the outcome open and that create is never sent twice.
func TestBookCreateFailsOnce(t *testing.T) {
	for name, spoil := range map[string]func(*taratest.FakeClient){
		"refused": func(fc *taratest.FakeClient) { fc.On("dr-create", 400, `{"code":"ORCA_520"}`) },
		"expired": func(fc *taratest.FakeClient) { fc.On("dr-create", 401, "") },
		"no id":   func(fc *taratest.FakeClient) { fc.On("dr-create", 200, `{"result":{}}`) },
		"held": func(fc *taratest.FakeClient) {
			fc.On("dr-create", 200, taratest.Testdata(t, "booking/create-held.json"))
		},
		"half id":  func(fc *taratest.FakeClient) { fc.On("dr-create", 200, `{"result":{"id":{"root":"1"}}}`) },
		"not json": func(fc *taratest.FakeClient) { fc.On("dr-create", 200, "x") },
		"lost":     func(fc *taratest.FakeClient) { fc.FailTransport("dr-create") },
	} {
		t.Run(name, func(t *testing.T) {
			fc := bookClient(t, true)
			spoil(fc)
			got, err := runBook(t, fc, bookFree)
			if got != nil || err == nil || err.Error() != "delivery_unknown: "+tara.BookingUnknownMessage {
				t.Errorf("error = %v", err)
			}
			if sent := bookSent(fc); sent != "patient-lookup dr-create-held dr-create" {
				t.Errorf("requests = %s, want exactly one create and nothing after it", sent)
			}
		})
	}
}

func TestBookNeedsWrite(t *testing.T) {
	fc := bookClient(t, false)
	if got, err := runBook(t, fc, bookFree); err == nil || got != nil {
		t.Error("book worked without write access")
	}
	if sent := bookSent(fc); sent != "patient-lookup" {
		t.Errorf("requests = %s", sent)
	}
	if !taratest.ToolNamed(t, newTestService(), "book").Write {
		t.Error("book is not declared as a write tool")
	}
}

// TestBookThroughCore books through the real core and client: the two writes
// pass its rules, the owner's e-mail reaches create, and a lost confirmation
// keeps the text that sends the agent to the appointments tool.
func TestBookThroughCore(t *testing.T) {
	const (
		heldPath   = "/api/digital-registry/dr-appointments/create-held"
		createPath = "/api/digital-registry/dr-appointments/create"
	)
	c, p, svc, st := newDailyCareIntegrationCore(t)
	if err := st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	contact, err := st.OwnerContact()
	if err != nil {
		t.Fatal("OwnerContact returned an error")
	}
	if err := st.SaveOwnerContact(store.OwnerContact{
		IDCode: "00000000000", Email: "own@example.com", Revision: contact.Revision,
	}, 1); err != nil {
		t.Fatalf("SaveOwnerContact returned an error: %v", err)
	}
	p.SetData("/api/settings/patients/lookup", integrationRegistryPrincipalID, taratest.Testdata(t, "booking/patient-lookup.json"))
	p.SetData("/api/appointments", integrationRegistryPrincipalID, bookListed)
	completeRegistryLogin(t, c, p)

	book := func() (any, error) {
		tool := integrationTool(t, svc, "book")
		got, _, err := c.Run(context.Background(), integrationService, "", tara.RunHooks{ToolName: "book", Write: true},
			func(ctx context.Context, op *tara.Op) (any, error) {
				return tool.Handler(ctx, op, json.RawMessage(bookFree))
			})
		return got, err
	}

	p.FailNext(http.MethodPost, heldPath, 200, taratest.Testdata(t, "booking/create-held.json"))
	p.FailNext(http.MethodPost, createPath, 200, taratest.Testdata(t, "booking/create.json"))
	got, err := book()
	if err != nil {
		t.Fatalf("book failed: %v", err)
	}
	if receipt, ok := got.(service.Booking); !ok || receipt.ID != "1.2.3.4.5_BOOKING-1" || receipt.Incomplete {
		t.Error("book returned no complete receipt")
	}

	p.FailNext(http.MethodPost, heldPath, 200, taratest.Testdata(t, "booking/create-held.json"))
	p.TransportErrorNext(http.MethodPost, createPath)
	if got, err = book(); got != nil || err == nil || err.Error() != "delivery_unknown: "+tara.BookingUnknownMessage {
		t.Errorf("a lost confirmation gave %v", err)
	}

	p.FailNext(http.MethodPost, heldPath, 409, `{"code":"ORCA_520"}`)
	if _, err = book(); err == nil || err.Error() != "bad_request: the time is taken, search again" {
		t.Errorf("a taken time gave %v", err)
	}
	sent := []int{requestCount(p, http.MethodPost, heldPath), requestCount(p, http.MethodPost, createPath)}
	if !reflect.DeepEqual(sent, []int{3, 2}) {
		t.Errorf("holds and confirmations = %v, want [3 2]", sent)
	}
}
