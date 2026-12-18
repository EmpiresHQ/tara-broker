package store

import "database/sql"

// ServiceList holds the owner's display preferences and Unix timestamps from
// existing login and audit records. Viewing or favoriting never counts as use.
type ServiceList struct {
	Alphabetical bool
	Favorites    map[string]bool
	LastUsed     map[string]int64
}

func (s *Store) ServiceList() (ServiceList, error) {
	out := ServiceList{Favorites: make(map[string]bool), LastUsed: make(map[string]int64)}
	err := s.read(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM meta WHERE key='service_sort' AND value='name')`).Scan(&out.Alphabetical); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT name, MAX(favorite), MAX(at) FROM (
			SELECT name, favorite, 0 AS at FROM services
			UNION ALL SELECT service, 0, updated_at FROM principals
			UNION ALL SELECT service, 0, at FROM audit
				WHERE kind='call' AND outcome='ok' AND service <> ''
		) GROUP BY name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var favorite bool
			var at int64
			if err := rows.Scan(&name, &favorite, &at); err != nil {
				return err
			}
			out.Favorites[name], out.LastUsed[name] = favorite, at
		}
		return rows.Err()
	})
	if err != nil {
		return ServiceList{}, err
	}
	return out, nil
}

// ToggleServiceFavorite never changes whether the service is enabled.
func (s *Store) ToggleServiceFavorite(name string, at int64) error {
	return s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO services(name, favorite) VALUES(?, 1)
			ON CONFLICT(name) DO UPDATE SET favorite = 1 - favorite`, name); err != nil {
			return err
		}
		return insertAudit(tx, &AuditRow{At: at, Agent: "admin", Tool: "service-favorite", Service: name, Outcome: "ok"})
	})
}

// SetServiceSort remembers the display order for all owner sessions.
func (s *Store) SetServiceSort(alphabetical bool, at int64) error {
	order := "recent"
	if alphabetical {
		order = "name"
	}
	return s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('service_sort',?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, order); err != nil {
			return err
		}
		return insertAudit(tx, &AuditRow{At: at, Agent: "admin", Tool: "service-sort", Outcome: "ok"})
	})
}
