package maanteeamet

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

type mntToolEnv struct {
	f   *mntFake
	svc *Service
	c   *tara.Core
	st  *store.Store
}

func newMntToolEnv(t *testing.T) *mntToolEnv {
	t.Helper()
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})
	c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
	t.Cleanup(func() {
		c.Close()
		_ = st.Close()
		f.clock.ClearWaiters()
	})
	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
	return &mntToolEnv{f: f, svc: svc, c: c, st: st}
}

func (e *mntToolEnv) call(t *testing.T, tool string) (any, error) {
	t.Helper()
	result, subject, err, ran := mntRunTool(t, e.c, e.svc, tool, `{}`)
	if !ran {
		t.Fatalf("%s did not reach its handler (error code %q)", tool, tara.CodeOf(err))
	}
	if subject.ID != testSubjectCode {
		t.Fatalf("%s reported subject %q, want the logged-in person", tool, subject.ID)
	}
	return result, err
}

func (e *mntToolEnv) requestsSince(mark int) []mntRecordedRequest {
	reqs := e.f.Requests()
	if mark > len(reqs) {
		mark = len(reqs)
	}
	return reqs[mark:]
}

func requireMenuReadRequests(t *testing.T, f *mntFake, reqs []mntRecordedRequest, targetPath, source string) {
	t.Helper()
	want := []struct{ method, path string }{
		{http.MethodGet, fakeMntPagePath},
		{http.MethodGet, fakeMntPagePath},
		{http.MethodPost, fakeMntPagePath},
		{http.MethodGet, targetPath},
	}
	if len(reqs) != len(want) {
		t.Fatalf("tool sent %d request(s), want %d (VerifySelf, main, navigation, target)", len(reqs), len(want))
	}
	for i, rec := range reqs {
		if rec.Origin != f.origin || rec.Method != want[i].method || rec.Path != want[i].path || rec.Query != "" {
			t.Fatalf("request %d = %s %s?%s, want %s %s without query",
				i, rec.Method, rec.Path, rec.Query, want[i].method, want[i].path)
		}
	}
	nav := reqs[2]
	if nav.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		nav.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatal("navigation POST did not carry the fixed JSF headers")
	}
	if got := f.NavigationSources(); len(got) != 1 || got[0] != source {
		t.Fatalf("navigation source = %v, want only %q", got, source)
	}
}

func fetchMntContentDirect(t *testing.T, f *mntFake, path string) string {
	t.Helper()
	cookies := f.latestCookies()
	req, err := http.NewRequest(http.MethodGet, f.origin+path, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Accept", acceptHTML)
	for name, value := range map[string]string{
		sessionCookie: cookies.JSessionID, clientCookie: cookies.ClientID,
		routeCookie: cookies.RouteID, cloudflareCookie: cookies.CFBM,
	} {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	resp, err := f.Transport().RoundTrip(req)
	if err != nil {
		t.Fatalf("direct content GET failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read direct content body: %v", err)
	}
	return string(body)
}

func TestReadToolsHappyPaths(t *testing.T) {
	t.Run("documents", func(t *testing.T) {
		env := newMntToolEnv(t)
		mark := len(env.f.Requests())
		result, err := env.call(t, "documents")
		if err != nil {
			t.Fatalf("documents error code %q", tara.CodeOf(err))
		}
		got, ok := result.(documentsResult)
		if !ok || len(got.Documents) != 1 {
			t.Fatalf("documents result = %#v", result)
		}
		doc := got.Documents[0]
		if doc.Kind != "Juhiluba" || doc.Number != "AB123456" || doc.Authority != "Transpordiamet" ||
			doc.BirthDate != "01.01.1980" || doc.ValidFrom != "02.02.2024" || doc.ValidUntil != "01.02.2034" ||
			doc.Category != "B" || doc.State != "Kehtiv" {
			t.Fatalf("document = %+v", doc)
		}
		if len(doc.Categories) != 2 || doc.Categories[0].Category != "B" ||
			doc.Categories[0].DateOrText != "02.02.2024" || doc.Categories[0].Text != "Kehtiv" ||
			doc.Categories[0].Restrictions != "–" || doc.Categories[1].Restrictions != "Kood 123" {
			t.Fatalf("categories = %+v", doc.Categories)
		}
		if len(doc.Notes) != 1 || doc.Notes[0].Label != "10." || doc.Notes[0].Text != "Kood 78" {
			t.Fatalf("notes = %+v, want only the non-empty licence note", doc.Notes)
		}
		requireMenuReadRequests(t, env.f, env.requestsSince(mark), fakeMntDocumentsPath, "menuForm:documentsLink")
	})

	t.Run("vehicles", func(t *testing.T) {
		env := newMntToolEnv(t)
		mark := len(env.f.Requests())
		result, err := env.call(t, "vehicles")
		if err != nil {
			t.Fatalf("vehicles error code %q", tara.CodeOf(err))
		}
		got, ok := result.(vehiclesResult)
		if !ok || len(got.Vehicles) != 1 {
			t.Fatalf("vehicles result = %#v", result)
		}
		v := got.Vehicles[0]
		if v.Plate != "123ABC" || v.Status != "Registreeritud" ||
			len(v.Details) != 2 || v.Details[0] != "Näidismark Näidismudel" || v.Details[1] != "WVWZZZ00000000001" ||
			v.FirstRegistration != "01.01.2020" || v.Category != "M1" || v.BodyName != "Luukpära" ||
			v.BodyColor != "Valge" || v.Engine != "1984 cm3" || v.EnginePower != "140 kW" ||
			v.Fuel != "Bensiin" || v.Transmission != "Automaat" || v.Drive != "Esivedu" ||
			v.RegistrationCertificate != "AB123456" || v.RegistrationFee != "Tasutud" ||
			len(v.Notices) != 1 || v.Notices[0] != "Kehtiv ülevaatus" {
			t.Fatalf("vehicle = %+v", v)
		}
		encoded, _ := json.Marshal(got)
		for _, forbidden := range []string{`"vin":`, `"model":`, `"make":`} {
			if strings.Contains(string(encoded), forbidden) {
				t.Fatalf("vehicle result assigned a guessed meaning %s: %s", forbidden, encoded)
			}
		}
		requireMenuReadRequests(t, env.f, env.requestsSince(mark), fakeMntVehiclesPath, "menuForm:vehiclesLink")
	})

	t.Run("state fees", func(t *testing.T) {
		env := newMntToolEnv(t)
		mark := len(env.f.Requests())
		result, err := env.call(t, "state_fees")
		if err != nil {
			t.Fatalf("state_fees error code %q", tara.CodeOf(err))
		}
		got, ok := result.(stateFeesResult)
		if !ok || got.Balance != "9,99 €" || !got.Complete || len(got.Fees) != 2 {
			t.Fatalf("state fees result = %#v", result)
		}
		if got.Fees[0].Date != "01.02.2026" || got.Fees[0].PaymentNumber != "M-1001" ||
			got.Fees[0].Amount != "20,00 €" || got.Fees[0].Remaining != "9,99 €" ||
			got.Fees[1].Remaining != "-10,01 €" {
			t.Fatalf("fee rows = %+v", got.Fees)
		}
		encoded, _ := json.Marshal(got)
		if strings.Contains(string(encoded), testSubjectName) {
			t.Fatal("state fees result repeated the balance label name")
		}
		for _, forbidden := range []string{"Vaata", "vaata.jsf"} {
			if strings.Contains(string(encoded), forbidden) {
				t.Fatalf("state fees result leaked the row action link %q: %s", forbidden, encoded)
			}
		}
		requireMenuReadRequests(t, env.f, env.requestsSince(mark), fakeMntFeesPath, "menuForm:feesLink")
	})
}

func TestVehiclesFalseEmptyAndTrulyEmpty(t *testing.T) {
	t.Run("direct GET lies but the menu click reads vehicles", func(t *testing.T) {
		env := newMntToolEnv(t)
		direct := fetchMntContentDirect(t, env.f, fakeMntVehiclesPath)
		if !strings.Contains(direct, "Ühtegi kirjet ei leitud.") || strings.Contains(direct, "123ABC") {
			t.Fatal("the fake direct vehicle page is not the measured false empty page")
		}
		mark := len(env.f.Requests())
		result, err := env.call(t, "vehicles")
		if err != nil {
			t.Fatalf("vehicles error code %q", tara.CodeOf(err))
		}
		got := result.(vehiclesResult)
		if len(got.Vehicles) != 1 || got.Vehicles[0].Plate != "123ABC" {
			t.Fatalf("vehicles through the menu = %+v, want the one vehicle", got.Vehicles)
		}
		reqs := env.requestsSince(mark)
		posts := 0
		getAt := -1
		for i, rec := range reqs {
			if rec.Method == http.MethodPost && rec.Path == fakeMntPagePath {
				posts++
			}
			if rec.Method == http.MethodGet && rec.Path == fakeMntVehiclesPath && getAt < 0 {
				getAt = i
			}
		}
		if posts != 1 || getAt < 0 {
			t.Fatalf("requests = %+v, want one navigation POST before the vehicle GET", reqs)
		}
		for i, rec := range reqs {
			if rec.Method == http.MethodPost && rec.Path == fakeMntPagePath && i > getAt {
				t.Fatal("the vehicle page was fetched before the menu POST")
			}
		}
	})

	t.Run("truly empty after the click", func(t *testing.T) {
		env := newMntToolEnv(t)
		env.f.SetContentMode(t, "empty_vehicles")
		mark := len(env.f.Requests())
		result, err := env.call(t, "vehicles")
		if err != nil {
			t.Fatalf("empty vehicles error code %q", tara.CodeOf(err))
		}
		got, ok := result.(vehiclesResult)
		if !ok || got.Vehicles == nil || len(got.Vehicles) != 0 {
			t.Fatalf("empty vehicles result = %#v, want an empty slice", result)
		}
		requireMenuReadRequests(t, env.f, env.requestsSince(mark), fakeMntVehiclesPath, "menuForm:vehiclesLink")
	})

	t.Run("different vehicle type has optional rows", func(t *testing.T) {
		env := newMntToolEnv(t)
		env.f.SetContentMode(t, "trailer")
		result, err := env.call(t, "vehicles")
		if err != nil {
			t.Fatalf("trailer error code %q", tara.CodeOf(err))
		}
		got := result.(vehiclesResult)
		if len(got.Vehicles) != 1 {
			t.Fatalf("trailer result = %+v", got)
		}
		v := got.Vehicles[0]
		if v.Plate != "T123456" || v.Category != "O2" || v.BodyName != "Haagis" ||
			v.BodyColor != "Hall" || v.FirstRegistration != "03.03.2021" ||
			v.RegistrationCertificate != "CD654321" || v.RegistrationFee != "Tasutud" ||
			v.Engine != "" || v.Fuel != "" || v.Transmission != "" || v.Drive != "" ||
			len(v.Details) != 2 || v.Details[0] != "Näidishaagis" || len(v.Notices) != 0 {
			t.Fatalf("trailer = %+v", v)
		}
	})
}

func TestUnrecognizedContentIsNotEmpty(t *testing.T) {
	t.Run("documents identity-only page", func(t *testing.T) {
		body := fakeContentIdentityHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode)
		if _, err := parseDocuments([]byte(body)); err == nil || err.Error() != "upstream_failure: unreadable answer" {
			t.Fatalf("identity-only documents page error = %v, want unreadable answer", err)
		}
	})

	for _, mode := range []string{"identity_only_documents", "missing_category_table", "mixed_category_row", "footer_only_documents"} {
		t.Run("documents "+mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, mode)
			result, err := env.call(t, "documents")
			if err == nil || err.Error() != "upstream_failure: unreadable answer" {
				t.Fatalf("documents %s error = %v, want unreadable answer", mode, err)
			}
			if result != nil {
				t.Fatal("an unrecognized documents page returned data")
			}
		})
	}

	for _, mode := range []string{"mixed_vehicle", "vehicle_error_no_marker"} {
		t.Run("vehicles "+mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, mode)
			result, err := env.call(t, "vehicles")
			if err == nil || err.Error() != "upstream_failure: unreadable answer" {
				t.Fatalf("vehicles %s error = %v, want unreadable answer", mode, err)
			}
			if result != nil {
				t.Fatal("an unrecognized vehicles page returned data")
			}
		})
	}
}

func TestMenuRefusalsSendNoPost(t *testing.T) {
	for _, mode := range []string{
		"duplicate", "missing", "changed",
		"hidden_duplicate", "hidden_override_source", "hidden_override_id",
		"source_mismatch", "duplicate_source_field",
	} {
		t.Run(mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetMenuMode(t, mode)
			mark := len(env.f.Requests())
			result, err := env.call(t, "documents")
			if err == nil || tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: unreadable answer" {
				t.Fatalf("documents error = %v, want fixed unreadable answer", err)
			}
			if result != nil {
				t.Fatal("a refused menu returned data")
			}
			reqs := env.requestsSince(mark)
			for _, rec := range reqs {
				if rec.Method != http.MethodGet || rec.Path != fakeMntPagePath {
					t.Fatalf("refused menu sent %s %s, want only main page GETs", rec.Method, rec.Path)
				}
			}
			if len(env.f.NavigationSources()) != 0 {
				t.Fatalf("refused menu sent navigation sources %v, want none", env.f.NavigationSources())
			}
		})
	}
}

func TestNavigationReplyValidationRefusesEarly(t *testing.T) {
	for _, mode := range []string{"foreign_redirect", "mismatch_redirect", "other_query_redirect", "extra_query_redirect", "bad_xml", "no_redirect"} {
		t.Run(mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetNavMode(t, mode)
			mark := len(env.f.Requests())
			result, err := env.call(t, "documents")
			if err == nil || tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("documents error = %v, want upstream refusal", err)
			}
			if result != nil {
				t.Fatal("a bad navigation reply returned data")
			}
			reqs := env.requestsSince(mark)
			posts := 0
			for _, rec := range reqs {
				switch {
				case rec.Method == http.MethodPost && rec.Path == fakeMntPagePath:
					posts++
				case rec.Method == http.MethodGet && rec.Path == fakeMntPagePath:
				default:
					t.Fatalf("bad navigation reply followed a further request %s %s", rec.Method, rec.Path)
				}
			}
			if posts != 1 {
				t.Fatalf("navigation POST count = %d, want 1", posts)
			}
		})
	}
}

func TestNavigationReplyValidationQuery(t *testing.T) {
	origin := fakeMntOrigin
	path := fakeMntDocumentsPath
	reply := func(raw string) []byte {
		return []byte(`<partial-response><redirect url="` + strings.ReplaceAll(raw, "&", "&amp;") + `"/></partial-response>`)
	}
	for _, raw := range []string{
		path,
		origin + path,
		path + "?lang=et",
		origin + path + "?lang=et",
	} {
		if err := validateNavigationReply(reply(raw), origin, path); err != nil {
			t.Errorf("validateNavigationReply(%q) = %v, want accepted", raw, err)
		}
	}
	for _, raw := range []string{
		path + "?lang=ru",
		path + "?lang=et&extra=1",
		path + "?lang=et&lang=et",
		path + "?",
		path + "?lang=et#top",
		origin + fakeMntVehiclesPath + "?lang=et",
		"https://evil.test" + path + "?lang=et",
		"http://eteenindus.mnt.test" + path + "?lang=et",
	} {
		if err := validateNavigationReply(reply(raw), origin, path); err == nil {
			t.Errorf("validateNavigationReply(%q) accepted an unexpected redirect", raw)
		}
	}
}

func TestContentIdentityChecks(t *testing.T) {
	for _, tool := range []struct{ name, target string }{
		{"documents", fakeMntDocumentsPath},
		{"vehicles", fakeMntVehiclesPath},
		{"state_fees", fakeMntFeesPath},
	} {
		t.Run(tool.name+"/changed person", func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, "changed_person")
			mark := len(env.f.Requests())
			result, err := env.call(t, tool.name)
			if err == nil || tara.CodeOf(err) != tara.CodeActorRefused {
				t.Fatalf("%s changed-person error = %v, want actor_refused", tool.name, err)
			}
			if result != nil {
				t.Fatal("a changed person returned data")
			}
			requireMenuReadRequests(t, env.f, env.requestsSince(mark), tool.target,
				map[string]string{"documents": "menuForm:documentsLink", "vehicles": "menuForm:vehiclesLink", "state_fees": "menuForm:feesLink"}[tool.name])
		})
		t.Run(tool.name+"/company role", func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, "company_role")
			result, err := env.call(t, tool.name)
			if err == nil || tara.CodeOf(err) != tara.CodeActorRefused {
				t.Fatalf("%s company-role error = %v, want actor_refused", tool.name, err)
			}
			if result != nil {
				t.Fatal("a company role returned data")
			}
		})
	}

	t.Run("main page changed person is refused before navigation", func(t *testing.T) {
		env := newMntToolEnv(t)
		env.f.SetPageMode(t, "changed_person")
		mark := len(env.f.Requests())
		result, _, err, ran := mntRunTool(t, env.c, env.svc, "vehicles", `{}`)
		if err == nil {
			t.Fatal("main changed-person call succeeded")
		}
		if result != nil || ran {
			t.Fatal("a changed main-page person reached the handler or returned data")
		}
		for _, rec := range env.requestsSince(mark) {
			if rec.Method != http.MethodGet || rec.Path != fakeMntPagePath {
				t.Fatalf("changed main-page person sent %s %s, want no POST or content GET", rec.Method, rec.Path)
			}
		}
		if len(env.f.NavigationSources()) != 0 {
			t.Fatal("changed main-page person sent a navigation POST")
		}
	})
}

func TestBalanceAndFeeCompleteness(t *testing.T) {
	t.Run("missing balance is unreadable", func(t *testing.T) {
		env := newMntToolEnv(t)
		env.f.SetContentMode(t, "missing_balance")
		result, err := env.call(t, "state_fees")
		if err == nil || err.Error() != "upstream_failure: unreadable answer" {
			t.Fatalf("missing balance error = %v, want unreadable answer", err)
		}
		if result != nil {
			t.Fatal("missing balance returned data")
		}
	})

	for _, mode := range []string{
		"fees_incomplete_more", "fees_incomplete_missing_script", "fees_incomplete_mismatch",
		"fees_adjacent_before", "fees_missing_paginator_next",
	} {
		t.Run(mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, mode)
			result, err := env.call(t, "state_fees")
			if err != nil {
				t.Fatalf("state_fees error code %q", tara.CodeOf(err))
			}
			got, ok := result.(stateFeesResult)
			if !ok || got.Complete || got.Balance != "9,99 €" || len(got.Fees) != 2 {
				t.Fatalf("state fees result = %#v, want incomplete with the balance and two rows", result)
			}
		})
	}

	t.Run("fees_adjacent_after", func(t *testing.T) {
		env := newMntToolEnv(t)
		env.f.SetContentMode(t, "fees_adjacent_after")
		result, err := env.call(t, "state_fees")
		if err != nil {
			t.Fatalf("state_fees error code %q", tara.CodeOf(err))
		}
		got, ok := result.(stateFeesResult)
		if !ok || !got.Complete || got.Balance != "9,99 €" || len(got.Fees) != 2 {
			t.Fatalf("state fees result = %#v, want complete with the fees widget's own counts", result)
		}
	})

	for _, mode := range []string{"bad_balance_double_comma", "bad_balance_two_amounts"} {
		t.Run(mode, func(t *testing.T) {
			env := newMntToolEnv(t)
			env.f.SetContentMode(t, mode)
			result, err := env.call(t, "state_fees")
			if err == nil || err.Error() != "upstream_failure: unreadable answer" {
				t.Fatalf("state_fees %s error = %v, want unreadable answer", mode, err)
			}
			if result != nil {
				t.Fatal("a malformed balance returned data")
			}
		})
	}

	t.Run("missing expected labels refuse every page", func(t *testing.T) {
		for _, tool := range []string{"documents", "vehicles", "state_fees"} {
			t.Run(tool, func(t *testing.T) {
				env := newMntToolEnv(t)
				env.f.SetContentMode(t, "missing_label")
				result, err := env.call(t, tool)
				if err == nil || err.Error() != "upstream_failure: unreadable answer" {
					t.Fatalf("%s missing-label error = %v, want unreadable answer", tool, err)
				}
				if result != nil {
					t.Fatal("a missing expected label returned data")
				}
			})
		}
	})
}

func TestNoUnrelatedOrPagingRequest(t *testing.T) {
	env := newMntToolEnv(t)
	mark := len(env.f.Requests())
	for _, tool := range []string{"documents", "vehicles", "state_fees"} {
		if _, err := env.call(t, tool); err != nil {
			t.Fatalf("%s error code %q", tool, tara.CodeOf(err))
		}
	}
	allowedPaths := map[string]bool{
		fakeMntPagePath: true, fakeMntDocumentsPath: true,
		fakeMntVehiclesPath: true, fakeMntFeesPath: true,
	}
	for _, rec := range env.requestsSince(mark) {
		if rec.Origin != env.f.origin || rec.Query != "" || !allowedPaths[rec.Path] {
			t.Fatalf("tool sent an undeclared request %s %s?%s", rec.Method, rec.Path, rec.Query)
		}
		if rec.Method != http.MethodGet && !(rec.Method == http.MethodPost && rec.Path == fakeMntPagePath) {
			t.Fatalf("tool sent an undeclared method %s %s", rec.Method, rec.Path)
		}
	}
	sources := env.f.NavigationSources()
	wantSources := []string{"menuForm:documentsLink", "menuForm:vehiclesLink", "menuForm:feesLink"}
	if len(sources) != len(wantSources) {
		t.Fatalf("navigation sources = %v, want %v", sources, wantSources)
	}
	for i := range wantSources {
		if sources[i] != wantSources[i] {
			t.Fatalf("navigation sources = %v, want %v", sources, wantSources)
		}
	}
	for _, source := range sources {
		if source == "menuForm:unrelatedLink" {
			t.Fatal("an unrelated action sharing the navigation URL was selected")
		}
	}
}

func TestNavigationBodyValidator(t *testing.T) {
	valid := url.Values{
		viewStateField:           {fakeViewState},
		sourceField:              {"menuForm:documentsLink"},
		ajaxField:                {"true"},
		executeField:             {"@all"},
		"menuForm:documentsLink": {"menuForm:documentsLink"},
	}
	if err := validateNavigationBody([]byte(valid.Encode())); err != nil {
		t.Fatalf("valid navigation body refused: %v", err)
	}
	cases := map[string]func(url.Values){
		"missing ViewState": func(v url.Values) { v.Del(viewStateField) },
		"source mismatch":   func(v url.Values) { v.Set(sourceField, "menuForm:otherLink") },
		"missing id pair":   func(v url.Values) { v.Del("menuForm:documentsLink") },
		"wrong ajax":        func(v url.Values) { v.Set(ajaxField, "false") },
		"wrong execute":     func(v url.Values) { v.Set(executeField, "@none") },
		"duplicate field":   func(v url.Values) { v.Add(viewStateField, "second") },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			values := url.Values{}
			for k, vs := range valid {
				for _, v := range vs {
					values.Add(k, v)
				}
			}
			spoil(values)
			if err := validateNavigationBody([]byte(values.Encode())); err == nil {
				t.Fatal("malformed navigation body accepted")
			}
		})
	}
}

func TestLabelledRowsNestedLabelAndDuplicate(t *testing.T) {
	findContainer := func(t *testing.T, body string) *html.Node {
		t.Helper()
		root, err := parseHTML([]byte(body))
		if err != nil {
			t.Fatalf("parseHTML: %v", err)
		}
		nodes := findElements(root, func(n *html.Node) bool {
			return isTag(n, "div") && hasClass(n, "rows")
		})
		if len(nodes) != 1 {
			t.Fatalf("found %d row container(s), want 1", len(nodes))
		}
		return nodes[0]
	}

	t.Run("nested label is one row", func(t *testing.T) {
		container := findContainer(t, `<div class="rows"><p><strong>Sünniaeg:</strong> 01.01.1980</p></div>`)
		rows, err := labelledRows(container, []string{"Sünniaeg:"})
		if err != nil {
			t.Fatalf("labelledRows: %v", err)
		}
		if rows["Sünniaeg:"] != "01.01.1980" {
			t.Fatalf("rows = %v, want the nested label value once", rows)
		}
	})

	t.Run("genuinely duplicated row is refused", func(t *testing.T) {
		container := findContainer(t, `<div class="rows">`+
			`<p><strong>Sünniaeg:</strong> 01.01.1980</p>`+
			`<p><strong>Sünniaeg:</strong> 02.02.1981</p></div>`)
		if _, err := labelledRows(container, []string{"Sünniaeg:"}); err == nil ||
			err.Error() != "upstream_failure: unreadable answer" {
			t.Fatalf("duplicate row error = %v, want unreadable answer", err)
		}
	})
}

func TestValidAmountText(t *testing.T) {
	valid := []string{"9,99 €", "0,00 €", "1 234,56 €", "1234,56 €", "-10,01 €"}
	for _, amount := range valid {
		if !validAmountText(amount) {
			t.Errorf("validAmountText(%q) = false, want true", amount)
		}
	}
	invalid := []string{"", "9,,99 €", "9,99 € 10,00 €", "9,99€", ",99 €", "9,9 €", "abc €", "9,99 euro €"}
	for _, amount := range invalid {
		if validAmountText(amount) {
			t.Errorf("validAmountText(%q) = true, want false", amount)
		}
	}
}
