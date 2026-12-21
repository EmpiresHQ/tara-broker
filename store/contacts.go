package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// The three modes of the singleton owner contact row. Auto mode resolves the
// owner from the registry, selected mode stores an explicit owner choice, and
// cleared mode supplies no inputs until the owner acts again.
const (
	contactModeAuto     = "auto"
	contactModeSelected = "selected"
	contactModeCleared  = "cleared"
)

// The only two administrative events a contact write records.
const (
	auditToolContactSave  = "login-details-save"
	auditToolContactClear = "login-details-clear"
)

// OwnerContact is the resolved owner push contact: the personal code and
// optional confirmed phone a stored push may use, together with the revision
// that guards against stale edits.
type OwnerContact struct {
	IDCode, Phone, Email string
	PersonID, Revision   int64
	Mode                 string
}

// ContactForm is the internal view model of the owner contact settings page:
// the resolved contact, the proven owner candidates to choose from and the
// unconfirmed portal phone suggestion.
type ContactForm struct {
	Contact    OwnerContact
	Candidates []KnownIdentity
	PhoneHint  string
}

// ownerContactRow is the stored singleton row. Zero stands for a NULL person
// reference.
type ownerContactRow struct {
	mode       string
	personID   int64
	manualCode string
	phone      string
	email      string
	hintPerson int64
	hintPhone  string
	revision   int64
}

// readOwnerContactRow reads the singleton row inside the caller's transaction.
func readOwnerContactRow(tx identityTx) (ownerContactRow, error) {
	var row ownerContactRow
	var personID, hintPerson sql.NullInt64
	err := tx.QueryRowContext(context.Background(),
		`SELECT mode, person_id, manual_code, phone, email, hint_person_id, phone_hint, revision
		 FROM owner_contact WHERE id = 1`).
		Scan(&row.mode, &personID, &row.manualCode, &row.phone, &row.email, &hintPerson, &row.hintPhone, &row.revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ownerContactRow{}, ErrNotFound
	}
	if err != nil {
		return ownerContactRow{}, err
	}
	if personID.Valid {
		row.personID = personID.Int64
	}
	if hintPerson.Valid {
		row.hintPerson = hintPerson.Int64
	}
	return row, nil
}

// ownerCandidateIDs returns the proven owner candidates sorted by registry
// reference: known people that match a current stored principal row of a
// service and have their own principal source for that service. A
// represented-only observation never qualifies.
func ownerCandidateIDs(tx identityTx) ([]int64, error) {
	ctx := context.Background()
	principalRows, err := tx.QueryContext(ctx, `SELECT service, id FROM principals`)
	if err != nil {
		return nil, err
	}
	servicesByCode := make(map[string]map[string]bool)
	for principalRows.Next() {
		var service, id string
		if err := principalRows.Scan(&service, &id); err != nil {
			principalRows.Close()
			return nil, err
		}
		code, ok := canonicalPersonCode(service, id)
		if !ok {
			continue
		}
		if servicesByCode[code] == nil {
			servicesByCode[code] = make(map[string]bool)
		}
		servicesByCode[code][service] = true
	}
	if err := principalRows.Err(); err != nil {
		principalRows.Close()
		return nil, err
	}
	if err := principalRows.Close(); err != nil {
		return nil, err
	}
	if len(servicesByCode) == 0 {
		return nil, nil
	}

	sourceRows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT k.person_id, k.personal_code, s.service
		 FROM known_identities k
		 JOIN identity_sources s ON s.person_id = k.person_id AND s.role = 'principal'
		 ORDER BY k.person_id, s.service`)
	if err != nil {
		return nil, err
	}
	defer sourceRows.Close()
	seen := make(map[int64]bool)
	var ids []int64
	for sourceRows.Next() {
		var personID int64
		var code, service string
		if err := sourceRows.Scan(&personID, &code, &service); err != nil {
			return nil, err
		}
		if seen[personID] || !servicesByCode[code][service] {
			continue
		}
		seen[personID] = true
		ids = append(ids, personID)
	}
	if err := sourceRows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// ownerCandidates filters the known identities down to the proven owner
// candidates, preserving the registry order.
func ownerCandidates(tx identityTx, identities []KnownIdentity) ([]KnownIdentity, error) {
	ids, err := ownerCandidateIDs(tx)
	if err != nil {
		return nil, err
	}
	candidate := make(map[int64]bool, len(ids))
	for _, id := range ids {
		candidate[id] = true
	}
	var candidates []KnownIdentity
	for _, identity := range identities {
		if candidate[identity.PersonID] {
			candidates = append(candidates, identity)
		}
	}
	return candidates, nil
}

// ownerContactState is everything of the singleton whose change advances its
// revision: the stored values, the candidate set, the effective automatic
// owner and the displayed phone hint. It is comparable as a value.
type ownerContactState struct {
	mode         string
	personID     int64
	manualCode   string
	phone        string
	email        string
	candidateIDs string
	autoOwner    int64
	displayed    string
}

// readOwnerContactState reads the revision-relevant state and the current
// revision inside the caller's transaction.
func readOwnerContactState(tx identityTx) (ownerContactState, int64, error) {
	row, err := readOwnerContactRow(tx)
	if errors.Is(err, ErrNotFound) {
		return ownerContactState{}, 0, errors.New("the owner contact row is missing")
	}
	if err != nil {
		return ownerContactState{}, 0, err
	}
	ids, err := ownerCandidateIDs(tx)
	if err != nil {
		return ownerContactState{}, 0, err
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	state := ownerContactState{
		mode:         row.mode,
		personID:     row.personID,
		manualCode:   row.manualCode,
		phone:        row.phone,
		email:        row.email,
		candidateIDs: strings.Join(parts, ","),
	}
	if len(ids) == 1 {
		state.autoOwner = ids[0]
	}
	ownerPerson := int64(0)
	switch row.mode {
	case contactModeAuto:
		ownerPerson = state.autoOwner
	case contactModeSelected:
		if row.personID != 0 {
			ownerPerson = row.personID
		} else if row.manualCode != "" {
			var id int64
			err := tx.QueryRowContext(context.Background(),
				`SELECT person_id FROM known_identities WHERE personal_code = ?`, row.manualCode).Scan(&id)
			switch {
			case err == nil:
				ownerPerson = id
			case !errors.Is(err, sql.ErrNoRows):
				return ownerContactState{}, 0, err
			}
		}
	case contactModeCleared:
	default:
		return ownerContactState{}, 0, errors.New("owner contact mode is unreadable")
	}
	if row.mode != contactModeCleared && ownerPerson != 0 && row.hintPerson == ownerPerson && row.hintPhone != "" {
		state.displayed = row.hintPhone
	}
	return state, row.revision, nil
}

// resolvedContacts resolves the stored singleton against the registry inside
// the caller's transaction: the effective contact, the proven owner candidates
// and the displayed phone suggestion.
func resolvedContacts(tx identityTx) (OwnerContact, []KnownIdentity, string, error) {
	row, err := readOwnerContactRow(tx)
	if err != nil {
		return OwnerContact{}, nil, "", err
	}
	identities, err := readIdentities(tx)
	if err != nil {
		return OwnerContact{}, nil, "", err
	}
	candidates, err := ownerCandidates(tx, identities)
	if err != nil {
		return OwnerContact{}, nil, "", err
	}
	contact := OwnerContact{Mode: row.mode, Revision: row.revision}
	ownerPerson := int64(0)
	switch row.mode {
	case contactModeAuto:
		if len(candidates) == 1 {
			contact.PersonID = candidates[0].PersonID
			contact.IDCode = candidates[0].IDCode
			ownerPerson = contact.PersonID
		}
	case contactModeSelected:
		contact.Phone = row.phone
		contact.Email = row.email
		if row.personID != 0 {
			code := ""
			for _, identity := range identities {
				if identity.PersonID == row.personID {
					code = identity.IDCode
					break
				}
			}
			if code == "" {
				return OwnerContact{}, nil, "", errors.New("owner contact refers to an unknown person")
			}
			contact.PersonID = row.personID
			contact.IDCode = code
			ownerPerson = row.personID
		} else {
			contact.IDCode = row.manualCode
			for _, identity := range identities {
				if identity.IDCode == row.manualCode {
					ownerPerson = identity.PersonID
					break
				}
			}
		}
	case contactModeCleared:
	default:
		return OwnerContact{}, nil, "", errors.New("owner contact mode is unreadable")
	}
	hint := ""
	if row.mode != contactModeCleared && ownerPerson != 0 && row.hintPerson == ownerPerson {
		hint = row.hintPhone
	}
	return contact, candidates, hint, nil
}

// ContactForm returns the resolved owner contact, the verified owner
// candidates and the displayed phone suggestion.
func (s *Store) ContactForm() (ContactForm, error) {
	var form ContactForm
	err := s.read(func(tx *sql.Tx) error {
		contact, candidates, hint, err := resolvedContacts(tx)
		if err != nil {
			return err
		}
		form = ContactForm{Contact: contact, Candidates: candidates, PhoneHint: hint}
		return nil
	})
	if err != nil {
		return ContactForm{}, err
	}
	return form, nil
}

// OwnerContact returns the resolved owner push contact.
func (s *Store) OwnerContact() (OwnerContact, error) {
	var contact OwnerContact
	err := s.read(func(tx *sql.Tx) error {
		var err error
		contact, _, _, err = resolvedContacts(tx)
		return err
	})
	if err != nil {
		return OwnerContact{}, err
	}
	return contact, nil
}

// requireAdminSetup refuses an owner contact write before an administrative
// password has been stored.
func requireAdminSetup(tx identityTx) error {
	var n int64
	if err := tx.QueryRowContext(context.Background(), `SELECT count(*) FROM admin`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return userError(errors.New("admin setup is missing"))
	}
	return nil
}

// SaveOwnerContact stores a selected owner contact, in one transaction with the
// fixed admin audit event. Arguments are validated explicitly and never echoed
// in an error. A positive PersonID must be a current proven owner candidate and
// its code comes only from the store; a manual code is allowed while the owner
// is not yet proven. A blank phone removes the phone and a confirmed phone is
// never carried over to another owner.
func (s *Store) SaveOwnerContact(c OwnerContact, at int64) error {
	if at < 0 {
		return userError(errors.New("owner contact time is negative"))
	}
	if c.Mode != "" && c.Mode != contactModeSelected {
		return userError(errors.New("owner contact can only be saved as a selection"))
	}
	if c.PersonID < 0 {
		return userError(errors.New("owner contact person reference is invalid"))
	}
	if c.PersonID > 0 && c.IDCode != "" {
		return userError(errors.New("owner contact selectors conflict"))
	}
	if c.PersonID == 0 && c.IDCode == "" {
		return userError(errors.New("owner contact selector is missing"))
	}
	if c.IDCode != "" && !validEstonianCode(c.IDCode) {
		return userError(errors.New("owner contact code is not an eleven-digit personal code"))
	}
	if c.Phone != "" && !validPhone(c.Phone) {
		return userError(errors.New("owner contact phone is not an E.164 number"))
	}
	if c.Email != "" && !validEmail(c.Email) {
		return userError(errors.New("owner contact e-mail is not valid"))
	}
	return s.write(func(tx *sql.Tx) error {
		if err := requireAdminSetup(tx); err != nil {
			return err
		}
		row, err := readOwnerContactRow(tx)
		if err != nil {
			return err
		}
		if row.revision != c.Revision {
			return userError(errors.New("owner contact revision is stale"))
		}
		var personID sql.NullInt64
		var manualCode string
		if c.PersonID > 0 {
			ids, err := ownerCandidateIDs(tx)
			if err != nil {
				return err
			}
			proven := false
			for _, id := range ids {
				if id == c.PersonID {
					proven = true
					break
				}
			}
			if !proven {
				return userError(errors.New("owner contact person is not a proven owner candidate"))
			}
			personID = sql.NullInt64{Int64: c.PersonID, Valid: true}
		} else {
			manualCode = c.IDCode
		}
		res, err := tx.Exec(
			`UPDATE owner_contact
			 SET mode = 'selected', person_id = ?, manual_code = ?, phone = ?, email = ?, revision = revision + 1
			 WHERE id = 1 AND revision = ?`,
			personID, manualCode, c.Phone, c.Email, c.Revision)
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return err
		}
		return insertAudit(tx, &AuditRow{
			At: at, Kind: "admin", Agent: "admin", Tool: auditToolContactSave, Outcome: "ok",
		})
	})
}

// ClearOwnerContact erases the stored owner contact and suppresses hints, in one
// transaction with the fixed admin audit event. The registry is left untouched.
func (s *Store) ClearOwnerContact(revision, at int64) error {
	if at < 0 {
		return userError(errors.New("owner contact time is negative"))
	}
	if revision <= 0 {
		return userError(errors.New("owner contact revision is required"))
	}
	return s.write(func(tx *sql.Tx) error {
		if err := requireAdminSetup(tx); err != nil {
			return err
		}
		row, err := readOwnerContactRow(tx)
		if err != nil {
			return err
		}
		if row.revision != revision {
			return userError(errors.New("owner contact revision is stale"))
		}
		res, err := tx.Exec(
			`UPDATE owner_contact
			 SET mode = 'cleared', person_id = NULL, manual_code = '', phone = '', email = '',
			     hint_person_id = NULL, phone_hint = '', revision = revision + 1
			 WHERE id = 1 AND revision = ?`, revision)
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return err
		}
		return insertAudit(tx, &AuditRow{
			At: at, Kind: "admin", Agent: "admin", Tool: auditToolContactClear, Outcome: "ok",
		})
	})
}
