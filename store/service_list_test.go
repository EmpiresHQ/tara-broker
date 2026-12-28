package store

import (
	"database/sql"
	"testing"
)

func TestServiceListMigration(t *testing.T) {
	dir := legacyDir(t, 6, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO services(name,enabled) VALUES('alpha',1),('beta',0)`); err != nil {
			t.Fatal(err)
		}
	})
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ServiceList()
	if err != nil || metaValue(t, s, "schema_version") != "11" || list.Alphabetical || list.Favorites["alpha"] || list.Favorites["beta"] {
		t.Fatal("unexpected migrated preferences")
	}
	for _, name := range []string{"alpha", "beta", "new"} {
		if err := s.ToggleServiceFavorite(name, 10); err != nil {
			t.Fatal(err)
		}
		if on, err := s.ServiceEnabled(name); err != nil || on != (name == "alpha") {
			t.Error("favorite changed service enablement")
		}
	}
	if err := s.SetServiceSort(true, 11); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableService("alpha", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetServiceEnabled("alpha", true, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err = s.ServiceList()
	if err != nil || !list.Alphabetical || !list.Favorites["alpha"] || !list.Favorites["new"] || list.LastUsed["alpha"] != 0 {
		t.Fatal("preferences lost after reopen or changed activity")
	}
	if err := s.ToggleServiceFavorite("alpha", 12); err != nil {
		t.Fatal(err)
	}
	list, err = s.ServiceList()
	if err != nil || list.Favorites["alpha"] || !list.Favorites["beta"] {
		t.Fatal("unfavorite changed the wrong services")
	}
	rows, err := s.AuditList(0, 10)
	if err != nil || len(rows) != 5 || rows[0].Tool != "service-favorite" || rows[0].RequestedActor != "" || rows[0].VerifiedActor != "" {
		t.Error("unexpected preference audit")
	}
}
