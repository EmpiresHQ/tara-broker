package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"unicode"
)

const (
	rolePrincipal   = "principal"
	roleRepresented = "represented"

	// auditPersonRefPrefix starts an opaque reference to one internal registry
	// person. It is written only by the store, never trusted from a caller.
	auditPersonRefPrefix = "person:"
	// auditUnresolvedRef is what a new audit row carries for a non-empty raw
	// actor value that is not a proven registry person.
	auditUnresolvedRef = "unresolved"
)

// IdentitySource is one portal's evidence for a known person.
type IdentitySource struct {
	Service, Role, Name string
	FirstSeen, LastSeen int64
}

// KnownIdentity is one known Estonian person with every portal source that
// contributed evidence.
type KnownIdentity struct {
	PersonID  int64
	IDCode    string
	Name      string
	FirstSeen int64
	LastSeen  int64
	Sources   []IdentitySource
}

// identityTx is the part of *sql.Tx and *sql.Conn the registry helpers need.
type identityTx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// validEstonianCode reports whether code is exactly eleven ASCII digits,
// leading zeroes included.
func validEstonianCode(code string) bool {
	if len(code) != 11 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// canonicalPersonCode extracts the canonical Estonian person code from one
// portal principal or actor key. For eesti the single portal "EE" prefix is
// validated and stripped once. Opaque keys and other codes are not persons.
func canonicalPersonCode(service, raw string) (string, bool) {
	code := raw
	if service == "eesti" && strings.HasPrefix(code, "EE") {
		code = code[len("EE"):]
	}
	if !validEstonianCode(code) {
		return "", false
	}
	return code, true
}

// auditTokenLabelTool reports whether an administrative row is one of the
// token-management rows whose requested actor is a token label, not an
// identity.
func auditTokenLabelTool(tool string) bool {
	switch tool {
	case "token-create", "token-revoke", "edit-token":
		return true
	default:
		return false
	}
}

// auditRefsActors reports whether an audit row actor column stores an identity
// reference rather than an administrative label. Call and denied rows are
// always identity rows. Administrative rows translate both actor columns except
// the requested label of the three token-management tools; every other
// administrative actor value is identity-bearing, service or not.
func auditRefsActors(kind, tool string, requested bool) bool {
	switch kind {
	case "call", "denied":
		return true
	case "admin":
		return !(requested && auditTokenLabelTool(tool))
	default:
		return false
	}
}

// auditActorValue translates one actor column before it is bound to SQL. An
// empty implicit field stays empty, a raw code of a proven known person becomes
// its opaque person reference, and anything else becomes unresolved. It never
// creates an identity and never accepts a caller-written reference string.
func auditActorValue(tx identityTx, kind, service, tool string, requested bool, raw string) (string, error) {
	if !auditRefsActors(kind, tool, requested) || raw == "" {
		return raw, nil
	}
	code, ok := canonicalPersonCode(service, raw)
	if !ok {
		return auditUnresolvedRef, nil
	}
	var personID int64
	err := tx.QueryRowContext(context.Background(),
		`SELECT person_id FROM known_identities WHERE personal_code = ?`, code).Scan(&personID)
	if errors.Is(err, sql.ErrNoRows) {
		return auditUnresolvedRef, nil
	}
	if err != nil {
		return "", err
	}
	return auditPersonRefPrefix + strconv.FormatInt(personID, 10), nil
}

// validPhone reports whether phone is an E.164 number: a plus, then eight to
// fifteen digits with a nonzero first digit.
func validPhone(phone string) bool {
	if len(phone) < 9 || len(phone) > 16 || phone[0] != '+' {
		return false
	}
	if phone[1] == '0' {
		return false
	}
	for i := 1; i < len(phone); i++ {
		if phone[i] < '0' || phone[i] > '9' {
			return false
		}
	}
	return true
}

// validEmail reports whether email is empty or a valid booking address: at
// most 254 bytes, exactly one @ with a non-empty local part and a domain that
// contains a dot, and no spaces or control characters.
func validEmail(email string) bool {
	if email == "" {
		return true
	}
	if len(email) > 254 {
		return false
	}
	for _, r := range email {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	if strings.Count(email, "@") != 1 {
		return false
	}
	at := strings.IndexByte(email, '@')
	local, domain := email[:at], email[at+1:]
	return local != "" && strings.Contains(domain, ".")
}

// seedKnownIdentities fills the registry from the identities the earlier
// schema already stored: authenticated health, eesti and fines principals and
// the health person actor rows under the current health principal.
func seedKnownIdentities(tx identityTx) error {
	ctx := context.Background()

	principalRows, err := tx.QueryContext(ctx,
		`SELECT service, id, name, updated_at FROM principals
		 WHERE service IN ('health', 'eesti', 'fines')
		 ORDER BY service`)
	if err != nil {
		return err
	}
	for principalRows.Next() {
		var service, id, name string
		var at int64
		if err := principalRows.Scan(&service, &id, &name, &at); err != nil {
			principalRows.Close()
			return err
		}
		code, ok := canonicalPersonCode(service, id)
		if !ok || at < 0 {
			continue
		}
		if _, err := mergePerson(tx, service, rolePrincipal, code, name, at); err != nil {
			principalRows.Close()
			return err
		}
	}
	if err := principalRows.Err(); err != nil {
		principalRows.Close()
		return err
	}
	if err := principalRows.Close(); err != nil {
		return err
	}

	actorRows, err := tx.QueryContext(ctx,
		`SELECT principal_id, id, name, checked_at FROM actors
		 WHERE service = 'health' AND kind = 'person'
		 ORDER BY principal_id, id`)
	if err != nil {
		return err
	}
	for actorRows.Next() {
		var principalID, id, name string
		var at int64
		if err := actorRows.Scan(&principalID, &id, &name, &at); err != nil {
			actorRows.Close()
			return err
		}
		code, ok := canonicalPersonCode("health", id)
		if !ok || at < 0 {
			continue
		}
		role := roleRepresented
		if id == principalID {
			role = rolePrincipal
		}
		if _, err := mergePerson(tx, "health", role, code, name, at); err != nil {
			actorRows.Close()
			return err
		}
	}
	if err := actorRows.Err(); err != nil {
		actorRows.Close()
		return err
	}
	return actorRows.Close()
}

// KnownIdentities returns copies of every known identity, sorted by PersonID
// with sources sorted by service and role.
func (s *Store) KnownIdentities() ([]KnownIdentity, error) {
	var identities []KnownIdentity
	err := s.read(func(tx *sql.Tx) error {
		var err error
		identities, err = readIdentities(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return identities, nil
}

// readIdentities reads the whole registry inside the caller's transaction.
func readIdentities(tx identityTx) ([]KnownIdentity, error) {
	ctx := context.Background()
	rows, err := tx.QueryContext(ctx,
		`SELECT person_id, personal_code, name, first_seen, last_seen
		 FROM known_identities ORDER BY person_id`)
	if err != nil {
		return nil, err
	}
	var identities []KnownIdentity
	index := make(map[int64]int)
	for rows.Next() {
		var identity KnownIdentity
		if err := rows.Scan(&identity.PersonID, &identity.IDCode, &identity.Name,
			&identity.FirstSeen, &identity.LastSeen); err != nil {
			rows.Close()
			return nil, err
		}
		index[identity.PersonID] = len(identities)
		identities = append(identities, identity)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	sourceRows, err := tx.QueryContext(ctx,
		`SELECT person_id, service, role, name, first_seen, last_seen
		 FROM identity_sources ORDER BY person_id, service, role`)
	if err != nil {
		return nil, err
	}
	defer sourceRows.Close()
	for sourceRows.Next() {
		var personID int64
		var source IdentitySource
		if err := sourceRows.Scan(&personID, &source.Service, &source.Role, &source.Name,
			&source.FirstSeen, &source.LastSeen); err != nil {
			return nil, err
		}
		if i, ok := index[personID]; ok {
			identities[i].Sources = append(identities[i].Sources, source)
		}
	}
	if err := sourceRows.Err(); err != nil {
		return nil, err
	}
	return identities, nil
}

// ObservePerson records one verified person sighting under the current
// principal of a service, in one write transaction. The role follows from the
// pinned principal and the exact personal code: only the principal's own code
// is a principal source, whatever relation label the portal used. A represented
// actor must already be in the actor cache of that principal. An ineligible
// observation (not a person, an opaque key, a missing or mismatched principal
// or an actor outside the cached scope) returns ErrNotFound so callers can skip
// it. phoneHint is the optional unconfirmed self phone suggestion.
func (s *Store) ObservePerson(service, principalID string, row ActorRow, phoneHint string) error {
	if service == "" {
		return userError(errors.New("identity observation has no service"))
	}
	if principalID == "" {
		return userError(errors.New("identity observation has no principal"))
	}
	if row.Kind != "person" {
		return userError(ErrNotFound)
	}
	if row.CheckedAt < 0 {
		return userError(ErrNotFound)
	}
	if phoneHint != "" && !validPhone(phoneHint) {
		return userError(errors.New("identity observation has an invalid phone suggestion"))
	}
	principalCode, ok := canonicalPersonCode(service, principalID)
	if !ok {
		return userError(ErrNotFound)
	}
	code, ok := canonicalPersonCode(service, row.ID)
	if !ok {
		return userError(ErrNotFound)
	}
	role := roleRepresented
	if code == principalCode {
		role = rolePrincipal
	}

	return s.write(func(tx *sql.Tx) error {
		var current string
		err := tx.QueryRow(`SELECT id FROM principals WHERE service = ?`, service).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && current != principalID) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		if role == roleRepresented {
			var kind string
			err := tx.QueryRow(
				`SELECT kind FROM actors WHERE service = ? AND principal_id = ? AND id = ?`,
				service, principalID, row.ID).Scan(&kind)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && kind != "person") {
				return userError(ErrNotFound)
			}
			if err != nil {
				return err
			}
		}
		personID, err := mergePerson(tx, service, role, code, row.Name, row.CheckedAt)
		if err != nil {
			return err
		}
		if role == rolePrincipal && phoneHint != "" {
			return storePhoneHint(tx, personID, phoneHint)
		}
		return nil
	})
}

// storePhoneHint records one valid verified self phone suggestion against its
// verified person in the singleton owner_contact row. Cleared mode suppresses
// hints and an unchanged hint changes nothing; in selected mode a hint is kept
// only for the selected owner (its registry reference or exact manual code), so
// another person's hint never replaces the selected owner's suggestion. The
// write transaction's revision sync advances the revision when the displayed
// hint changed.
func storePhoneHint(tx identityTx, personID int64, phone string) error {
	if phone == "" {
		return nil
	}
	ctx := context.Background()
	var mode, manualCode, hintPhone string
	var selectedPerson, hintPerson sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT mode, person_id, manual_code, hint_person_id, phone_hint FROM owner_contact WHERE id = 1`).
		Scan(&mode, &selectedPerson, &manualCode, &hintPerson, &hintPhone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if mode == "cleared" {
		return nil
	}
	if mode == "selected" {
		matches := selectedPerson.Valid && selectedPerson.Int64 == personID
		if !selectedPerson.Valid && manualCode != "" {
			var code string
			err := tx.QueryRowContext(ctx,
				`SELECT personal_code FROM known_identities WHERE person_id = ?`, personID).Scan(&code)
			switch {
			case err == nil:
				matches = code == manualCode
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		if !matches {
			return nil
		}
	}
	if hintPerson.Valid && hintPerson.Int64 == personID && hintPhone == phone {
		return nil
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE owner_contact SET hint_person_id = ?, phone_hint = ? WHERE id = 1`,
		personID, phone)
	return err
}

// KnownIdentity returns the identity with the given personal code, or
// ErrNotFound when no verified evidence exists for it.
func (s *Store) KnownIdentity(idCode string) (KnownIdentity, error) {
	if !validEstonianCode(idCode) {
		return KnownIdentity{}, ErrNotFound
	}
	var identity KnownIdentity
	err := s.read(func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			`SELECT person_id, personal_code, name, first_seen, last_seen
			 FROM known_identities WHERE personal_code = ?`, idCode).
			Scan(&identity.PersonID, &identity.IDCode, &identity.Name,
				&identity.FirstSeen, &identity.LastSeen); err != nil {
			return err
		}
		rows, err := tx.Query(
			`SELECT service, role, name, first_seen, last_seen
			 FROM identity_sources WHERE person_id = ? ORDER BY service, role`, identity.PersonID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var source IdentitySource
			if err := rows.Scan(&source.Service, &source.Role, &source.Name,
				&source.FirstSeen, &source.LastSeen); err != nil {
				return err
			}
			identity.Sources = append(identity.Sources, source)
		}
		return rows.Err()
	})
	if errors.Is(err, sql.ErrNoRows) {
		return KnownIdentity{}, ErrNotFound
	}
	if err != nil {
		return KnownIdentity{}, err
	}
	return identity, nil
}

// mergePerson merges one observation on the caller's transaction: one person
// per personal code and one source per service and role, with deterministic
// first/last seen and display-name rules.
func mergePerson(tx identityTx, service, role, idCode, name string, at int64) (int64, error) {
	if service == "" {
		return 0, userError(errors.New("identity observation has no service"))
	}
	if role != rolePrincipal && role != roleRepresented {
		return 0, userError(errors.New("identity observation has an invalid role"))
	}
	if !validEstonianCode(idCode) {
		return 0, userError(errors.New("identity observation has an invalid personal code"))
	}
	if at < 0 {
		return 0, userError(errors.New("identity observation has a negative time"))
	}
	personID, err := upsertKnownPerson(tx, idCode, at)
	if err != nil {
		return 0, err
	}
	if err := mergeIdentitySource(tx, personID, service, role, strings.TrimSpace(name), at); err != nil {
		return 0, err
	}
	if err := refreshDisplayName(tx, personID); err != nil {
		return 0, err
	}
	if role == rolePrincipal {
		if err := confirmSelectedOwnerCode(tx, personID, idCode); err != nil {
			return 0, err
		}
	}
	return personID, nil
}

// confirmSelectedOwnerCode converts a stored manual owner code into its
// registry reference once portal proof establishes that exact person. The
// selection keeps its mode and its confirmed phone; a different selection or
// any other observation is left untouched.
func confirmSelectedOwnerCode(tx identityTx, personID int64, idCode string) error {
	ctx := context.Background()
	var mode, manualCode string
	err := tx.QueryRowContext(ctx, `SELECT mode, manual_code FROM owner_contact WHERE id = 1`).
		Scan(&mode, &manualCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if mode != "selected" || manualCode == "" || manualCode != idCode {
		return nil
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE owner_contact SET person_id = ?, manual_code = '' WHERE id = 1`, personID)
	return err
}

// upsertKnownPerson finds the person row of one code or creates it, widening
// its first and last seen bounds to include at.
func upsertKnownPerson(tx identityTx, idCode string, at int64) (int64, error) {
	ctx := context.Background()
	var personID, firstSeen, lastSeen int64
	err := tx.QueryRowContext(ctx,
		`SELECT person_id, first_seen, last_seen FROM known_identities WHERE personal_code = ?`, idCode).
		Scan(&personID, &firstSeen, &lastSeen)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx,
			`INSERT INTO known_identities(personal_code, name, first_seen, last_seen) VALUES(?, '', ?, ?)`,
			idCode, at, at)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	case err != nil:
		return 0, err
	}
	if at < firstSeen {
		firstSeen = at
	}
	if at > lastSeen {
		lastSeen = at
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE known_identities SET first_seen = ?, last_seen = ? WHERE person_id = ?`,
		firstSeen, lastSeen, personID); err != nil {
		return 0, err
	}
	return personID, nil
}

// mergeIdentitySource merges one observation into the (person, service, role)
// source row. An empty name never clears a known one and never advances its
// name_at; at equal times the lexicographically smaller name wins.
func mergeIdentitySource(tx identityTx, personID int64, service, role, name string, at int64) error {
	ctx := context.Background()
	var oldName string
	var oldNameAt, firstSeen, lastSeen int64
	err := tx.QueryRowContext(ctx,
		`SELECT name, name_at, first_seen, last_seen FROM identity_sources
		 WHERE person_id = ? AND service = ? AND role = ?`, personID, service, role).
		Scan(&oldName, &oldNameAt, &firstSeen, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		nameAt := int64(0)
		if name != "" {
			nameAt = at
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO identity_sources(person_id, service, role, name, name_at, first_seen, last_seen)
			 VALUES(?, ?, ?, ?, ?, ?, ?)`,
			personID, service, role, name, nameAt, at, at)
		return err
	}
	if err != nil {
		return err
	}
	if at < firstSeen {
		firstSeen = at
	}
	if at > lastSeen {
		lastSeen = at
	}
	newName, newNameAt := oldName, oldNameAt
	if name != "" {
		switch {
		case oldName == "" || at > oldNameAt:
			newName, newNameAt = name, at
		case at == oldNameAt && name < oldName:
			newName = name
		}
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE identity_sources SET name = ?, name_at = ?, first_seen = ?, last_seen = ?
		 WHERE person_id = ? AND service = ? AND role = ?`,
		newName, newNameAt, firstSeen, lastSeen, personID, service, role)
	return err
}

// refreshDisplayName sets the person's display name to the newest nonblank
// source name, breaking ties by service then role ascending.
func refreshDisplayName(tx identityTx, personID int64) error {
	var display string
	err := tx.QueryRowContext(context.Background(),
		`SELECT name FROM identity_sources WHERE person_id = ? AND name <> ''
		 ORDER BY name_at DESC, service ASC, role ASC LIMIT 1`, personID).Scan(&display)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		display = ""
	case err != nil:
		return err
	}
	_, err = tx.ExecContext(context.Background(),
		`UPDATE known_identities SET name = ? WHERE person_id = ?`, display, personID)
	return err
}

// LoginPerson resolves the enrolled person reference of a service's current
// authenticated principal. It requires the current principals row for that
// service plus an authenticated principal source of the same service, never a
// represented-only row or an enrollment seen only on another portal. Missing or
// ineligible evidence is ErrNotFound.
func (s *Store) LoginPerson(service, principalID string) (int64, error) {
	var personID int64
	err := s.read(func(tx *sql.Tx) error {
		var err error
		personID, err = loginPersonTx(tx, service, principalID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return personID, nil
}

// loginPersonTx is the transaction-local version of LoginPerson shared by the
// guarded login saves. It validates every argument explicitly and never
// creates a person or source row.
func loginPersonTx(tx identityTx, service, principalID string) (int64, error) {
	if tx == nil {
		return 0, userError(errors.New("login person has no transaction"))
	}
	if service == "" {
		return 0, userError(errors.New("login person has no service"))
	}
	if principalID == "" {
		return 0, userError(errors.New("login person has no principal"))
	}
	code, ok := canonicalPersonCode(service, principalID)
	if !ok {
		return 0, userError(ErrNotFound)
	}
	ctx := context.Background()
	var current string
	err := tx.QueryRowContext(ctx, `SELECT id FROM principals WHERE service = ?`, service).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	if current != principalID {
		return 0, userError(ErrNotFound)
	}
	var personID int64
	err = tx.QueryRowContext(ctx,
		`SELECT k.person_id
		 FROM known_identities k
		 JOIN identity_sources s
		   ON s.person_id = k.person_id AND s.service = ? AND s.role = 'principal'
		 WHERE k.personal_code = ?`, service, code).Scan(&personID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	if personID <= 0 {
		return 0, userError(ErrNotFound)
	}
	return personID, nil
}

// verifiedActorPersonTx resolves the registry person reference of one verified
// actor under a service's current authenticated principal, inside the caller's
// transaction. The service must be enrolled with that current principal and a
// principal source (loginPersonTx), and actorID must be that principal itself
// or a currently cached represented person of it. Missing or ineligible
// evidence is ErrNotFound; nothing is created.
func verifiedActorPersonTx(tx identityTx, service, principalID, actorID string) (int64, error) {
	if tx == nil {
		return 0, userError(errors.New("verified actor has no transaction"))
	}
	if service == "" {
		return 0, userError(errors.New("verified actor has no service"))
	}
	if principalID == "" {
		return 0, userError(errors.New("verified actor has no principal"))
	}
	if actorID == "" {
		return 0, userError(errors.New("verified actor has no actor"))
	}
	principalPerson, err := loginPersonTx(tx, service, principalID)
	if err != nil {
		return 0, err
	}
	ctx := context.Background()
	var enabled int64
	err = tx.QueryRowContext(ctx,
		`SELECT enabled FROM services WHERE name = ?`, service).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && enabled == 0) {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	var ownerID, rosterReady int64
	err = tx.QueryRowContext(ctx,
		`SELECT owner_id, roster_ready FROM grant_scope WHERE service = ?`, service).
		Scan(&ownerID, &rosterReady)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	if ownerID != principalPerson {
		return 0, userError(ErrNotFound)
	}
	if actorID == principalID {
		return principalPerson, nil
	}
	principalCode, ok := canonicalPersonCode(service, principalID)
	if !ok {
		return 0, userError(ErrNotFound)
	}
	actorCode, ok := canonicalPersonCode(service, actorID)
	if !ok {
		return 0, userError(ErrNotFound)
	}
	if actorCode == principalCode {
		return principalPerson, nil
	}
	if rosterReady == 0 {
		return 0, userError(ErrNotFound)
	}
	var kind, switchable string
	err = tx.QueryRowContext(ctx,
		`SELECT kind, switchable FROM actors WHERE service = ? AND principal_id = ? AND id = ?`,
		service, principalID, actorID).Scan(&kind, &switchable)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && kind != "person") {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	if switchable != "yes" && switchable != "unknown" {
		return 0, userError(ErrNotFound)
	}
	var personID int64
	err = tx.QueryRowContext(ctx,
		`SELECT k.person_id
		 FROM known_identities k
		 JOIN identity_sources s
		   ON s.person_id = k.person_id AND s.service = ? AND s.role = 'represented'
		 WHERE k.personal_code = ?`, service, actorCode).Scan(&personID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, userError(ErrNotFound)
	}
	if err != nil {
		return 0, err
	}
	if personID <= 0 {
		return 0, userError(ErrNotFound)
	}
	return personID, nil
}
