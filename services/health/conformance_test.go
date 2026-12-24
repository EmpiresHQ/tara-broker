package health

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(), conformanceIdentity())
}

// conformanceCases has one case per tool. Every task that adds a tool adds its
// cases here.
func conformanceCases() []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"current-user": `{"idCode":"` + testSubject + `","name":"` + testSubjectName +
					`","representationTypes":["SELF"],"roles":["PATIENT"]}`,
			},
		},
		{
			Name: "appointments",
			Tool: "appointments",
			Responses: map[string]string{
				"appointments": `{"result":[{"idRoot":"1.2.5","idExtension":"booking-1","effectiveTime":"2026-04-01T09:00:00"}]}`,
				"digital-registry-appointments": `{"result":[{"idRoot":"Dropped",` +
					`"idExtension":"Dropped","patientId":null,` +
					`"effectiveTime":"2026-04-01T09:00:00",` +
					`"performerNameGiven":"Mari","performerNameFamily":"Maasikas",` +
					`"locationName":"Clinic","address":{"streetAddressLine":` +
					`"Street 1","city":"Tallinn"},"serviceDefinition":"Visit",` +
					`"priorityCode":"Dropped","status":"new"}]}`,
			},
		},
		{
			Name: "referrals",
			Tool: "referrals",
			Responses: map[string]string{
				"referrals": `{"result":[{"idRoot":"1.2.3","idExtension":"777","displayName":"Cardiology"}]}`,
			},
		},
		{
			Name: "prescriptions",
			Tool: "prescriptions",
			Args: `{"months":12,"offset":0}`,
			Responses: map[string]string{
				"prescriptions": `{"result":[{"id":"prescription-1","name":"Amoxicillin"}]}`,
			},
		},
		{
			Name: "history",
			Tool: "history",
			Args: `{"months":60,"offset":0}`,
			Responses: map[string]string{
				"health-history": `{"result":[{"theme":"RECEPTION","id":{"root":"1.2.3",` +
					`"extension":"4"},"code":{"code":"6","displayName":"Visit"},` +
					`"organizationName":"Clinic","organizationCode":"49344485",` +
					`"effectiveTime":"2026-01-02T10:00:00","source":"AV","diseases":[],` +
					`"analyses":[],"diagnosticReportResults":[],"operations":[],` +
					`"diagnoses":[],"permedServiceType":null}]}`,
			},
		},
		{
			Name: "record-examination",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"examination"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"examinationReports":[{"name":"Report"}],` +
					`"referrer":{"name":"Dropped"},"comments":[],"accessionNumber":"Dropped",` +
					`"generalInfo":{"id":{"root":"1.2.3","extension":"4"},` +
					`"effectiveTime":"2026-01-02T10:00:00"}}}`,
			},
		},
		{
			Name: "record-ambulance",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"ambulance"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"mainCause":{"code":"J30.9"},` +
					`"eventPlace":{"displayName":"Dropped"},"hasBeenRevived":false}}`,
			},
		},
		{
			Name: "record-epicrisis",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"epicrisis"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"visitStatus":"plaaniline",` +
					`"referrer":{"name":"Dropped"},"summary":{"content":"Summary",` +
					`"items":[]}}}`,
			},
		},
		{
			Name: "immunizations",
			Tool: "immunizations",
			Responses: map[string]string{
				"immunizations": `{"result":[{"immunizationDate":"2024-01-02",` +
					`"preparation":"Preparation","lotNumber":"Dropped",` +
					`"sequenceNumber":1,"repeatedImmunization":{"type":` +
					`"NEXT_IMMUNIZATION_SET","date":"2026-01-02"}}]}`,
				"immunization-recommendations": `{"result":[{"reasonCode":` +
					`"TETANUS_DIPHTHERIA_10_YEAR_REMINDER",` +
					`"nextImmunizationDate":null,"diagnoses":null}]}`,
			},
		},
		{
			Name: "benefits",
			Tool: "benefits",
			Responses: map[string]string{
				"dental-benefit": `{"result":{"insurance":true,` +
					`"benefitLevel":"NORMAL","balance":18.4,` +
					`"validFrom":"2024-04-03","validUntil":"2024-05-04",` +
					`"Dropped":1}}`,
				"dental-prosthesis-benefit": `{"result":null}`,
				"blood-type": `{"result":{"bloodType":"A","rhd":"positive",` +
					`"Dropped":true}}`,
			},
		},
		{
			Name: "dental",
			Tool: "dental",
			Responses: map[string]string{
				"dental": `{"result":[{"code":"73","statuses":[],` +
					`"toothType":"MOLAR","toothPlacement":"LOWER_LEFT",` +
					`"Dropped":"x"}]}`,
				"dental-visits": `{"result":[{"effectiveTime":` +
					`"2024-05-28T10:30:00","doctor":"Peeter Pärn",` +
					`"organizationName":"Clinic","visitRefId":{"root":"1.2.3",` +
					`"extension":"4"},"Dropped":true}]}`,
			},
		},
		{
			Name: "work",
			Tool: "work",
			Args: `{"since":"2021-06-15"}`,
			Responses: map[string]string{
				"work-incapacity": `{"result":{"metadata":null,` +
					`"workIncapacities":[{"id":"1566070110",` +
					`"periodStart":"2021-08-03","periodInDays":4,` +
					`"primaryDocumentId":"Dropped","benefit":{"paymentAccount":` +
					`"Dropped","compensatedDays":null}}]}}`,
				"work-ability": `{"result":[]}`,
			},
		},
		{
			Name: "certificates",
			Tool: "certificates",
			Responses: map[string]string{
				"quicklinks": `{"result":[{"type":"ACTIVE_DRIVER_HEALTH_CERTIFICATE",` +
					`"healthCertificate":{"id":{"root":"1.2.3","extension":"4"},` +
					`"type":"DRIVER"},"workAbility":null,"workIncapacity":null,` +
					`"healthHistory":null,"europeanHealthInsuranceCard":null,` +
					`"voluntaryInsurance":null,"advancedHealthcareDirective":null}],` +
					`"sourceType":"GROWNUP_FOR_SELF"}`,
			},
		},
		{
			Name: "certificate",
			Tool: "certificates",
			Args: `{"id":"` + certificateID + `"}`,
			Responses: map[string]string{
				"health-certificate": `{"result":{"certificate":{"id":` +
					`{"root":"1.2.3","extension":"4"},"status":"COMPLETED",` +
					`"person":{"personalCode":"Dropped","name":"Person"},` +
					`"summary":["Kept"]},"decisions":[]}}`,
			},
		},
		{
			Name: "overview",
			Tool: "overview",
			Responses: map[string]string{
				"current-user": `{"idCode":"` + testSubject + `",` +
					`"name":"Subject Person","gender":"FEMALE",` +
					`"permissions":["FULL_ACCESS"],` +
					`"representationTypes":["SELF"],"roles":["PATIENT"],` +
					`"Dropped":"x"}`,
				"practitioner": `{"result":{"insured":true,` +
					`"insuredUntil":"2027-01-01","practitionerName":"Mari Maasikas",` +
					`"organizationName":"Clinic","practitionerCode":"Dropped",` +
					`"platform":{"code":"Dropped","name":"Platform"},` +
					`"contacts":[{"phone":"123"}]}}`,
				"dental-benefit": `{"result":{"insurance":true,` +
					`"benefitLevel":"NORMAL","balance":18.4,` +
					`"validFrom":"2026-01-01","validUntil":"2026-12-31",` +
					`"Dropped":1}}`,
				"appointments": `{"result":[]}`,
				"referrals": `{"result":[{"idRoot":"1.2.3",` +
					`"idExtension":"4","displayName":"Cardiology",` +
					`"performer":{"name":"Dr"},"isExpired":false,` +
					`"Dropped":"x"}]}`,
				"prescriptions": `{"result":[{"prescriptionMeta":` +
					`{"status":"SOLD","created":"2026-01-02",` +
					`"validUntil":"2026-02-02","id":"Dropped"},` +
					`"treatment":{"activeIngredients":[{"ingredientName":` +
					`"Amoxicillin","amount":"Dropped"}]},` +
					`"issued":{"issuedMedicationExtended":[{"medicationName":` +
					`"Amoxicillin 500 mg"}]},"creator":{"name":"Dropped"}}]}`,
			},
		},
		{
			Name: "profile",
			Tool: "profile",
			Responses: map[string]string{
				"practitioner": `{"result":{"insured":true,"insuredUntil":` +
					`"2027-01-01","practitionerName":"Mari Maasikas",` +
					`"organizationName":"Clinic","practitionerCode":"Dropped",` +
					`"platform":{"code":"Dropped","name":"Platform",` +
					`"url":"clinic.example"},"contacts":[{"phone":"123",` +
					`"address":"Street"}]}}`,
				"contact-details": `{"result":[{"id":"Dropped",` +
					`"redirectEmailAddress":"person@example.test",` +
					`"status":"CONFIRMED"}]}`,
				"ehic": `{"result":{"insuranceValidUntil":"2027-01-01",` +
					`"cards":[{"number":"123","validFrom":"2024-01-01",` +
					`"validUntil":"2027-01-01","status":"VALID",` +
					`"addressString":"Dropped"}],"canModifyCard":true,` +
					`"euInsurance":true}}`,
			},
		},
		{
			Name: "services",
			Tool: "services",
			Args: `{"query":"silm"}`,
			Responses: map[string]string{
				"digital-registry-services": `{"result":{"error":null,` +
					`"services":[{"code":"AOF001",` +
					`"name":"silmaarsti vastuvõtt","referralId":null}],` +
					`"metadata":{"counts":{"ALL":1}}}}`,
			},
		},
		{
			Name: "providers",
			Tool: "providers",
			Args: `{"service":"AOF001"}`,
			Responses: map[string]string{
				"digital-registry-providers": `{"result":[{"service":` +
					`{"code":"AOF001","referralRequired":false},` +
					`"provider":{"regCode":"90000001",` +
					`"names":{"et":"Näidishaigla SA"}},` +
					`"county":{"ehak":"37",` +
					`"names":{"et":"Harju maakond"}}}]}`,
			},
		},
		{
			Name: "slots",
			Tool: "slots",
			Args: `{"service":"AOF001"}`,
			Responses: map[string]string{
				"digital-registry-slots": `{"result":[{"id":{"root":"Dropped",` +
					`"extension":"Dropped"},"effectiveTime":` +
					`"2026-01-05T09:00:00","practitioner":{"givenName":` +
					`"Mari","familyName":"Maasikas"},"organization":` +
					`{"regCode":"90000001","name":"Clinic"},"payor":` +
					`{"code":"ORG","cost":null},"location":` +
					`{"displayName":"Tallinn"},"isBookable":true}],` +
					`"pageable":{"hasNext":false,"pageNumber":1,` +
					`"pageSize":100,"totalSize":1},"resultType":` +
					`"ORIGINAL_QUERY"}`,
			},
		},
		{
			Name: "book",
			Tool: "book",
			Args: bookFree,
			Hold: "dr-create-held",
			Responses: map[string]string{
				"patient-lookup": bookLookupFull,
				"dr-create-held": `{"result":{"bookingStatusCode":"HELD","bookingDateTime":"2026-04-01T09:00:00"}}`,
				"dr-create":      `{"result":{"id":{"root":"1.2.5","extension":"booking-1"}}}`,
				"appointments":   `{"result":[]}`,
			},
		},
		{
			Name:    "cancel",
			Tool:    "cancel_appointment",
			Args:    cancelArgs,
			Unknown: tara.CancelUnknownMessage,
			Responses: map[string]string{
				"appointments": cancelListed,
				"dr-cancel":    `{}`,
			},
			Script: func(fc *taratest.FakeClient) { scriptCancel(fc, cancelGone) },
		},
		{
			Name:      "care-team",
			Tool:      "care_team",
			Args:      `{"before":7,"limit":3}`,
			Responses: map[string]string{},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on: a
// principal who may act for one child.
func conformanceIdentity() taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testPrincipal,
		ChildID:     testChild,
		Responses: map[string]string{
			"token-info": `{"expiresAt":1900000000,"amr":"smartid"}`,
			"refresh":    "",
			"current-user": `{"idCode":"` + testPrincipal + `","name":"Principal Person",` +
				`"representationTypes":["SELF"]}`,
			"representatives": `{"result":[{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"` +
				testChild + `"},"givenName":"Child","familyName":"Person","types":["CHILD1"]}]}`,
		},
	}
}

// TestPortalLifecycle runs the health portal on the shared offline lifecycle
// harness and covers self, child, refusal, ambiguous switch recheck, cookie
// rotation and restart with exact actor assertions.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, healthPortalCase)
}

// healthPortalCase builds one health lifecycle fixture on the shared fake
// portal. Every closure is local to the fixture; no failure message prints a
// personal code, cookie or whole struct.
func healthPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(integrationPrincipalID, integrationPrincipalName)
	p.AddPerson(integrationChildID, integrationChildName)
	p.AddChild(integrationPrincipalID, integrationChildID)
	p.SetTTL(integrationTTL)
	svc := New(Options{Origin: p.URL})
	whoami := integrationTool(t, svc, "whoami")

	var initialExpiry time.Time
	rotated := false
	rotatedValue := ""

	whoamiFor := func(t *testing.T, broker tara.Broker, actorID string) (any, tara.Actor, error, bool) {
		t.Helper()
		ran := false
		result, subject, err := broker.Run(context.Background(), integrationService, actorID, tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				ran = true
				return whoami.Handler(ctx, op, json.RawMessage(`{}`))
			})
		return result, subject, err, ran
	}
	requireWhoami := func(t *testing.T, what string, result any, subject tara.Actor, wantID, wantName, wantRelation string) {
		t.Helper()
		if subject.ID != wantID {
			t.Fatalf("%s acted as the wrong person", what)
		}
		if subject.Name != wantName {
			t.Fatalf("%s reported a name that does not match the expected person", what)
		}
		if subject.Relation != wantRelation {
			t.Fatalf("%s reported relation %q, want %q", what, subject.Relation, wantRelation)
		}
		got := integrationWhoami(t, result)
		if got["id"] != wantID {
			t.Fatalf("%s returned a result for the wrong person", what)
		}
		if got["name"] != wantName {
			t.Fatalf("%s returned a result with a name that does not match", what)
		}
		if got["relation"] != wantRelation {
			t.Fatalf("%s returned relation %q, want %q", what, got["relation"], wantRelation)
		}
	}
	childSwitchable := func(t *testing.T, broker tara.Broker) tara.Switchable {
		t.Helper()
		actors, err := broker.Actors(integrationService)
		if err != nil {
			t.Fatalf("Actors returned an error with code %q", tara.CodeOf(err))
		}
		for _, actor := range actors {
			if actor.ID == integrationChildID {
				return actor.Switchable
			}
		}
		t.Fatal("the actor cache has no child identity")
		return ""
	}

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:      p.Clock,
			Transport:  p.Transport(),
			TARABase:   p.TARAURL,
			GovSSOHost: "govsso.test",
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			p.LoginAs(integrationPrincipalID)
			p.ResetRequests()
			opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
			if offer.Method == tara.LoginMobileID {
				opts.Phone = integrationPhone
				opts.IDCode = integrationPrincipalID
			}
			id, err := broker.BeginLogin(integrationService, opts)
			if err != nil {
				t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
			}
			if id == "" {
				t.Fatal("BeginLogin returned an empty attempt id")
			}
			switch offer.Method {
			case tara.LoginSmartIDQR:
				p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
			case tara.LoginMobileID:
				p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
				p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
					return integrationRequestSeen(p, http.MethodGet, "/auth/mid/poll")
				})
			default:
				t.Fatal("the login offered an unsupported method")
			}
			p.Confirm()
			p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
				view := broker.Login(integrationService)
				return view.State == integrationDone || view.State == "failed"
			})
			if view := broker.Login(integrationService); view.State != integrationDone {
				t.Fatalf("the login ended in state %q with code %q, want %q",
					view.State, view.Code, integrationDone)
			}
			fakeportal.Eventually(t, func() bool {
				st, err := broker.Status(integrationService)
				return err == nil && st.State == tara.StateConnected &&
					st.Principal != nil && st.Principal.ID == integrationPrincipalID &&
					!st.ExpiresAt.IsZero()
			})
			st, err := broker.Status(integrationService)
			if err != nil {
				t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
			}
			initialExpiry = st.ExpiresAt
			// Let the automatic connect care pass finish so it cannot mix with
			// the lifecycle observations.
			fakeportal.Eventually(t, func() bool {
				actors, err := broker.Actors(integrationService)
				if err != nil || len(actors) != 2 {
					return false
				}
				want := 0
				for _, actor := range actors {
					if actor.Kind == "person" && actor.Switchable != tara.SwitchNo {
						want++
					}
				}
				return want > 0 && requestCount(p, http.MethodGet, "/api/settings/practitioner") >= want
			})
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			// The kit judges this result: after login it must succeed, past
			// expiry it may renew or refuse, after revocation it must refuse.
			_, _, _, _ = whoamiFor(t, broker, "")
		},
		Advance: func(t *testing.T, d time.Duration) {
			t.Helper()
			// Queue the rotated cookie before the clock crosses the refresh
			// deadline, so the worker cannot send the refresh request before
			// the replacement is registered.
			now := p.Clock.Now()
			due := initialExpiry.Add(-tara.RefreshMargin)
			if d > 0 && !rotated && !initialExpiry.IsZero() &&
				now.Before(due) && !now.Add(d).Before(due) {
				oldSession := p.LastSession()
				oldSubject := p.Subject(oldSession)
				fresh := p.NewSession(integrationPrincipalID)
				if oldSubject != "" {
					p.SetSubject(fresh, oldSubject)
				}
				p.SetCookieNext(http.MethodGet, "/sso/refresh", &http.Cookie{
					Name: sessionCookie, Value: fresh, Path: "/", Secure: true, HttpOnly: true,
				})
				rotatedValue = fresh
				rotated = true
			}
			p.Clock.Advance(d)
		},
		Check: func(t *testing.T, label string, broker tara.Broker) {
			t.Helper()
			switch label {
			case "login":
				st, err := broker.Status(integrationService)
				if err != nil {
					t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
				}
				if st.State != tara.StateConnected {
					t.Fatalf("state at login is %q, want connected", st.State)
				}
				if st.Principal == nil || st.Principal.ID != integrationPrincipalID {
					t.Fatal("the connected service does not report the logged-in principal")
				}
			case "call":
				fakeportal.Eventually(t, func() bool {
					actors, err := broker.Actors(integrationService)
					return err == nil && len(actors) == 2
				})
				result, subject, err, ran := whoamiFor(t, broker, "")
				if err != nil {
					t.Fatalf("self call returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("self call succeeded without running its handler")
				}
				requireWhoami(t, "self call", result, subject,
					integrationPrincipalID, integrationPrincipalName, "SELF")
				if got := p.Subject(p.LastSession()); got != integrationPrincipalID {
					t.Fatal("the portal session did not resolve to the principal after the self call")
				}

				// Switch denial: the portal refuses the child, the core
				// reads back, records the refusal and runs no handler.
				p.FailNext(http.MethodPut, "/api/auth/current-user", http.StatusNotFound, `{}`)
				result, subject, err, ran = whoamiFor(t, broker, integrationChildID)
				if tara.CodeOf(err) != tara.CodeActorRefused {
					t.Fatalf("a refused switch gave code %q, want %q", tara.CodeOf(err), tara.CodeActorRefused)
				}
				if ran {
					t.Fatal("the handler ran for a refused switch")
				}
				if result != nil {
					t.Fatal("a refused switch returned a result")
				}
				if subject != (tara.Actor{}) {
					t.Fatal("a refused switch reported a subject")
				}
				if got := childSwitchable(t, broker); got != tara.SwitchNo {
					t.Fatalf("the refused child is recorded as %q, want %q", got, tara.SwitchNo)
				}
				if err := broker.Rediscover(context.Background(), integrationService); err != nil {
					t.Fatalf("Rediscover returned an error with code %q", tara.CodeOf(err))
				}
				if got := childSwitchable(t, broker); got != tara.SwitchUnknown {
					t.Fatalf("after rediscovery the child is recorded as %q, want %q", got, tara.SwitchUnknown)
				}

				// Ambiguous switch: the portal applies the switch and answers
				// 500. The core refuses the operation and flags the session.
				p.SetSwitchMode(fakeportal.SwitchError500Applied)
				result, subject, err, ran = whoamiFor(t, broker, integrationChildID)
				p.SetSwitchMode(fakeportal.SwitchNormal)
				if tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("an ambiguous switch gave code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
				}
				if err == nil || err.Error() != "upstream_failure: identity switch did not complete" {
					t.Fatal("an ambiguous switch did not give the fixed incomplete-switch error")
				}
				if ran || result != nil || subject != (tara.Actor{}) {
					t.Fatal("an ambiguous switch ran the handler or reported an answer")
				}
				if got := p.Subject(p.LastSession()); got != integrationChildID {
					t.Fatal("the simulated ambiguous switch did not land on the child")
				}
				st, serr := broker.Status(integrationService)
				if serr != nil {
					t.Fatalf("Status returned an error with code %q", tara.CodeOf(serr))
				}
				if !st.Unsettled {
					t.Fatal("an ambiguous switch did not flag the session")
				}

				// Recheck: after the window, the next operation re-reads the
				// portal identity before the child handler, re-reads it again
				// after the handler returns, sees the child, returns its
				// result and clears the doubt.
				p.Clock.Advance(tara.UnsettledWindow + time.Second)
				mark := len(p.Requests())
				entry, returned := -1, -1
				result, subject, err = broker.Run(context.Background(), integrationService,
					integrationChildID, tara.RunHooks{},
					func(ctx context.Context, op *tara.Op) (any, error) {
						ran = true
						entry = len(p.Requests())
						res, herr := whoami.Handler(ctx, op, json.RawMessage(`{}`))
						returned = len(p.Requests())
						return res, herr
					})
				if err != nil {
					t.Fatalf("the rechecked child call returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("the rechecked child call succeeded without running its handler")
				}
				reqs := p.Requests()
				if entry <= mark {
					t.Fatal("the core did not read the current identity before the rechecked child handler")
				}
				pre := reqs[mark:entry]
				if last := pre[len(pre)-1]; last.Method != http.MethodGet || last.Path != "/api/auth/current-user" {
					t.Fatal("the core did not read the current identity before the rechecked child handler")
				}
				if returned <= entry {
					t.Fatal("the child handler made no request of its own")
				}
				if len(reqs) <= returned {
					t.Fatal("the core did not recheck the identity after the rechecked child handler")
				}
				post := reqs[returned:]
				if post[0].Method != http.MethodGet || post[0].Path != "/api/auth/current-user" {
					t.Fatal("the core did not recheck the identity after the rechecked child handler")
				}
				requireWhoami(t, "rechecked child call", result, subject,
					integrationChildID, integrationChildName, "CHILD1")
				st, serr = broker.Status(integrationService)
				if serr != nil {
					t.Fatalf("Status returned an error with code %q", tara.CodeOf(serr))
				}
				if st.Unsettled {
					t.Fatal("the rechecked session stayed flagged after the unsettled window")
				}
				if got := p.Subject(p.LastSession()); got != integrationChildID {
					t.Fatal("the portal session did not resolve to the child before restart")
				}
			case "recovery":
				if !rotated || rotatedValue == "" {
					t.Fatal("the fixture never rotated its session cookie before restart")
				}
				// The recovery session check must carry the replacement cookie,
				// not the pre-rotation value.
				var lastTokenInfo *fakeportal.Recorded
				tokenInfoCount := 0
				for _, rec := range p.Requests() {
					if rec.Method == http.MethodGet && rec.Path == "/sso/token-info" {
						tokenInfoCount++
						copied := rec
						lastTokenInfo = &copied
					}
				}
				if tokenInfoCount < 3 || lastTokenInfo == nil {
					t.Fatal("the restart did not run its own portal session check")
				}
				checkReq := &http.Request{Header: lastTokenInfo.Header}
				gotCookie, cerr := checkReq.Cookie(sessionCookie)
				if cerr != nil || gotCookie.Value != rotatedValue {
					t.Fatal("the recovered session did not use the rotated cookie replacement")
				}
				// Correct actor after restart: the recovered child and then
				// the principal both verify against the portal.
				result, subject, err, ran := whoamiFor(t, broker, integrationChildID)
				if err != nil {
					t.Fatalf("the child call after restart returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("the child call after restart succeeded without running its handler")
				}
				requireWhoami(t, "child call after restart", result, subject,
					integrationChildID, integrationChildName, "CHILD1")
				result, subject, err, ran = whoamiFor(t, broker, "")
				if err != nil {
					t.Fatalf("the principal call after restart returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("the principal call after restart succeeded without running its handler")
				}
				requireWhoami(t, "principal call after restart", result, subject,
					integrationPrincipalID, integrationPrincipalName, "SELF")
				// Let the recovery care pass finish before the expiry phases.
				fakeportal.Eventually(t, func() bool {
					return requestCount(p, http.MethodGet, "/api/settings/practitioner") >= 4
				})
			}
		},
	}
}
