package eesti

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// personEndpointNames are the endpoints of the personal page, E12-T3 step 1.
var personEndpointNames = []string{
	"person",
	"documents",
	"licences",
	"vehicles",
	"properties",
	"insurance",
	"ehic",
	"dental",
	"prosthetics",
	"payout_account",
	"health_certificates",
	"work_ability",
	"notary",
	"sick_leave",
	"tax_debt",
}

// personFixtures maps every personal-page endpoint to its synthetic answer.
var personFixtures = map[string]string{
	"person":              "person.json",
	"documents":           "documents.json",
	"licences":            "licences.json",
	"vehicles":            "vehicles.json",
	"properties":          "properties.json",
	"insurance":           "insurance.json",
	"ehic":                "ehic.json",
	"dental":              "dental.json",
	"prosthetics":         "prosthetics.json",
	"payout_account":      "payout_account.json",
	"health_certificates": "health_certificates.json",
	"work_ability":        "work_ability.json",
	"notary":              "notary.json",
	"sick_leave":          "sick_leave.json",
	"tax_debt":            "tax_debt.json",
}

// requirePersonEndpoints fails before a fake client can panic on an unknown
// endpoint, and before a test can pass on missing declarations.
func requirePersonEndpoints(t *testing.T) {
	t.Helper()
	have := make(map[string]bool)
	for _, ep := range newTestService().Endpoints() {
		have[ep.Name] = true
	}
	for _, name := range personEndpointNames {
		if !have[name] {
			t.Fatalf("the service does not declare endpoint %q", name)
		}
	}
}

// newPersonToolClient is the agent-mode fake of a personal-page test.
func newPersonToolClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	requirePersonEndpoints(t)
	return newToolClient(t)
}

// personOp builds the Op of a personal-page tool call at the fixed test clock.
func personOp(fc *taratest.FakeClient) *tara.Op {
	return trackerOp(fc, testDefaultNow)
}

// personAllResponses configures the userinfo answer and a 200 answer for every
// personal-page endpoint.
func personAllResponses(t *testing.T, fc *taratest.FakeClient) {
	t.Helper()
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	for endpoint, fixture := range personFixtures {
		fc.On(endpoint, 200, taratest.Testdata(t, fixture))
	}
}

// healthInsuranceResponses configures the seven parts of health_insurance.
func healthInsuranceResponses(t *testing.T, fc *taratest.FakeClient) {
	t.Helper()
	fc.On("insurance", 200, taratest.Testdata(t, "insurance.json"))
	fc.On("ehic", 200, taratest.Testdata(t, "ehic.json"))
	fc.On("dental", 200, taratest.Testdata(t, "dental.json"))
	fc.On("prosthetics", 200, taratest.Testdata(t, "prosthetics.json"))
	fc.On("payout_account", 200, taratest.Testdata(t, "payout_account.json"))
	fc.On("health_certificates", 200, taratest.Testdata(t, "health_certificates.json"))
	fc.On("work_ability", 200, taratest.Testdata(t, "work_ability.json"))
}

// requirePersonRequests checks the sequence of endpoints and the headers every
// personal-page request carries.
func requirePersonRequests(t *testing.T, what string, reqs []tara.Request, want ...string) {
	t.Helper()
	if len(reqs) != len(want) {
		t.Fatalf("%s made %d request(s), want %d", what, len(reqs), len(want))
	}
	for i, name := range want {
		if reqs[i].Endpoint != name {
			t.Errorf("%s request %d asked for %q, want %q", what, i, reqs[i].Endpoint, name)
		}
		taratest.RequireAccept(t, what+" "+name, reqs[i], "application/json")
		requireNoBody(t, what+" "+name, reqs[i])
		if got := reqs[i].Header.Get("Accept-Language"); got != "" {
			t.Errorf("%s %s sets Accept-Language = %q, want none", what, name, got)
		}
	}
}

func TestPersonProjection(t *testing.T) {
	t.Run("all fields", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("person", 200, taratest.Testdata(t, "person.json"))

		got, err := callTool(t, personOp(fc), "person", "")
		if err != nil {
			t.Fatalf("person returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "person", got,
			`{"first_name":"MARI","last_name":"MAASIKAS","personal_code":"EE48001010001",`+
				`"address":"Synthetic 1, Tallinn","birth_date":"1980-01-01",`+
				`"citizenship":"Estonian","email":"mari.maasikas@example.invalid",`+
				`"phone":"+37250000000","children":[{"first_name":"JUKU","last_name":"MAASIKAS",`+
				`"personal_code":"EE49001010002"}]}`)

		reqs := fc.Requests()
		requirePersonRequests(t, "person", reqs, "userinfo", "person")
		taratest.RequireNoQuery(t, "person userinfo", reqs[0])
		taratest.RequireNoQuery(t, "person", reqs[1])
		if n := len(fc.Refused()); n != 0 {
			t.Errorf("person attempted %d refused request(s), want 0", n)
		}
	})

	t.Run("missing and null fields are left out", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("person", 200,
			`{"firstName":"MARI","lastName":null,"personalCode":"EE48001010001",`+
				`"address":null,"email":""}`)

		got, err := callTool(t, personOp(fc), "person", "")
		if err != nil {
			t.Fatalf("person returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "person", got,
			`{"first_name":"MARI","personal_code":"EE48001010001","email":""}`)
	})
}

func TestDocumentsProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("documents", 200, taratest.Testdata(t, "documents.json"))
	fc.On("licences", 200, taratest.Testdata(t, "licences.json"))

	got, err := callTool(t, personOp(fc), "documents", "")
	if err != nil {
		t.Fatalf("documents returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "documents", got,
		`{"documents":[`+
			`{"type":"PASSPORT","type_text":"Eesti kodaniku pass","number":"KX0000000",`+
			`"valid_to":"2026-03-01","status":"ACTIVE","status_text":"Kehtiv",`+
			`"expires_in_days":59},`+
			`{"type":"ID_CARD","type_text":"Eesti kodaniku ID-kaart","number":"KX0000001",`+
			`"valid_from":"2021-02-01","valid_to":"2025-12-20","status":"EXPIRED",`+
			`"status_text":"Aegunud","expires_in_days":-12}],`+
			`"driving_licences":[`+
			`{"number":"EE0000001","categories":"B","valid_from":"2022-05-10",`+
			`"valid_to":"2027-05-10","status":"ACTIVE","status_text":"Kehtiv",`+
			`"expires_in_days":494}]}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "documents", reqs, "userinfo", "documents", "licences")
	taratest.RequireNoQuery(t, "documents", reqs[1])
	taratest.RequireNoQuery(t, "licences", reqs[2])
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("documents attempted %d refused request(s), want 0", n)
	}
}

// TestDocumentsExpiresInDays runs at a clock where the UTC date is still the
// day before the Europe/Tallinn date, so a UTC day count is off by one, and
// checks a past date gives a negative number of days.
func TestDocumentsExpiresInDays(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("documents", 200, taratest.Testdata(t, "documents.json"))
	fc.On("licences", 200, taratest.Testdata(t, "licences.json"))

	got, err := callTool(t, personOp(fc), "documents", "")
	if err != nil {
		t.Fatalf("documents returned an error (code %q)", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("documents result does not marshal to JSON")
	}
	var decoded struct {
		Documents []struct {
			ExpiresInDays *int `json:"expires_in_days"`
		} `json:"documents"`
		DrivingLicences []struct {
			ExpiresInDays *int `json:"expires_in_days"`
		} `json:"driving_licences"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("documents result is not the expected JSON object")
	}
	if len(decoded.Documents) != 2 || len(decoded.DrivingLicences) != 1 {
		t.Fatalf("documents returned %d document(s) and %d licence(s), want 2 and 1",
			len(decoded.Documents), len(decoded.DrivingLicences))
	}
	wantDocs := []int{59, -12}
	for i, want := range wantDocs {
		if decoded.Documents[i].ExpiresInDays == nil {
			t.Errorf("document %d has no expires_in_days", i)
			continue
		}
		if *decoded.Documents[i].ExpiresInDays != want {
			t.Errorf("document %d expires_in_days = %d, want %d",
				i, *decoded.Documents[i].ExpiresInDays, want)
		}
	}
	if decoded.DrivingLicences[0].ExpiresInDays == nil {
		t.Errorf("driving licence has no expires_in_days")
	} else if *decoded.DrivingLicences[0].ExpiresInDays != 494 {
		t.Errorf("driving licence expires_in_days = %d, want 494",
			*decoded.DrivingLicences[0].ExpiresInDays)
	}
}

func TestVehiclesProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("vehicles", 200, taratest.Testdata(t, "vehicles.json"))

	got, err := callTool(t, personOp(fc), "vehicles", "")
	if err != nil {
		t.Fatalf("vehicles returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "vehicles", got,
		`{"vehicles":[`+
			`{"plate":"123ABC","brand":"Volvo","model":"V70","colour":"Blue","year":2005,`+
			`"category":"M1","category_text":"Sõiduauto","body":"Wagon","engine":"Diesel",`+
			`"engine_capacity":2400,"engine_power":120,"ownership":"OWNER",`+
			`"ownership_text":"Omanik","owner":"MARI MAASIKAS",`+
			`"address":"Synthetic 2, Tartu","stolen":false,"in_transfer":false},`+
			`{"plate":"456DEF","brand":"Toyota","model":"Avensis","colour":"Silver","year":2010,`+
			`"category":"M1","category_text":"Sõiduauto","body":"Sedan","engine":"Petrol",`+
			`"engine_capacity":1800,"engine_power":95,"ownership":"OWNER",`+
			`"ownership_text":"Omanik","owner":"MARI MAASIKAS",`+
			`"address":"Synthetic 2, Tartu","stolen":true,"in_transfer":true}]}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "vehicles", reqs, "userinfo", "vehicles")
	taratest.RequireNoQuery(t, "vehicles userinfo", reqs[0])
	if len(reqs[1].Query) != 1 || reqs[1].Query.Get("size") != "100" {
		t.Errorf("vehicles sent query %v, want size=100", reqs[1].Query)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("vehicles attempted %d refused request(s), want 0", n)
	}
}

func TestVehiclesFlags(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("vehicles", 200, taratest.Testdata(t, "vehicles.json"))

	got, err := callTool(t, personOp(fc), "vehicles", "")
	if err != nil {
		t.Fatalf("vehicles returned an error (code %q)", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("vehicles result does not marshal to JSON")
	}
	var decoded struct {
		Vehicles []struct {
			Stolen     *bool `json:"stolen"`
			InTransfer *bool `json:"in_transfer"`
		} `json:"vehicles"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("vehicles result is not the expected JSON object")
	}
	if len(decoded.Vehicles) != 2 {
		t.Fatalf("vehicles returned %d vehicle(s), want 2", len(decoded.Vehicles))
	}
	wantStolen := []bool{false, true}
	wantTransfer := []bool{false, true}
	for i, vehicle := range decoded.Vehicles {
		if vehicle.Stolen == nil {
			t.Errorf("vehicle %d has no stolen flag", i)
		} else if *vehicle.Stolen != wantStolen[i] {
			t.Errorf("vehicle %d stolen = %v, want %v", i, *vehicle.Stolen, wantStolen[i])
		}
		if vehicle.InTransfer == nil {
			t.Errorf("vehicle %d has no in_transfer flag", i)
		} else if *vehicle.InTransfer != wantTransfer[i] {
			t.Errorf("vehicle %d in_transfer = %v, want %v", i, *vehicle.InTransfer, wantTransfer[i])
		}
	}

	t.Run("a missing flag is left out", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("vehicles", 200, `[{"registryNumber":"123ABC"}]`)

		got, err := callTool(t, personOp(fc), "vehicles", "")
		if err != nil {
			t.Fatalf("vehicles returned an error (code %q)", tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("vehicles result does not marshal to JSON")
		}
		var decoded struct {
			Vehicles []map[string]json.RawMessage `json:"vehicles"`
		}
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("vehicles result is not the expected JSON object")
		}
		if len(decoded.Vehicles) != 1 {
			t.Fatalf("vehicles returned %d vehicle(s), want 1", len(decoded.Vehicles))
		}
		for _, key := range []string{"stolen", "in_transfer"} {
			if _, present := decoded.Vehicles[0][key]; present {
				t.Errorf("a missing %s field was kept", key)
			}
		}
	})
}

func TestRealEstateProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("properties", 200, taratest.Testdata(t, "properties.json"))

	got, err := callTool(t, personOp(fc), "real_estate", "")
	if err != nil {
		t.Fatalf("real_estate returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "real_estate", got,
		`{"properties":[{"number":1234567,`+
			`"cadastres":[{"number":"12345:678:9012","address":"Synthetic 3, Pärnu"}],`+
			`"link":"https://www.eesti.ee/synthetic/property/1234567"}]}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "real_estate", reqs, "userinfo", "properties")
	taratest.RequireNoQuery(t, "real_estate userinfo", reqs[0])
	if len(reqs[1].Query) != 1 || reqs[1].Query.Get("size") != "100" {
		t.Errorf("real_estate sent query %v, want size=100", reqs[1].Query)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("real_estate attempted %d refused request(s), want 0", n)
	}
}

func TestHealthInsuranceProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	healthInsuranceResponses(t, fc)

	got, err := callTool(t, personOp(fc), "health_insurance", "")
	if err != nil {
		t.Fatalf("health_insurance returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "health_insurance", got,
		`{"insured":true,"insured_text":"Kindlustatud","family_doctor":"ARST AAREPERA",`+
			`"family_doctor_code":"EE30001010099",`+
			`"european_card":{"number":"EH0000001","status":"NOT_VALID","status_text":"Kehtetu",`+
			`"valid_from":"2020-01-01","valid_to":"2023-01-01"},`+
			`"dental_benefit":{"type":"DENTAL","remaining":120.5,"total":300.0,`+
			`"currency":"EUR","from":"2026-01-01","to":"2026-12-31"},`+
			`"prosthetics_benefit":{"type":"PROSTHETICS","remaining":45.25,"total":100.0,`+
			`"currency":"EUR","from":"2026-01-01","to":"2026-12-31"},`+
			`"payout_account":{"type":"IBAN","account_number":"EE000000000000000000"},`+
			`"health_certificates":[{"type_text":"Tervisetõend","decision_text":"Otsus",`+
			`"status":"VALID","status_text":"Kehtiv","valid_from":"2025-01-01",`+
			`"valid_to":"2026-06-01","restrictions":["Piirang"]}],`+
			`"work_ability":{"scope":"FULL","from":"2025-01-01","to":"2026-01-01",`+
			`"until_pension_age":false,"partial_or_absent":true},`+
			`"unavailable":[]}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "health_insurance", reqs,
		"userinfo", "insurance", "ehic", "dental", "prosthetics", "payout_account",
		"health_certificates", "work_ability")
	for i := 1; i < len(reqs); i++ {
		taratest.RequireNoQuery(t, "health_insurance "+reqs[i].Endpoint, reqs[i])
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("health_insurance attempted %d refused request(s), want 0", n)
	}
}

// healthPartKeys are the result keys of each part of health_insurance.
var healthPartKeys = map[string][]string{
	"insurance":           {"insured", "insured_text", "family_doctor", "family_doctor_code"},
	"ehic":                {"european_card"},
	"dental":              {"dental_benefit"},
	"prosthetics":         {"prosthetics_benefit"},
	"payout_account":      {"payout_account"},
	"health_certificates": {"health_certificates"},
	"work_ability":        {"work_ability"},
}

// healthPartOrder is the order in which health_insurance asks for the parts.
var healthPartOrder = []string{
	"insurance", "ehic", "dental", "prosthetics", "payout_account",
	"health_certificates", "work_ability",
}

func TestHealthInsurancePartFails(t *testing.T) {
	for _, endpoint := range healthPartOrder {
		t.Run(endpoint+" 502", func(t *testing.T) {
			fc := newPersonToolClient(t)
			fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
			healthInsuranceResponses(t, fc)
			fc.On(endpoint, 502, `{"detail":"`+testMarker+`"}`)

			got, err := callTool(t, personOp(fc), "health_insurance", "")
			if err != nil {
				t.Fatalf("health_insurance failed although one part answered 502 (code %q)",
					tara.CodeOf(err))
			}
			encoded, marshalErr := json.Marshal(got)
			if marshalErr != nil {
				t.Fatalf("health_insurance result does not marshal to JSON")
			}
			if strings.Contains(string(encoded), testMarker) {
				t.Errorf("health_insurance result carries the failed part's body")
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("health_insurance result is not a JSON object")
			}
			if gotUnavailable := strings.TrimSpace(string(decoded["unavailable"])); gotUnavailable != `["`+endpoint+`"]` {
				t.Errorf("unavailable = %s, want [%s]", gotUnavailable, endpoint)
			}
			for _, key := range healthPartKeys[endpoint] {
				if _, present := decoded[key]; present {
					t.Errorf("failed part %s still returned %s", endpoint, key)
				}
			}
			for _, other := range healthPartOrder {
				if other == endpoint {
					continue
				}
				for _, key := range healthPartKeys[other] {
					if _, present := decoded[key]; !present {
						t.Errorf("part %s is missing %s", other, key)
					}
				}
			}
			if len(fc.Requests()) != 8 {
				t.Errorf("health_insurance made %d request(s), want 8", len(fc.Requests()))
			}
		})
	}

	t.Run("two parts are named in request order", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		healthInsuranceResponses(t, fc)
		fc.On("insurance", 502, "")
		fc.On("dental", 503, "")

		got, err := callTool(t, personOp(fc), "health_insurance", "")
		if err != nil {
			t.Fatalf("health_insurance failed although parts answered 502 and 503 (code %q)",
				tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("health_insurance result does not marshal to JSON")
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("health_insurance result is not a JSON object")
		}
		if gotUnavailable := strings.TrimSpace(string(decoded["unavailable"])); gotUnavailable != `["insurance","dental"]` {
			t.Errorf("unavailable = %s, want [insurance, dental]", gotUnavailable)
		}
	})
}

func TestHealthInsuranceExpired(t *testing.T) {
	cases := []struct {
		name         string
		endpoint     string
		status       int
		wantMaybe    bool
		wantRequests int
	}{
		{name: "insurance 403 is maybe expired", endpoint: "insurance", status: 403,
			wantMaybe: true, wantRequests: 2},
		{name: "ehic 401 is maybe expired", endpoint: "ehic", status: 401,
			wantMaybe: true, wantRequests: 3},
		{name: "dental 400 is upstream", endpoint: "dental", status: 400,
			wantMaybe: false, wantRequests: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newPersonToolClient(t)
			fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
			healthInsuranceResponses(t, fc)
			fc.On(tc.endpoint, tc.status, `{"detail":"`+testMarker+`"}`)

			got, err := callTool(t, personOp(fc), "health_insurance", "")
			if err == nil {
				t.Fatalf("health_insurance returned no error")
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("health_insurance error text carries the portal body")
			}
			if got != nil {
				t.Errorf("health_insurance returned a result together with an error")
			}
			if tc.wantMaybe {
				if !errors.Is(err, tara.ErrMaybeExpired) {
					t.Errorf("health_insurance error is not tara.ErrMaybeExpired (code %q)",
						tara.CodeOf(err))
				}
			} else {
				if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) {
					t.Errorf("health_insurance treated an upstream status as an expired session")
				}
				if code := tara.CodeOf(err); code != tara.CodeUpstream {
					t.Errorf("health_insurance error code = %q, want %q", code, tara.CodeUpstream)
				}
			}
			if n := len(fc.Requests()); n != tc.wantRequests {
				t.Errorf("health_insurance made %d request(s), want %d", n, tc.wantRequests)
			}
		})
	}
}

func TestHealthInsuranceUnreadablePart(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	healthInsuranceResponses(t, fc)
	fc.On("ehic", 200, "not json "+testMarker)

	got, err := callTool(t, personOp(fc), "health_insurance", "")
	if err == nil {
		t.Fatalf("health_insurance accepted an unreadable part")
	}
	if code := tara.CodeOf(err); code != tara.CodeUpstream {
		t.Errorf("health_insurance error code = %q, want %q", code, tara.CodeUpstream)
	}
	if strings.Contains(err.Error(), testMarker) {
		t.Errorf("health_insurance error text carries the portal body")
	}
	if got != nil {
		t.Errorf("health_insurance returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 3 {
		t.Errorf("health_insurance made %d request(s), want 3", n)
	}
}

func TestNotaryProjection(t *testing.T) {
	t.Run("empty array", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("notary", 200, taratest.Testdata(t, "notary.json"))

		got, err := callTool(t, personOp(fc), "notary", "")
		if err != nil {
			t.Fatalf("notary returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "notary", got, `{"transactions":[]}`)
		reqs := fc.Requests()
		requirePersonRequests(t, "notary", reqs, "userinfo", "notary")
		taratest.RequireNoQuery(t, "notary userinfo", reqs[0])
		taratest.RequireNoQuery(t, "notary", reqs[1])
	})

	t.Run("values unchanged", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("notary", 200,
			`[{"transactionNumber":"T-1","notaryName":"Synthetic Notary","amount":12.5}]`)

		got, err := callTool(t, personOp(fc), "notary", "")
		if err != nil {
			t.Fatalf("notary returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "notary", got,
			`{"transactions":[{"transactionNumber":"T-1","notaryName":"Synthetic Notary",`+
				`"amount":12.5}]}`)
	})
}

func TestSickLeaveProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("sick_leave", 200, taratest.Testdata(t, "sick_leave.json"))

	got, err := callTool(t, personOp(fc), "sick_leave", "")
	if err != nil {
		t.Fatalf("sick_leave returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "sick_leave", got, `{"certificates":[]}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "sick_leave", reqs, "userinfo", "sick_leave")
	taratest.RequireNoQuery(t, "sick_leave userinfo", reqs[0])
	if len(reqs[1].Query) != 3 {
		t.Fatalf("sick_leave sent %d query parameter(s), want 3", len(reqs[1].Query))
	}
	if got := reqs[1].Query.Get("fromDate"); got != "2025-01-01" {
		t.Errorf("sick_leave fromDate = %q, want %q", got, "2025-01-01")
	}
	if got := reqs[1].Query.Get("toDate"); got != "2026-01-01" {
		t.Errorf("sick_leave toDate = %q, want %q", got, "2026-01-01")
	}
	if got := reqs[1].Query.Get("size"); got != "100" {
		t.Errorf("sick_leave size = %q, want %q", got, "100")
	}

	t.Run("certificates are unchanged", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("sick_leave", 200,
			`[{"certificateNumber":"H-1","validFrom":"2025-03-01","validTo":"2025-03-10"}]`)

		got, err := callTool(t, personOp(fc), "sick_leave", "")
		if err != nil {
			t.Fatalf("sick_leave returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "sick_leave", got,
			`{"certificates":[{"certificateNumber":"H-1","validFrom":"2025-03-01",`+
				`"validTo":"2025-03-10"}]}`)
	})
}

func TestSickLeavePeriod(t *testing.T) {
	t.Run("defaults to the last 365 days in Tallinn", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("sick_leave", 200, taratest.Testdata(t, "sick_leave.json"))

		if _, err := callTool(t, personOp(fc), "sick_leave", ""); err != nil {
			t.Fatalf("sick_leave returned an error (code %q)", tara.CodeOf(err))
		}
		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("sick_leave made %d request(s), want 2", len(reqs))
		}
		query := reqs[1].Query
		if got := query.Get("fromDate"); got != "2025-01-01" {
			t.Errorf("sick_leave fromDate = %q, want %q", got, "2025-01-01")
		}
		if got := query.Get("toDate"); got != "2026-01-01" {
			t.Errorf("sick_leave toDate = %q, want %q", got, "2026-01-01")
		}
		if got := query.Get("size"); got != "100" {
			t.Errorf("sick_leave size = %q, want %q", got, "100")
		}
	})

	t.Run("explicit period", func(t *testing.T) {
		fc := newPersonToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("sick_leave", 200, taratest.Testdata(t, "sick_leave.json"))

		if _, err := callTool(t, personOp(fc), "sick_leave",
			`{"from":"2025-12-01","to":"2025-12-31"}`); err != nil {
			t.Fatalf("sick_leave returned an error (code %q)", tara.CodeOf(err))
		}
		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("sick_leave made %d request(s), want 2", len(reqs))
		}
		query := reqs[1].Query
		if got := query.Get("fromDate"); got != "2025-12-01" {
			t.Errorf("sick_leave fromDate = %q, want %q", got, "2025-12-01")
		}
		if got := query.Get("toDate"); got != "2025-12-31" {
			t.Errorf("sick_leave toDate = %q, want %q", got, "2025-12-31")
		}
		if got := query.Get("size"); got != "100" {
			t.Errorf("sick_leave size = %q, want %q", got, "100")
		}
	})

	badArgs := []struct {
		name string
		args string
	}{
		{name: "from malformed", args: `{"from":"2025-1-1"}`},
		{name: "from empty", args: `{"from":""}`},
		{name: "from impossible date", args: `{"from":"2025-02-30"}`},
		{name: "from not a string", args: `{"from":20251201}`},
		{name: "to malformed", args: `{"to":"20251231"}`},
		{name: "to empty", args: `{"to":""}`},
		{name: "to impossible date", args: `{"to":"2025-13-01"}`},
		{name: "from after to", args: `{"from":"2025-12-31","to":"2025-12-01"}`},
		{name: "unknown argument", args: `{"zz_unknown":1}`},
	}
	for _, tc := range badArgs {
		t.Run(tc.name, func(t *testing.T) {
			fc := newPersonToolClient(t)
			got, err := callTool(t, personOp(fc), "sick_leave", tc.args)
			if code := tara.CodeOf(err); code != tara.CodeBadRequest {
				t.Fatalf("sick_leave error code = %q, want %q", code, tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("sick_leave returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("sick_leave sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("sick_leave attempted %d refused request(s), want 0", n)
			}
		})
	}
}

func TestTaxDebtProjection(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("tax_debt", 200, taratest.Testdata(t, "tax_debt.json"))

	got, err := callTool(t, personOp(fc), "tax_debt", `{"date":"2025-12-15"}`)
	if err != nil {
		t.Fatalf("tax_debt returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "tax_debt", got,
		`{"answer":{"code":"500","message":"Maksuvõlg puudub"},`+
			`"query":{"code":"200","time":"2026-01-01T00:00:00"}}`)

	reqs := fc.Requests()
	requirePersonRequests(t, "tax_debt", reqs, "userinfo", "tax_debt")
	taratest.RequireNoQuery(t, "tax_debt userinfo", reqs[0])
	if len(reqs[1].Query) != 1 || reqs[1].Query.Get("date") != "2025-12-15" {
		t.Errorf("tax_debt sent query %v, want date=2025-12-15", reqs[1].Query)
	}
}

func TestTaxDebtDefaultsToToday(t *testing.T) {
	fc := newPersonToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("tax_debt", 200, taratest.Testdata(t, "tax_debt.json"))

	got, err := callTool(t, personOp(fc), "tax_debt", "")
	if err != nil {
		t.Fatalf("tax_debt returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "tax_debt", got,
		`{"answer":{"code":"500","message":"Maksuvõlg puudub"},`+
			`"query":{"code":"200","time":"2026-01-01T00:00:00"}}`)

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("tax_debt made %d request(s), want 2", len(reqs))
	}
	if len(reqs[1].Query) != 1 {
		t.Fatalf("tax_debt sent %d query parameter(s), want 1", len(reqs[1].Query))
	}
	if got := reqs[1].Query.Get("date"); got != "2026-01-01" {
		t.Errorf("tax_debt date = %q, want %q", got, "2026-01-01")
	}
}

func TestTaxDebtBadDate(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{name: "short month", args: `{"date":"2026-1-1"}`},
		{name: "empty", args: `{"date":""}`},
		{name: "no dashes", args: `{"date":"20260101"}`},
		{name: "impossible day", args: `{"date":"2026-02-30"}`},
		{name: "impossible month", args: `{"date":"2026-13-01"}`},
		{name: "not a string", args: `{"date":20260101}`},
		{name: "unknown argument", args: `{"zz_unknown":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newPersonToolClient(t)
			got, err := callTool(t, personOp(fc), "tax_debt", tc.args)
			if code := tara.CodeOf(err); code != tara.CodeBadRequest {
				t.Fatalf("tax_debt error code = %q, want %q", code, tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("tax_debt returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("tax_debt sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("tax_debt attempted %d refused request(s), want 0", n)
			}
		})
	}
}

func TestPersonToolsRefuseCompanySession(t *testing.T) {
	const wantText = "bad_request: eesti.ee is acting as a company in this session; " +
		"switch back to yourself on the portal"
	tools := []string{
		"person", "documents", "vehicles", "real_estate", "health_insurance",
		"notary", "sick_leave", "tax_debt",
	}
	for _, name := range tools {
		t.Run(name, func(t *testing.T) {
			fc := newPersonToolClient(t)
			fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.company.json"))

			got, err := callTool(t, personOp(fc), name, "")
			if err == nil {
				t.Fatalf("%s accepted a company session", name)
			}
			if code := tara.CodeOf(err); code != tara.CodeBadRequest {
				t.Errorf("%s error code = %q, want %q", name, code, tara.CodeBadRequest)
			}
			if err.Error() != wantText {
				t.Errorf("%s error text does not match the refusal message", name)
			}
			if got != nil {
				t.Errorf("%s returned a result together with an error", name)
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("%s made %d request(s), want 1", name, len(reqs))
			}
			if reqs[0].Endpoint != "userinfo" {
				t.Errorf("%s asked for %q, want %q", name, reqs[0].Endpoint, "userinfo")
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("%s attempted %d refused request(s), want 0", name, n)
			}
		})
	}
}

// TestPersonToolStatusMapping checks the status mapping of every data request
// of the personal page except health_insurance, whose failed parts are
// checked in its own tests.
func TestPersonToolStatusMapping(t *testing.T) {
	cases := []struct {
		name         string
		tool         string
		endpoint     string
		wantRequests int
	}{
		{name: "person", tool: "person", endpoint: "person", wantRequests: 2},
		{name: "documents", tool: "documents", endpoint: "documents", wantRequests: 2},
		{name: "licences", tool: "documents", endpoint: "licences", wantRequests: 3},
		{name: "vehicles", tool: "vehicles", endpoint: "vehicles", wantRequests: 2},
		{name: "properties", tool: "real_estate", endpoint: "properties", wantRequests: 2},
		{name: "notary", tool: "notary", endpoint: "notary", wantRequests: 2},
		{name: "sick_leave", tool: "sick_leave", endpoint: "sick_leave", wantRequests: 2},
		{name: "tax_debt", tool: "tax_debt", endpoint: "tax_debt", wantRequests: 2},
	}
	for _, tc := range cases {
		for _, status := range []int{401, 403, 400, 500} {
			name := tc.name + " " + httpStatusName(status)
			t.Run(name, func(t *testing.T) {
				fc := newPersonToolClient(t)
				personAllResponses(t, fc)
				fc.On(tc.endpoint, status, `{"detail":"`+testMarker+`"}`)

				got, err := callTool(t, personOp(fc), tc.tool, "")
				if err == nil {
					t.Fatalf("%s with status %d returned no error", tc.tool, status)
				}
				if strings.Contains(err.Error(), testMarker) {
					t.Errorf("%s error text carries the portal body", tc.tool)
				}
				if got != nil {
					t.Errorf("%s returned a result together with an error", tc.tool)
				}
				if status == 401 || status == 403 {
					if !errors.Is(err, tara.ErrMaybeExpired) {
						t.Errorf("%s with status %d is not tara.ErrMaybeExpired (code %q)",
							tc.tool, status, tara.CodeOf(err))
					}
				} else {
					if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) {
						t.Errorf("%s treated status %d as an expired session", tc.tool, status)
					}
					if code := tara.CodeOf(err); code != tara.CodeUpstream {
						t.Errorf("%s error code = %q, want %q", tc.tool, code, tara.CodeUpstream)
					}
				}
				if n := len(fc.Requests()); n != tc.wantRequests {
					t.Errorf("%s with status %d made %d request(s), want %d",
						tc.tool, status, n, tc.wantRequests)
				}
			})
		}
	}
}

func TestPersonToolUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name         string
		tool         string
		endpoint     string
		body         string
		wantRequests int
	}{
		{name: "person is not json", tool: "person", endpoint: "person",
			body: "not json " + testMarker, wantRequests: 2},
		{name: "documents is an object", tool: "documents", endpoint: "documents",
			body: `{}`, wantRequests: 2},
		{name: "licences is null", tool: "documents", endpoint: "licences",
			body: `null`, wantRequests: 3},
		{name: "vehicles is an object", tool: "vehicles", endpoint: "vehicles",
			body: `{}`, wantRequests: 2},
		{name: "properties is an object", tool: "real_estate", endpoint: "properties",
			body: `{}`, wantRequests: 2},
		{name: "notary is an object", tool: "notary", endpoint: "notary",
			body: `{}`, wantRequests: 2},
		{name: "sick leave is an object", tool: "sick_leave", endpoint: "sick_leave",
			body: `{}`, wantRequests: 2},
		{name: "tax debt is an array", tool: "tax_debt", endpoint: "tax_debt",
			body: `[]`, wantRequests: 2},
		{name: "health insurance part is an array", tool: "health_insurance",
			endpoint: "insurance", body: `[]`, wantRequests: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newPersonToolClient(t)
			personAllResponses(t, fc)
			fc.On(tc.endpoint, 200, tc.body)

			got, err := callTool(t, personOp(fc), tc.tool, "")
			if err == nil {
				t.Fatalf("%s accepted an unreadable answer", tc.tool)
			}
			if code := tara.CodeOf(err); code != tara.CodeUpstream {
				t.Errorf("%s error code = %q, want %q", tc.tool, code, tara.CodeUpstream)
			}
			if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) {
				t.Errorf("%s treated an unreadable answer as an expired session", tc.tool)
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("%s error text carries the portal body", tc.tool)
			}
			if got != nil {
				t.Errorf("%s returned a result together with an error", tc.tool)
			}
			if n := len(fc.Requests()); n != tc.wantRequests {
				t.Errorf("%s made %d request(s), want %d", tc.tool, n, tc.wantRequests)
			}
		})
	}
}

func TestNoWriteEndpoints(t *testing.T) {
	requirePersonEndpoints(t)
	svc := newTestService()
	var found []string
	for _, ep := range svc.Endpoints() {
		if ep.Method != "GET" || ep.StateChanging {
			found = append(found, ep.Name)
		}
	}
	if !reflect.DeepEqual(found, []string{"extend"}) {
		t.Errorf("non-GET-like endpoints = %v, want [extend]", found)
	}
}
