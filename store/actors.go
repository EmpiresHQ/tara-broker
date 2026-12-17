package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// ActorRow is one cached identity a principal may act as.
type ActorRow struct {
	ID, Name, Kind, Relation string
	Switchable               string // "yes", "no", "unknown"
	CheckedAt                int64
}

// ReplaceActors makes the cached list for (service, principalID) equal to rows,
// except that an existing row's Switchable and CheckedAt are kept when the
// incoming Switchable is "unknown". In the same transaction it merges every
// validated person row into the shared identity registry, using the incoming
// check time before that restore and deriving the role from the pinned
// principal and the exact personal code.
func (s *Store) ReplaceActors(service, principalID string, rows []ActorRow) error {
	return s.replaceActors(service, principalID, rows, false)
}

// ReplaceActorsResettingRefusals replaces the cached list like ReplaceActors,
// but in the same transaction treats a previously refused actor as unknown
// again when the incoming list still reports it as unknown. An explicit
// rediscovery uses it so a failed or stale discovery never clears a refusal
// before the fresh list is accepted.
func (s *Store) ReplaceActorsResettingRefusals(service, principalID string, rows []ActorRow) error {
	return s.replaceActors(service, principalID, rows, true)
}

// replaceActors is the shared transactional implementation of the two replace
// entry points. resetRefusals turns a stored "no" into the incoming "unknown".
func (s *Store) replaceActors(service, principalID string, rows []ActorRow, resetRefusals bool) error {
	if service == "" {
		return userError(errors.New("actor list has no service"))
	}
	if principalID == "" {
		return userError(errors.New("actor list has no principal"))
	}
	principalCode, _ := canonicalPersonCode(service, principalID)
	return s.write(func(tx *sql.Tx) error {
		if err := validateActorRows(rows); err != nil {
			return userError(err)
		}
		old, err := oldActorRows(tx, service, principalID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`DELETE FROM actors WHERE service = ? AND principal_id = ?`, service, principalID); err != nil {
			return err
		}
		for _, row := range rows {
			incomingAt := row.CheckedAt
			if row.Switchable == "unknown" {
				if prev, ok := old[row.ID]; ok && !(resetRefusals && prev.Switchable == "no") {
					row.Switchable = prev.Switchable
					row.CheckedAt = prev.CheckedAt
				}
			}
			if _, err := tx.Exec(
				`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
				 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
				service, principalID, row.ID, row.Name, row.Kind, row.Relation, row.Switchable, row.CheckedAt); err != nil {
				return err
			}
			if row.Kind != "person" || incomingAt < 0 {
				continue
			}
			code, ok := canonicalPersonCode(service, row.ID)
			if !ok {
				continue
			}
			role := roleRepresented
			if principalCode != "" && code == principalCode {
				role = rolePrincipal
			}
			if _, err := mergePerson(tx, service, role, code, row.Name, incomingAt); err != nil {
				return err
			}
		}
		return markRosterReadyTx(tx, service, principalID)
	})
}

// validateActorRows rejects rows the schema would refuse. The whole list is
// checked before anything is deleted, so a bad list leaves the cache unchanged.
func validateActorRows(rows []ActorRow) error {
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		switch row.Switchable {
		case "yes", "no", "unknown":
		default:
			return fmt.Errorf("switchable value %q is not one of yes, no, unknown", row.Switchable)
		}
		if seen[row.ID] {
			return fmt.Errorf("the replaced list contains a duplicate actor id")
		}
		seen[row.ID] = true
	}
	return nil
}

// ListActors returns the cached identities for (service, principalID), the
// principal itself first and then by name.
func (s *Store) ListActors(service, principalID string) ([]ActorRow, error) {
	var rows []ActorRow
	err := s.read(func(tx *sql.Tx) error {
		var err error
		rows, err = scanActorRows(tx,
			`SELECT id, name, kind, relation, switchable, checked_at FROM actors
			 WHERE service = ? AND principal_id = ?
			 ORDER BY (relation = 'SELF') DESC, name`,
			service, principalID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// SetSwitchable records whether a principal may switch to one identity. A
// value other than the three the schema allows is a caller error and never
// reaches the database.
func (s *Store) SetSwitchable(service, principalID, actorID, value string, at int64) error {
	switch value {
	case "yes", "no", "unknown":
	default:
		return fmt.Errorf("switchable value %q is not one of yes, no, unknown", value)
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE actors SET switchable = ?, checked_at = ?
			 WHERE service = ? AND principal_id = ? AND id = ?`,
			value, at, service, principalID, actorID)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// oldActorRows reads the current rows of a principal into a map by id.
func oldActorRows(tx *sql.Tx, service, principalID string) (map[string]ActorRow, error) {
	rows, err := scanActorRows(tx,
		`SELECT id, name, kind, relation, switchable, checked_at FROM actors
		 WHERE service = ? AND principal_id = ?`,
		service, principalID)
	if err != nil {
		return nil, err
	}
	old := make(map[string]ActorRow, len(rows))
	for _, row := range rows {
		old[row.ID] = row
	}
	return old, nil
}

// scanActorRows runs query and scans its rows.
func scanActorRows(tx *sql.Tx, query string, args ...any) ([]ActorRow, error) {
	res, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer res.Close()

	var rows []ActorRow
	for res.Next() {
		var row ActorRow
		if err := res.Scan(&row.ID, &row.Name, &row.Kind, &row.Relation, &row.Switchable, &row.CheckedAt); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, res.Err()
}
