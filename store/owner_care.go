package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CareStatement is one revision of the owner's explicitly stated family
// doctor for one patient, used only as an exceptional fallback.
type CareStatement struct {
	Revision, RecordedAt               int64
	GPName, PracticeName, PlatformHost string
	Cleared                            bool
}

const (
	auditToolOwnerCareSave  = "owner-care-save"
	auditToolOwnerCareClear = "owner-care-clear"
	maxOwnerCareNameBytes   = 200
)

// validOwnerCareName reports whether v is valid UTF-8, trimmed, free of
// control characters and within the 200-byte bound. An empty value is allowed
// only when allowEmpty is set.
func validOwnerCareName(v string, allowEmpty bool) bool {
	if v == "" {
		return allowEmpty
	}
	if !utf8.ValidString(v) || len(v) > maxOwnerCareNameBytes {
		return false
	}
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

// validOwnerCareHost reports whether host is an optional normalized bare DNS
// hostname per contracts section 6: lower-case ASCII labels, at most 63 bytes
// each and 253 overall, no trailing dot, empty label, wildcard or dotted
// numeric IP literal.
func validOwnerCareHost(host string) bool {
	if host == "" {
		return true
	}
	if len(host) > 253 || host[0] == '.' || host[len(host)-1] == '.' {
		return false
	}
	labels := strings.Split(host, ".")
	allNumeric := true
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		numeric := true
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z':
				numeric = false
			case c >= '0' && c <= '9':
			case c == '-':
				numeric = false
			default:
				return false
			}
		}
		if !numeric {
			allNumeric = false
		}
	}
	return !allNumeric
}

// ownerCareScopeTx reports whether (ownerID, personID) is a current authorized
// Health owner and patient pair: Health is enabled, the current Health
// principal's verified registry person is ownerID with a confirmed grant
// scope, and personID is either that owner or an eligible represented person
// in the current Health actor cache.
func ownerCareScopeTx(tx identityTx, ownerID, personID int64) (bool, error) {
	if ownerID <= 0 || personID <= 0 {
		return false, nil
	}
	ctx := context.Background()
	var enabled int64
	err := tx.QueryRowContext(ctx,
		`SELECT enabled FROM services WHERE name = ?`, practitionerRefusalService).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if enabled == 0 {
		return false, nil
	}
	var principalID string
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM principals WHERE service = ?`, practitionerRefusalService).Scan(&principalID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	currentOwner, err := loginPersonTx(tx, practitionerRefusalService, principalID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if currentOwner != ownerID {
		return false, nil
	}
	var scopeOwner, rosterReady int64
	err = tx.QueryRowContext(ctx,
		`SELECT owner_id, roster_ready FROM grant_scope WHERE service = ?`,
		practitionerRefusalService).Scan(&scopeOwner, &rosterReady)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if scopeOwner != ownerID {
		return false, nil
	}
	if personID == ownerID {
		return true, nil
	}
	if rosterReady == 0 {
		return false, nil
	}
	var code string
	err = tx.QueryRowContext(ctx,
		`SELECT personal_code FROM known_identities WHERE person_id = ?`, personID).Scan(&code)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	principalCode, _ := canonicalPersonCode(practitionerRefusalService, principalID)
	if code == "" || code == principalCode {
		return false, nil
	}
	var kind, switchable string
	err = tx.QueryRowContext(ctx,
		`SELECT kind, switchable FROM actors
		 WHERE service = ? AND principal_id = ? AND id = ?`,
		practitionerRefusalService, principalID, code).Scan(&kind, &switchable)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if kind != "person" || (switchable != "yes" && switchable != "unknown") {
		return false, nil
	}
	var matched int64
	err = tx.QueryRowContext(ctx,
		`SELECT k.person_id
		 FROM known_identities k
		 JOIN identity_sources s
		   ON s.person_id = k.person_id AND s.service = ? AND s.role = 'represented'
		 WHERE k.person_id = ? AND k.personal_code = ?`,
		practitionerRefusalService, personID, code).Scan(&matched)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return matched == personID, nil
}

// ownerCareEligibleGateTx reports whether the already scoped pair has a
// confirmed practitioner refusal and no open Health assignment.
func ownerCareEligibleGateTx(tx identityTx, ownerID, personID int64) (bool, error) {
	ctx := context.Background()
	var refused int64
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM practitioner_refusals WHERE owner_id = ? AND person_id = ?`,
		ownerID, personID).Scan(&refused); err != nil {
		return false, err
	}
	if refused == 0 {
		return false, nil
	}
	var open int64
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM care_assignments
		 WHERE person_id = ? AND source = ? AND valid_to IS NULL`,
		personID, practitionerRefusalService).Scan(&open); err != nil {
		return false, err
	}
	return open == 0, nil
}

// OwnerCare returns the latest owner care statement of one owner and patient
// pair and whether that pair is currently eligible for the owner fallback.
// Revision zero means no statement exists. A pair outside the current
// authorized Health scope yields the zero statement and false.
func (s *Store) OwnerCare(ownerID, personID int64) (latest CareStatement, eligible bool, err error) {
	if ownerID <= 0 {
		return CareStatement{}, false, userError(errors.New("owner care has no owner"))
	}
	if personID <= 0 {
		return CareStatement{}, false, userError(errors.New("owner care has no person"))
	}
	err = s.read(func(tx *sql.Tx) error {
		scoped, err := ownerCareScopeTx(tx, ownerID, personID)
		if err != nil {
			return err
		}
		if !scoped {
			return nil
		}
		var revision, recordedAt int64
		var gpName, practiceName, platformHost string
		var cleared int64
		err = tx.QueryRowContext(context.Background(),
			`SELECT revision, recorded_at, gp_name, practice_name, platform_host, cleared
			 FROM owner_care WHERE owner_id = ? AND person_id = ?
			 ORDER BY revision DESC LIMIT 1`, ownerID, personID).
			Scan(&revision, &recordedAt, &gpName, &practiceName, &platformHost, &cleared)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			latest = CareStatement{
				Revision:     revision,
				RecordedAt:   recordedAt,
				GPName:       gpName,
				PracticeName: practiceName,
				PlatformHost: platformHost,
				Cleared:      cleared != 0,
			}
		}
		ok, err := ownerCareEligibleGateTx(tx, ownerID, personID)
		if err != nil {
			return err
		}
		eligible = ok
		return nil
	})
	if err != nil {
		return CareStatement{}, false, err
	}
	return latest, eligible, nil
}

// SaveOwnerCare appends one owner care statement or clear tombstone in the
// same transaction as its fixed opaque admin audit event. The caller supplies
// the injected time in edit.RecordedAt; edit.Revision is never trusted. The
// current scope, confirmed refusal, open-assignment gate and latest revision
// are all rechecked transactionally.
func (s *Store) SaveOwnerCare(ownerID, personID, expectedRevision int64, edit CareStatement) error {
	if ownerID <= 0 {
		return userError(errors.New("owner care has no owner"))
	}
	if personID <= 0 {
		return userError(errors.New("owner care has no person"))
	}
	if expectedRevision < 0 {
		return userError(errors.New("owner care expected revision is invalid"))
	}
	if edit.RecordedAt < 0 {
		return userError(errors.New("owner care time is negative"))
	}
	gpName, practiceName, platformHost := edit.GPName, edit.PracticeName, edit.PlatformHost
	if edit.Cleared {
		if gpName != "" || practiceName != "" || platformHost != "" {
			return userError(errors.New("owner care clear carries values"))
		}
	} else {
		if !validOwnerCareName(gpName, false) {
			return userError(errors.New("owner care has an invalid GP name"))
		}
		if !validOwnerCareName(practiceName, true) {
			return userError(errors.New("owner care has an invalid practice name"))
		}
		if !validOwnerCareHost(platformHost) {
			return userError(errors.New("owner care has an invalid platform host"))
		}
	}

	return s.write(func(tx *sql.Tx) error {
		scoped, err := ownerCareScopeTx(tx, ownerID, personID)
		if err != nil {
			return err
		}
		if !scoped {
			return userError(errors.New("owner care pair is outside the current Health scope"))
		}
		eligible, err := ownerCareEligibleGateTx(tx, ownerID, personID)
		if err != nil {
			return err
		}
		if !eligible {
			return userError(errors.New("owner care pair is not eligible for the owner fallback"))
		}
		var latestRevision int64
		if err := tx.QueryRowContext(context.Background(),
			`SELECT COALESCE(MAX(revision), 0) FROM owner_care
			 WHERE owner_id = ? AND person_id = ?`, ownerID, personID).Scan(&latestRevision); err != nil {
			return err
		}
		if latestRevision != expectedRevision {
			return userError(errors.New("owner care revision is stale"))
		}
		cleared := 0
		if edit.Cleared {
			cleared = 1
		}
		if _, err := tx.ExecContext(context.Background(),
			`INSERT INTO owner_care(person_id, owner_id, recorded_at, gp_name, practice_name, platform_host, cleared)
			 VALUES(?, ?, ?, ?, ?, ?, ?)`,
			personID, ownerID, edit.RecordedAt, gpName, practiceName, platformHost, cleared); err != nil {
			return err
		}
		tool := auditToolOwnerCareSave
		if edit.Cleared {
			tool = auditToolOwnerCareClear
		}
		return insertAudit(tx, &AuditRow{
			At:      edit.RecordedAt,
			Kind:    "admin",
			Agent:   "admin",
			Service: practitionerRefusalService,
			Tool:    tool,
			Outcome: "ok",
		})
	})
}
