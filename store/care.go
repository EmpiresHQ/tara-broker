package store

import (
	"database/sql"
	"errors"
	"strings"
	"unicode"
)

// CareRecord is one verified family-doctor observation as stored in the care
// history: an assignment of one person on one source plus one practice and
// platform route within it.
type CareRecord struct {
	AssignmentID, RouteID, PersonID, CheckSeq     int64
	Source, GPCode, GPName, GPList                string
	PracticeReg, PracticeName                     string
	PlatformCode, PlatformName, PlatformHost      string
	ValidFrom, LastCheckedAt, FirstSeen, LastSeen int64
	ValidTo, ChangedAt                            *int64
	StaleHint                                     bool
}

// CarePage is one page of stored care history: the current route when there
// is one and descending previous routes. NextBefore is zero when no older
// route exists.
type CarePage struct {
	Current    *CareRecord
	Previous   []CareRecord
	NextBefore int64
}

// PracticeCheck is one practice observation of a matched target portal,
// bound at the start of the target operation to the verified person's current
// care assignment, route and check sequence.
type PracticeCheck struct {
	PersonID, AssignmentID, RouteID, CheckSeq int64
	Service, LocalPractice, LocalGP           string
	PracticeReg, GPCode, Membership           string
}

// careMaxLimit bounds one page of previous routes.
const careMaxLimit = 20

// validPracticeReg reports whether reg is exactly eight ASCII digits, leading
// zeroes included.
func validPracticeReg(reg string) bool {
	if len(reg) != 8 {
		return false
	}
	for i := 0; i < len(reg); i++ {
		if reg[i] < '0' || reg[i] > '9' {
			return false
		}
	}
	return true
}

// RecordCare records one verified care observation for (service, principalID,
// actorID) at the injected time at. Only the observation fields of data are
// read; identity comes from the verified arguments and time from at. A missing
// or invalid observation is refused before anything is written.
func (s *Store) RecordCare(service, principalID, actorID string, data CareRecord, at int64) error {
	if service == "" {
		return userError(errors.New("care observation has no service"))
	}
	if principalID == "" {
		return userError(errors.New("care observation has no principal"))
	}
	if actorID == "" {
		return userError(errors.New("care observation has no actor"))
	}
	if strings.TrimSpace(data.GPCode) == "" {
		return userError(errors.New("care observation has no GP code"))
	}
	if !validPracticeReg(data.PracticeReg) {
		return userError(errors.New("care observation has an invalid practice registration"))
	}
	if at < 0 {
		return userError(errors.New("care observation has a negative time"))
	}

	return s.write(func(tx *sql.Tx) error {
		personID, err := verifiedActorPersonTx(tx, service, principalID, actorID)
		if err != nil {
			return err
		}
		if service == practitionerRefusalService {
			ownerID, err := loginPersonTx(tx, service, principalID)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(
				`DELETE FROM practitioner_refusals WHERE owner_id = ? AND person_id = ?`,
				ownerID, personID); err != nil {
				return err
			}
		}
		var assignmentID, checkSeq, lastChecked int64
		var gpCode string
		err = tx.QueryRow(
			`SELECT assignment_id, gp_code, check_seq, last_checked_at
			 FROM care_assignments WHERE person_id = ? AND source = ? AND valid_to IS NULL`,
			personID, service).Scan(&assignmentID, &gpCode, &checkSeq, &lastChecked)
		if errors.Is(err, sql.ErrNoRows) {
			return insertCareAssignment(tx, personID, service, data, at, nil)
		}
		if err != nil {
			return err
		}
		if at < lastChecked {
			return userError(errors.New("care observation is older than the stored assignment"))
		}
		if gpCode != data.GPCode {
			if _, err := tx.Exec(
				`UPDATE care_assignments SET valid_to = last_checked_at WHERE assignment_id = ?`,
				assignmentID); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`UPDATE care_routes SET stale_hint = 0 WHERE assignment_id = ?`, assignmentID); err != nil {
				return err
			}
			return insertCareAssignment(tx, personID, service, data, at, &at)
		}

		if _, err := tx.Exec(
			`UPDATE care_assignments
			 SET gp_name = ?, gp_list = ?, last_checked_at = ?, check_seq = check_seq + 1
			 WHERE assignment_id = ?`,
			data.GPName, data.GPList, at, assignmentID); err != nil {
			return err
		}
		var routeID int64
		var practiceReg, platformCode, platformHost string
		err = tx.QueryRow(
			`SELECT route_id, practice_reg, platform_code, platform_host
			 FROM care_routes WHERE assignment_id = ? ORDER BY route_id DESC LIMIT 1`,
			assignmentID).Scan(&routeID, &practiceReg, &platformCode, &platformHost)
		if errors.Is(err, sql.ErrNoRows) {
			return insertCareRoute(tx, assignmentID, data, at)
		}
		if err != nil {
			return err
		}
		if practiceReg == data.PracticeReg && platformCode == data.PlatformCode &&
			platformHost == data.PlatformHost {
			_, err = tx.Exec(
				`UPDATE care_routes
				 SET practice_name = ?, platform_name = ?, last_seen = ?, stale_hint = 0
				 WHERE route_id = ?`,
				data.PracticeName, data.PlatformName, at, routeID)
			return err
		}
		if _, err := tx.Exec(
			`UPDATE care_routes SET stale_hint = 0 WHERE assignment_id = ?`, assignmentID); err != nil {
			return err
		}
		return insertCareRoute(tx, assignmentID, data, at)
	})
}

// validPracticeIdentifier reports whether one reported identifier is trimmed
// and free of control characters. An empty identifier is allowed: it means
// the namespace was not measured by the reporting portal.
func validPracticeIdentifier(v string) bool {
	if v != strings.TrimSpace(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ApplyPracticeEvidence applies evidence reported by a matched target portal
// to the current route it was bound to when the target operation started. It
// validates every argument, checks in one transaction that the route, check
// sequence and person still match, and then either links reviewed local keys
// from a positive same-namespace observation or sets only the stale hint flag.
// Nothing else is changed and a stale snapshot is refused with ErrNotFound.
func (s *Store) ApplyPracticeEvidence(check PracticeCheck) error {
	if check.PersonID <= 0 {
		return userError(errors.New("practice evidence has no person"))
	}
	if check.AssignmentID <= 0 {
		return userError(errors.New("practice evidence has no assignment"))
	}
	if check.RouteID <= 0 {
		return userError(errors.New("practice evidence has no route"))
	}
	if check.CheckSeq <= 0 {
		return userError(errors.New("practice evidence has no check sequence"))
	}
	if check.Service == "" {
		return userError(errors.New("practice evidence has no service"))
	}
	if !validPracticeIdentifier(check.Service) {
		return userError(errors.New("practice evidence has an invalid service"))
	}
	switch check.Membership {
	case "", "member", "former":
	default:
		return userError(errors.New("practice evidence has an invalid membership"))
	}
	if check.PracticeReg != "" && !validPracticeReg(check.PracticeReg) {
		return userError(errors.New("practice evidence has an invalid practice registration"))
	}
	if !validPracticeIdentifier(check.GPCode) {
		return userError(errors.New("practice evidence has an invalid GP code"))
	}
	if !validPracticeIdentifier(check.LocalPractice) {
		return userError(errors.New("practice evidence has an invalid local practice"))
	}
	if !validPracticeIdentifier(check.LocalGP) {
		return userError(errors.New("practice evidence has an invalid local GP"))
	}
	if (check.Membership == "member" || check.Membership == "former") && check.LocalPractice == "" {
		return userError(errors.New("practice evidence has no local practice"))
	}

	return s.write(func(tx *sql.Tx) error {
		var personID, checkSeq, latestRoute int64
		var source, storedGP, storedReg string
		var validTo sql.NullInt64
		var stale int64
		err := tx.QueryRow(
			`SELECT a.person_id, a.source, a.gp_code, a.check_seq, a.valid_to,
			        r.practice_reg, r.stale_hint,
			        (SELECT MAX(r2.route_id) FROM care_routes r2
			         WHERE r2.assignment_id = a.assignment_id)
			 FROM care_assignments a
			 JOIN care_routes r ON r.assignment_id = a.assignment_id
			 WHERE a.assignment_id = ? AND r.route_id = ?`,
			check.AssignmentID, check.RouteID).
			Scan(&personID, &source, &storedGP, &checkSeq, &validTo, &storedReg, &stale, &latestRoute)
		if errors.Is(err, sql.ErrNoRows) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		if check.Service == source {
			return userError(errors.New("practice evidence names the care source"))
		}
		if personID != check.PersonID || checkSeq != check.CheckSeq || validTo.Valid ||
			latestRoute != check.RouteID || source == "" {
			return userError(ErrNotFound)
		}

		var linkedPractice, linkedGP string
		err = tx.QueryRow(
			`SELECT local_practice, local_gp FROM care_targets WHERE route_id = ? AND service = ?`,
			check.RouteID, check.Service).Scan(&linkedPractice, &linkedGP)
		linked := true
		if errors.Is(err, sql.ErrNoRows) {
			linked = false
		} else if err != nil {
			return err
		}

		// Only corresponding identifier namespaces are compared: the reported
		// national practice registration against the stored route practice
		// registration, and the reported GP code against the stored GP code.
		different := (check.PracticeReg != "" && check.PracticeReg != storedReg) ||
			(check.GPCode != "" && check.GPCode != storedGP)
		samePractice := check.PracticeReg != "" && check.PracticeReg == storedReg
		sameGP := check.GPCode != "" && check.GPCode == storedGP

		hint := false
		bind := false
		switch check.Membership {
		case "former":
			// Negative evidence identifies the previously linked practice, or
			// establishes the exact local match from a verified same-namespace
			// registration when no local key was linked yet.
			if linked && check.LocalPractice == linkedPractice {
				hint = true
			} else if !linked && samePractice {
				var links int
				if err := tx.QueryRow(`SELECT count(*) FROM care_targets WHERE route_id = ?`, check.RouteID).Scan(&links); err != nil {
					return err
				}
				if links == 0 {
					hint = true
					bind = true
				}
			}
		case "member", "":
			if different {
				hint = true
			} else if samePractice {
				bind = true
			}
		}

		// A registration-only observation has no local practice key and must
		// not create an empty link. A verified observation may fill missing
		// local keys of an existing link but never overwrite a non-empty key.
		if bind && check.LocalPractice != "" {
			localGP := ""
			if sameGP {
				localGP = check.LocalGP
			}
			switch {
			case !linked:
				if _, err := tx.Exec(
					`INSERT INTO care_targets(route_id, service, local_practice, local_gp)
					 VALUES(?, ?, ?, ?)`,
					check.RouteID, check.Service, check.LocalPractice, localGP); err != nil {
					return err
				}
			default:
				newPractice := linkedPractice
				if newPractice == "" {
					newPractice = check.LocalPractice
				}
				newGP := linkedGP
				if newGP == "" && localGP != "" {
					newGP = localGP
				}
				if newPractice != linkedPractice || newGP != linkedGP {
					if _, err := tx.Exec(
						`UPDATE care_targets SET local_practice = ?, local_gp = ?
						 WHERE route_id = ? AND service = ?`,
						newPractice, newGP, check.RouteID, check.Service); err != nil {
						return err
					}
				}
			}
		}
		if hint {
			if _, err := tx.Exec(
				`UPDATE care_routes SET stale_hint = 1 WHERE route_id = ?`, check.RouteID); err != nil {
				return err
			}
		}
		return nil
	})
}

// insertCareAssignment opens a new assignment with its first route in the
// caller's transaction. changedAt is the change detection time, nil for the
// first observation of a person on a source.
func insertCareAssignment(tx *sql.Tx, personID int64, service string, data CareRecord, at int64, changedAt *int64) error {
	var changed any
	if changedAt != nil {
		changed = *changedAt
	}
	res, err := tx.Exec(
		`INSERT INTO care_assignments(
			person_id, source, gp_code, gp_name, gp_list,
			valid_from, valid_to, last_checked_at, changed_at, check_seq)
		 VALUES(?, ?, ?, ?, ?, ?, NULL, ?, ?, 1)`,
		personID, service, data.GPCode, data.GPName, data.GPList, at, at, changed)
	if err != nil {
		return err
	}
	assignmentID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	return insertCareRoute(tx, assignmentID, data, at)
}

// insertCareRoute appends one practice and platform route to an assignment.
func insertCareRoute(tx *sql.Tx, assignmentID int64, data CareRecord, at int64) error {
	_, err := tx.Exec(
		`INSERT INTO care_routes(
			assignment_id, practice_reg, practice_name,
			platform_code, platform_name, platform_host,
			first_seen, last_seen, stale_hint)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		assignmentID, data.PracticeReg, data.PracticeName,
		data.PlatformCode, data.PlatformName, data.PlatformHost, at, at)
	return err
}

// careColumns are the joined assignment and route fields of one care record.
const careColumns = `a.assignment_id, r.route_id, a.person_id, a.check_seq, a.source,
	a.gp_code, a.gp_name, a.gp_list,
	r.practice_reg, r.practice_name,
	r.platform_code, r.platform_name, r.platform_host,
	a.valid_from, a.last_checked_at, r.first_seen, r.last_seen,
	a.valid_to, a.changed_at, r.stale_hint`

// scanCareRecord reads one care row into a CareRecord.
func scanCareRecord(scan func(dest ...any) error) (CareRecord, error) {
	var record CareRecord
	var validTo, changedAt sql.NullInt64
	var staleHint int64
	if err := scan(
		&record.AssignmentID, &record.RouteID, &record.PersonID, &record.CheckSeq, &record.Source,
		&record.GPCode, &record.GPName, &record.GPList,
		&record.PracticeReg, &record.PracticeName,
		&record.PlatformCode, &record.PlatformName, &record.PlatformHost,
		&record.ValidFrom, &record.LastCheckedAt, &record.FirstSeen, &record.LastSeen,
		&validTo, &changedAt, &staleHint); err != nil {
		return CareRecord{}, err
	}
	if validTo.Valid {
		v := validTo.Int64
		record.ValidTo = &v
	}
	if changedAt.Valid {
		v := changedAt.Int64
		record.ChangedAt = &v
	}
	record.StaleHint = staleHint != 0
	return record, nil
}

// CareHistory returns the current route and a bounded page of previous routes
// of one person and source. Previous routes are in descending route order,
// including earlier routes of the current GP. A before of 0 starts at the
// newest previous route; a positive before is an exclusive route cursor.
func (s *Store) CareHistory(personID int64, source string, before int64, limit int) (CarePage, error) {
	if personID <= 0 {
		return CarePage{}, userError(errors.New("care history has no person"))
	}
	if source == "" {
		return CarePage{}, userError(errors.New("care history has no source"))
	}
	if before < 0 {
		return CarePage{}, userError(errors.New("care history has a negative cursor"))
	}
	if limit < 1 || limit > careMaxLimit {
		return CarePage{}, userError(errors.New("care history page size is out of range"))
	}

	var page CarePage
	err := s.read(func(tx *sql.Tx) error {
		currentRow := tx.QueryRow(
			`SELECT `+careColumns+`
			 FROM care_assignments a
			 JOIN care_routes r ON r.assignment_id = a.assignment_id
			 WHERE a.person_id = ? AND a.source = ? AND a.valid_to IS NULL
			 ORDER BY r.route_id DESC LIMIT 1`, personID, source)
		current, err := scanCareRecord(currentRow.Scan)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			page.Current = &current
		}

		query := `SELECT ` + careColumns + `
			FROM care_assignments a
			JOIN care_routes r ON r.assignment_id = a.assignment_id
			WHERE a.person_id = ? AND a.source = ?`
		args := []any{personID, source}
		if page.Current != nil {
			query += ` AND r.route_id <> ?`
			args = append(args, page.Current.RouteID)
		}
		if before > 0 {
			query += ` AND r.route_id < ?`
			args = append(args, before)
		}
		query += ` ORDER BY r.route_id DESC LIMIT ?`
		args = append(args, limit+1)

		rows, err := tx.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			record, err := scanCareRecord(rows.Scan)
			if err != nil {
				return err
			}
			page.Previous = append(page.Previous, record)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page.Previous) > limit {
			page.Previous = page.Previous[:limit]
			page.NextBefore = page.Previous[limit-1].RouteID
		}
		return nil
	})
	if err != nil {
		return CarePage{}, err
	}
	return page, nil
}

// practitionerRefusalService is the single portal whose practitioner part can
// produce a confirmed practitioner refusal (contracts section 9).
const practitionerRefusalService = "health"

// RecordPractitionerRefusal records one confirmed practitioner refusal of the
// verified Health owner and patient pair at the injected time at. It uses the
// same verified scope as RecordCare, advances refused_at monotonically and
// leaves every open assignment, route, hint and date untouched.
func (s *Store) RecordPractitionerRefusal(principalID, actorID string, at int64) error {
	if principalID == "" {
		return userError(errors.New("practitioner refusal has no principal"))
	}
	if actorID == "" {
		return userError(errors.New("practitioner refusal has no actor"))
	}
	if at < 0 {
		return userError(errors.New("practitioner refusal has a negative time"))
	}
	return s.write(func(tx *sql.Tx) error {
		personID, err := verifiedActorPersonTx(tx, practitionerRefusalService, principalID, actorID)
		if err != nil {
			return err
		}
		ownerID, err := loginPersonTx(tx, practitionerRefusalService, principalID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(
			`INSERT INTO practitioner_refusals(owner_id, person_id, refused_at)
			 VALUES(?, ?, ?)
			 ON CONFLICT(owner_id, person_id)
			 DO UPDATE SET refused_at = MAX(refused_at, excluded.refused_at)`,
			ownerID, personID, at)
		return err
	})
}
