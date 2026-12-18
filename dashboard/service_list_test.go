package dashboard

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func TestServiceListPreferences(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "first", Title: "Zulu", State: tara.StateNotConnected},
		taratest.FakeService{Name: "second", Title: "Alpha", State: tara.StateNotConnected},
		taratest.FakeService{Name: "third", Title: "Bravo", State: tara.StateNotConnected},
		taratest.FakeService{Name: "fourth", Title: "Delta", State: tara.StateDisabled},
	)
	fx := openTokensFixtureOver(t, dir, broker)
	for _, path := range []string{"/services/third/favorite", "/services/sort"} {
		if rec := fx.send(t, http.MethodPost, path, url.Values{"sort": {"name"}}); rec.Code != http.StatusForbidden {
			t.Error("preference POST accepted without CSRF")
		}
	}
	post := func(path string, code int, order string) {
		t.Helper()
		rec := fx.send(t, http.MethodPost, path, url.Values{"csrf": {fx.csrfToken(t)}, "sort": {order}})
		if rec.Code != code {
			t.Errorf("%s returned %d, want %d", path, rec.Code, code)
		}
	}
	check := func(want ...string) {
		t.Helper()
		page := fx.getServicesPage(t)
		for _, name := range want {
			_, rest, ok := strings.Cut(page, `action="/services/`+name+`/favorite"`)
			if !ok {
				t.Fatalf("wrong order, expected %v", want)
			}
			page = rest
		}
	}
	for _, row := range []store.AuditRow{
		{At: 10, Service: "second", Kind: "call", Agent: "demo", Outcome: "ok"},
		{At: 20, Service: "third", Kind: "call", Agent: "demo", Outcome: "ok"},
		{At: 40, Service: "second", Kind: "call", Agent: "demo", Outcome: "failed"},
	} {
		if err := fx.store.AuditEvent(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.store.SaveLogin(store.Principal{ID: "owner"}, store.Session{Service: "first", CreatedAt: 30, RefreshedAt: 30, ExpiresAt: 60, UserAgent: "test"}); err != nil {
		t.Fatal(err)
	}
	check("first", "third", "second", "fourth")
	post("/services/sort", 400, "bad")
	post("/services/unknown/favorite", 404, "")
	post("/services/third/favorite", 303, "")
	check("third", "first", "second", "fourth")
	post("/services/sort", 303, "name")
	if err := fx.store.Close(); err != nil {
		t.Fatal(err)
	}
	fx = openTokensFixtureOver(t, dir, broker)
	check("third", "second", "first", "fourth")
	page := fx.getServicesPage(t)
	for _, want := range []string{"Favorites", `aria-pressed="true" aria-label="Favorite Bravo"`, `data-service-search`, `data-catalog-search`, `data-search="Alpha second"`} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s", want)
		}
	}
	post("/services/third/favorite", 303, "")
	check("second", "third", "first", "fourth")
	post("/services/sort", 303, "recent")
	check("first", "third", "second", "fourth")
}

func TestServiceIdentityCountsAndDisclosure(t *testing.T) {
	fx := newTokensFixture(t)
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm"}
		st.ExpiresAt = testStart.Add(time.Hour)
	})
	grant := store.Grant{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal}
	seedToken(t, fx.store, "one", grant)
	seedToken(t, fx.store, "two", grant)
	grant.ActorID = tokenChild
	revoked, _ := seedToken(t, fx.store, "old", grant)
	if err := fx.store.RevokeToken(revoked.ID, testStart.Unix(), nil); err != nil {
		t.Fatal(err)
	}
	grant.PrincipalID = "previous"
	seedToken(t, fx.store, "other", grant)
	page := fx.getServicesPage(t)
	row, panel, ok := strings.Cut(page, `class="service-details" id="details-health" hidden`)
	if !ok || !strings.Contains(row, `aria-expanded="false" aria-controls="details-health"`) || !strings.Contains(row, "2 identities · 1 granted") {
		t.Fatal("missing collapsed identity summary")
	}
	if strings.Contains(row, "Jaan Tamm") || strings.Contains(row, "/rediscover") {
		t.Error("identity details or rediscover visible on collapsed row")
	}
	_, below, ok := strings.Cut(panel, "</table>")
	if !ok || !strings.Contains(panel, "Jaan Tamm") || !strings.Contains(below, `action="/services/health/rediscover"`) {
		t.Error("missing identity list or rediscover below it")
	}
}
