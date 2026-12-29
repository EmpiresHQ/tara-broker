package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// auditRefCutoffKey is the meta key holding the highest audit row id that
// predates the first reference write. Rows above it are reference rows.
const auditRefCutoffKey = "audit_ref_cutoff"

// ensureAuditRefCutoff records the historical audit id cutoff once, inside the
// caller's transaction, before the first row is written with references. A row
// inserted afterwards gets a higher id; every older row stays historical.
func ensureAuditRefCutoff(tx *sql.Tx) error {
	var value string
	err := tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, auditRefCutoffKey).Scan(&value)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var maxID int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM audit`).Scan(&maxID); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)`,
		auditRefCutoffKey, strconv.FormatInt(maxID, 10))
	return err
}

// AuditBegin inserts an open row: the kind is "call", the outcome is
// "pending" and finished_at is NULL, whatever the caller put in r. It returns
// the id of the row.
func (s *Store) AuditBegin(r AuditRow) (int64, error) {
	var id int64
	err := s.write(func(tx *sql.Tx) error {
		if err := ensureAuditRefCutoff(tx); err != nil {
			return err
		}
		requested, err := auditActorValue(tx, "call", r.Service, r.Tool, true, r.RequestedActor)
		if err != nil {
			return err
		}
		verified, err := auditActorValue(tx, "call", r.Service, r.Tool, false, r.VerifiedActor)
		if err != nil {
			return err
		}
		res, err := tx.Exec(
			`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
			 VALUES(?, 'call', ?, ?, ?, ?, ?, 'pending', NULL)`,
			r.At, r.Agent, r.Service, r.Tool, requested, verified)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// AuditAction records one fixed action word on a still-pending row. An empty,
// overlong or malformed word is rejected before the update; a row that is
// already finished, or an id with no row, is ErrNotFound and changes nothing.
func (s *Store) AuditAction(id int64, action string) error {
	if !validAuditAction(action) {
		return userError(errors.New("audit action is not a fixed word"))
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE audit SET action = ? WHERE id = ? AND outcome = 'pending'`, action, id)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// validAuditAction reports whether action is one fixed word: lower-case ASCII
// letters with single underscores between parts, at most 32 bytes. No digits,
// spaces or other characters can carry an argument, code or confirmation id.
func validAuditAction(action string) bool {
	if len(action) < 1 || len(action) > 32 || action[len(action)-1] == '_' {
		return false
	}
	for i := 0; i < len(action); i++ {
		c := action[i]
		if c >= 'a' && c <= 'z' {
			continue
		}
		if c == '_' && i > 0 && action[i-1] != '_' {
			continue
		}
		return false
	}
	return true
}

// AuditFinish closes a row that is still pending. An outcome that is empty or
// still "pending" finishes nothing and is rejected before the update; a row
// that is already finished, or an id with no row, is ErrNotFound and changes
// nothing.
func (s *Store) AuditFinish(id int64, outcome, verifiedActor string, at int64) error {
	if err := validateFinishedOutcome(outcome); err != nil {
		return userError(err)
	}
	return s.write(func(tx *sql.Tx) error {
		if err := ensureAuditRefCutoff(tx); err != nil {
			return err
		}
		var kind, service, tool, current string
		err := tx.QueryRow(
			`SELECT kind, service, tool, outcome FROM audit WHERE id = ?`, id).
			Scan(&kind, &service, &tool, &current)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && current != "pending") {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		verified, err := auditActorValue(tx, kind, service, tool, false, verifiedActor)
		if err != nil {
			return err
		}
		res, err := tx.Exec(
			`UPDATE audit SET outcome = ?, verified_actor = ?, finished_at = ?
			 WHERE id = ? AND outcome = 'pending'`,
			outcome, verified, at, id)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// AuditEvent inserts one finished row of any kind. An outcome that is empty or
// still "pending" is rejected: the row would claim to be open while it has a
// finish time.
func (s *Store) AuditEvent(r AuditRow) error {
	if err := validateAuditEvent(r); err != nil {
		return userError(err)
	}
	return s.write(func(tx *sql.Tx) error {
		if err := ensureAuditRefCutoff(tx); err != nil {
			return err
		}
		requested, err := auditActorValue(tx, r.Kind, r.Service, r.Tool, true, r.RequestedActor)
		if err != nil {
			return err
		}
		verified, err := auditActorValue(tx, r.Kind, r.Service, r.Tool, false, r.VerifiedActor)
		if err != nil {
			return err
		}
		_, err = tx.Exec(
			`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.At, r.Kind, r.Agent, r.Service, r.Tool, requested, verified, r.Outcome, r.At)
		return err
	})
}

// validateAuditEvent rejects a row the audit table must not receive. Both
// violations are the caller's fault.
func validateAuditEvent(r AuditRow) error {
	switch r.Kind {
	case "call", "denied", "admin":
	default:
		return fmt.Errorf("audit kind %q is not one of call, denied, admin", r.Kind)
	}
	return validateFinishedOutcome(r.Outcome)
}

// validateFinishedOutcome rejects an outcome that does not finish a row: the
// empty string and "pending" both say the row is still open.
func validateFinishedOutcome(outcome string) error {
	switch outcome {
	case "", "pending":
		return fmt.Errorf("audit outcome %q is not a finished one", outcome)
	default:
		return nil
	}
}

// AuditInterruptPending reports how many open rows it closed as
// "interrupted" with this finish time.
func (s *Store) AuditInterruptPending(at int64) (int64, error) {
	var n int64
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE audit SET outcome = 'interrupted', finished_at = ? WHERE outcome = 'pending'`, at)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// AuditList returns up to limit rows with an id below beforeID, newest first.
// A beforeID of 0 starts at the newest row; limit is capped to the range 1..200.
func (s *Store) AuditList(beforeID int64, limit int) ([]AuditRow, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	var rows []AuditRow
	err := s.read(func(tx *sql.Tx) error {
		var err error
		if beforeID != 0 {
			rows, err = scanAuditList(tx,
				`SELECT `+auditColumns+` FROM audit WHERE id < ? ORDER BY id DESC LIMIT ?`,
				beforeID, limit)
		} else {
			rows, err = scanAuditList(tx,
				`SELECT `+auditColumns+` FROM audit ORDER BY id DESC LIMIT ?`, limit)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// auditColumns is the audit table's column list in the order scanAuditList
// reads it.
const auditColumns = `id, at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at, action`

// scanAuditList runs query and reads its audit rows. A NULL finished_at is
// reported as 0.
func scanAuditList(tx *sql.Tx, query string, args ...any) ([]AuditRow, error) {
	res, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer res.Close()

	var rows []AuditRow
	for res.Next() {
		var r AuditRow
		var finished sql.NullInt64
		if err := res.Scan(&r.ID, &r.At, &r.Kind, &r.Agent, &r.Service, &r.Tool,
			&r.RequestedActor, &r.VerifiedActor, &r.Outcome, &finished, &r.Action); err != nil {
			return nil, err
		}
		if finished.Valid {
			r.FinishedAt = finished.Int64
		}
		rows = append(rows, r)
	}
	return rows, res.Err()
}

// AuditTrim deletes rows older than olderThan and then the oldest rows beyond
// maxRows. It deletes at most 500 rows per call and reports how many it
// deleted, so a table that is far too big shrinks over several calls. A row
// that is still pending is never deleted: it is the record of an operation the
// daemon has not accounted for yet.
func (s *Store) AuditTrim(olderThan int64, maxRows int) (int64, error) {
	if maxRows < 0 {
		return 0, userError(fmt.Errorf("audit trim keeps %d rows, want a count that is not negative", maxRows))
	}

	var deleted int64
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`DELETE FROM audit WHERE id IN (
				SELECT id FROM audit WHERE at < ? AND outcome <> 'pending' ORDER BY id LIMIT 500)`,
			olderThan)
		if err != nil {
			return err
		}
		if deleted, err = res.RowsAffected(); err != nil {
			return err
		}
		if deleted >= auditTrimBatch {
			return nil
		}

		// The age rule did not fill the batch, so the rows beyond maxRows are
		// excess: the oldest of them go first, up to the batch's rest. The
		// newest rows must stay, whatever the batch size is.
		res, err = tx.Exec(
			`DELETE FROM audit WHERE id IN (
				SELECT id FROM (
					SELECT id FROM audit WHERE outcome <> 'pending' ORDER BY id DESC LIMIT -1 OFFSET ?
				) ORDER BY id LIMIT ?)`,
			maxRows, auditTrimBatch-deleted)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted += n
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// auditTrimBatch is the most rows one AuditTrim call deletes.
const auditTrimBatch = 500

// AuditReferenceCutoff reports the persisted highest audit id written before
// the first reference row. recorded is false when no reference write has
// happened yet, in which case every existing row is historical.
func (s *Store) AuditReferenceCutoff() (cutoff int64, recorded bool, err error) {
	err = s.read(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, auditRefCutoffKey).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		id, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil || id < 0 {
			return errors.New("the audit reference cutoff is unreadable")
		}
		cutoff = id
		recorded = true
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return cutoff, recorded, nil
}
