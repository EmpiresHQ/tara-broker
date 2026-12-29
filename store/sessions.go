package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrCorrupt is returned when a stored row exists but cannot be decoded.
var ErrCorrupt = errors.New("stored data is unreadable")

// Principal is the identity that logged in to a service.
type Principal struct {
	ID   string
	Name string
}

// Session is the stored browser session of one service.
type Session struct {
	Service        string
	UserAgent      string
	Cookies        []Cookie
	ExpiresAt      int64
	RefreshedAt    int64
	UnsettledSince int64 // 0 when not flagged
	CreatedAt      int64
	Binding        string
	AuthAt         int64
	// LandingValue is the secret captured from the final login landing and
	// sent by the core as a request header. It is never printed or returned in
	// an error; it goes away with the session row.
	LandingValue string
	// LandingOrigin is the canonical portal origin that issued LandingValue.
	// A session whose stored origin differs from the current service origin
	// cannot send the secret and is dropped on recovery.
	LandingOrigin string

	// LoginPerson marks a login write whose CompleteLogin proved a person with
	// a canonical Estonian code. It is write-only metadata and never persisted
	// as a session column.
	LoginPerson bool
	// ExpectedPersonID is the stable registry reference captured before a
	// guarded login. It is nonpersisted and required by agent and automatic
	// guarded saves.
	ExpectedPersonID int64
	// PhoneHint is the optional unconfirmed self phone suggestion from the
	// verified login. It is write-only metadata and never persisted as a
	// session column.
	PhoneHint string
	// EnrollCard requests enrollment of the verified principal as the service's
	// card owner on an owner save path. It is write-only metadata, never
	// persisted as a session column.
	EnrollCard bool
}

// CardState is the stored reconnect eligibility of one service's local card
// login: the enrolled owner key, the state (off, enrolled, eligible or
// suspended), the fixed stop code when suspended, the dashboard switch and the
// last fixed card login result.
type CardState struct {
	Owner, State, Stop string
	Enabled            bool
	LastAt             int64
	LastResult         string
}

// The stored card reconnect states and the fixed stop codes written here.
const (
	cardStateOff       = "off"
	cardStateEnrolled  = "enrolled"
	cardStateEligible  = "eligible"
	cardStateSuspended = "suspended"

	cardStopOwnerChanged = "owner_changed"
	cardStopUnreadable   = "unreadable"
)

// validCardStateName reports one of the four stored card states.
func validCardStateName(state string) bool {
	switch state {
	case cardStateOff, cardStateEnrolled, cardStateEligible, cardStateSuspended:
		return true
	}
	return false
}

// validCardStop reports an empty stop or one of the fixed machine stop codes.
// A stop reason is never arbitrary caller text or personal data.
func validCardStop(stop string) bool {
	switch stop {
	case "", "cancelled", "owner_changed", "unreadable",
		"wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card",
		"no_reader", "no_card", "card_busy", "card_removed", "bad_request", "internal",
		"ambiguous_proof":
		return true
	}
	return false
}

// validCardResult reports an empty unrecorded result or one of the fixed card
// login result codes. No arbitrary text is ever stored for a card login.
func validCardResult(result string) bool {
	switch result {
	case "", "ok", "failed", "timeout":
		return true
	}
	return validCardStop(result)
}

// validCardState validates every field of a card enrollment for service.
func validCardState(service string, state CardState) error {
	if service == "" {
		return userError(errors.New("card state has no service"))
	}
	if !validCardStateName(state.State) {
		return userError(errors.New("card state is invalid"))
	}
	if !validCardStop(state.Stop) {
		return userError(errors.New("card stop is invalid"))
	}
	if state.State == cardStateOff {
		if state.Owner != "" || state.Stop != "" {
			return userError(errors.New("off card state has fields"))
		}
		return nil
	}
	if state.State == cardStateSuspended {
		if state.Stop == "" {
			return userError(errors.New("suspension needs a stop reason"))
		}
	} else if state.Stop != "" {
		return userError(errors.New("card stop requires suspension"))
	}
	if state.Owner == "" {
		if state.State == cardStateEnrolled || state.State == cardStateEligible {
			return userError(errors.New("card enrollment needs an owner"))
		}
		return nil
	}
	if _, ok := canonicalPersonCode(service, state.Owner); !ok {
		return userError(errors.New("card owner is invalid"))
	}
	return nil
}

// CardState returns the stored card enrollment of a service.
func (s *Store) CardState(service string) (CardState, error) {
	if service == "" {
		return CardState{}, userError(errors.New("card state has no service"))
	}
	var out CardState
	var enabled int64
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(
			`SELECT card_owner, card_state, card_stop, card_enabled, card_last_at, card_last_result
			 FROM services WHERE name = ?`, service).
			Scan(&out.Owner, &out.State, &out.Stop, &enabled, &out.LastAt, &out.LastResult)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return CardState{}, ErrNotFound
	}
	if err != nil {
		return CardState{}, err
	}
	out.Enabled = enabled != 0
	if !validCardStateName(out.State) || (enabled != 0 && enabled != 1) ||
		!validCardResult(out.LastResult) || out.LastAt < 0 {
		return CardState{}, fmt.Errorf("unreadable card state for service %q: %w", service, ErrCorrupt)
	}
	return out, nil
}

// CardEnabled reports whether the dashboard switch of a service is on. An
// unknown service is not switched on.
func (s *Store) CardEnabled(service string) (bool, error) {
	if service == "" {
		return false, userError(errors.New("card switch has no service"))
	}
	var enabled int64
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT card_enabled FROM services WHERE name = ?`, service).Scan(&enabled)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if enabled != 0 && enabled != 1 {
		return false, fmt.Errorf("unreadable card switch for service %q: %w", service, ErrCorrupt)
	}
	return enabled != 0, nil
}

// SetCardEnabled stores the owner's per-portal ID card switch. Turning it off
// clears the enrollment and the portal's stop in the same transaction; it never
// touches the shared card.lock marker.
func (s *Store) SetCardEnabled(service string, enabled bool, audit *AuditRow) error {
	if service == "" || strings.TrimSpace(service) != service {
		return userError(errors.New("card switch has no valid service"))
	}
	return s.write(func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if enabled {
			res, err = tx.Exec(`UPDATE services SET card_enabled = 1 WHERE name = ?`, service)
		} else {
			res, err = tx.Exec(`UPDATE services SET card_enabled = 0, card_owner = '', card_state = 'off', card_stop = ''
				WHERE name = ?`, service)
		}
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return userError(ErrNotFound)
		}
		return insertAudit(tx, audit)
	})
}

// RecordCardResult stores the latest fixed card login result and time. A
// result older than the stored one is ignored, so an old success can never
// replace a newer failure.
func (s *Store) RecordCardResult(service, result string, at int64) error {
	if service == "" || strings.TrimSpace(service) != service {
		return userError(errors.New("card result has no valid service"))
	}
	if result == "" || !validCardResult(result) {
		return userError(errors.New("card result is invalid"))
	}
	if at < 0 {
		return userError(errors.New("card result time is invalid"))
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE services SET card_last_at = ?, card_last_result = ?
			 WHERE name = ? AND card_last_at <= ?`, at, result, service, at)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		var exists int64
		err = tx.QueryRow(`SELECT COUNT(*) FROM services WHERE name = ?`, service).Scan(&exists)
		if err != nil {
			return err
		}
		if exists == 0 {
			return userError(ErrNotFound)
		}
		return nil
	})
}

// SetCardState stores the card state of a service. Marking a service eligible
// removes its session row in the same transaction: eligibility exists only
// after a session has ended.
func (s *Store) SetCardState(service string, state CardState) error {
	if err := validCardState(service, state); err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE services SET card_owner = ?, card_state = ?, card_stop = ? WHERE name = ?`,
			state.Owner, state.State, state.Stop, service)
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return err
		}
		if state.State == cardStateEligible || state.State == cardStateSuspended {
			readable, derr := s.sessionSecretsReadableTx(tx, service)
			if derr != nil {
				return derr
			}
			if readable {
				if _, err := tx.Exec(`DELETE FROM sessions WHERE service = ?`, service); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// GuardCardStop suspends a still-eligible card owner only when the stored state
// is still eligible for that exact owner and no newer session exists. A newer
// owner login or session leaves the state untouched and reports false.
func (s *Store) GuardCardStop(service, owner, stop string) (bool, error) {
	if service == "" || strings.TrimSpace(service) != service {
		return false, userError(errors.New("card stop has no valid service"))
	}
	if owner == "" {
		return false, userError(errors.New("card stop has no owner"))
	}
	if stop == "" || !validCardStop(stop) {
		return false, userError(errors.New("card stop is invalid"))
	}
	if _, ok := canonicalPersonCode(service, owner); !ok {
		return false, userError(errors.New("card owner is invalid"))
	}
	changed := false
	err := s.write(func(tx *sql.Tx) error {
		var enabled int64
		var storedOwner, state, cardStop string
		err := tx.QueryRow(
			`SELECT enabled, card_owner, card_state, card_stop FROM services WHERE name = ?`, service).
			Scan(&enabled, &storedOwner, &state, &cardStop)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if enabled == 0 || state != cardStateEligible || cardStop != "" ||
			storedOwner == "" || storedOwner != owner {
			return nil
		}
		var sessions int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sessions WHERE service = ?`, service).Scan(&sessions); err != nil {
			return err
		}
		if sessions != 0 {
			return nil
		}
		res, err := tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = ?
			 WHERE name = ? AND card_owner = ? AND card_state = ? AND card_stop = ''`,
			cardStateSuspended, stop, service, owner, cardStateEligible)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			changed = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// GuardAgentCardStop suspends an enrolled or eligible card owner after a
// terminal failure of an assistant card attempt. It applies only while the
// stored enrollment is still that owner's, not already suspended, and no
// owner session newer than the attempt exists. An older session row is
// removed with the stop; a newer owner login or session leaves everything
// untouched. It is the wider tool-attempt guard; GuardCardStop keeps the
// stricter automatic-loop predicate.
func (s *Store) GuardAgentCardStop(service, owner, stop string, startedAt int64) (bool, error) {
	if service == "" || strings.TrimSpace(service) != service {
		return false, userError(errors.New("card stop has no valid service"))
	}
	if owner == "" {
		return false, userError(errors.New("card stop has no owner"))
	}
	if stop == "" || !validCardStop(stop) {
		return false, userError(errors.New("card stop is invalid"))
	}
	if _, ok := canonicalPersonCode(service, owner); !ok {
		return false, userError(errors.New("card owner is invalid"))
	}
	if startedAt < 0 {
		startedAt = 0
	}
	changed := false
	err := s.write(func(tx *sql.Tx) error {
		var enabled int64
		var storedOwner, state, cardStop string
		err := tx.QueryRow(
			`SELECT enabled, card_owner, card_state, card_stop FROM services WHERE name = ?`, service).
			Scan(&enabled, &storedOwner, &state, &cardStop)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if enabled == 0 || cardStop != "" || storedOwner == "" || storedOwner != owner ||
			(state != cardStateEnrolled && state != cardStateEligible) {
			return nil
		}
		var newer int64
		if startedAt > 0 {
			err = tx.QueryRow(
				`SELECT COUNT(*) FROM sessions WHERE service = ? AND (created_at >= ? OR COALESCE(auth_at, 0) >= ?)`,
				service, startedAt, startedAt).Scan(&newer)
		} else {
			err = tx.QueryRow(`SELECT COUNT(*) FROM sessions WHERE service = ?`, service).Scan(&newer)
		}
		if err != nil {
			return err
		}
		if newer != 0 {
			return nil
		}
		res, err := tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = ?
			 WHERE name = ? AND card_owner = ? AND card_state IN (?, ?) AND card_stop = ''`,
			cardStateSuspended, stop, service, owner, cardStateEnrolled, cardStateEligible)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			changed = true
			readable, derr := s.sessionSecretsReadableTx(tx, service)
			if derr != nil {
				return derr
			}
			if readable {
				if _, derr := tx.Exec(`DELETE FROM sessions WHERE service = ?`, service); derr != nil {
					return derr
				}
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// applyOwnerCardTx records the card enrollment transitions of an owner login
// save path in the caller's transaction. An explicit enrollment stores the
// verified principal key as owner and marks the service enrolled; a login by
// a different principal without enrollment suspends an existing enrollment
// without changing its enrolled owner.
func applyOwnerCardTx(tx *sql.Tx, p Principal, sess Session) error {
	if p.ID == "" {
		return userError(errors.New("login has no principal"))
	}
	var enabled int64
	var owner, state string
	err := tx.QueryRow(
		`SELECT enabled, card_owner, card_state FROM services WHERE name = ?`, sess.Service).
		Scan(&enabled, &owner, &state)
	if errors.Is(err, sql.ErrNoRows) {
		if sess.EnrollCard {
			return userError(ErrNotFound)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if owner != "" && owner != p.ID {
		// An incompatible existing owner is never replaced by a login save:
		// preserve the enrolled owner key and suspend until a fresh explicit
		// enrollment after the state is cleared.
		if state == cardStateSuspended {
			return nil
		}
		_, err = tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = ? WHERE name = ?`,
			cardStateSuspended, cardStopOwnerChanged, sess.Service)
		return err
	}
	if sess.EnrollCard {
		if !sess.LoginPerson {
			return userError(errors.New("card enrollment needs a verified person"))
		}
		if _, ok := canonicalPersonCode(sess.Service, p.ID); !ok {
			return userError(errors.New("card enrollment needs a person principal"))
		}
		if enabled == 0 {
			return userError(ErrNotFound)
		}
		_, err := tx.Exec(
			`UPDATE services SET card_owner = ?, card_state = ?, card_stop = '' WHERE name = ?`,
			p.ID, cardStateEnrolled, sess.Service)
		return err
	}
	return consumeEligibilityForSessionTx(tx, sess.Service, p, owner, state)
}

// consumeEligibilityForSessionTx records a session established outside an
// explicit card enrollment (agent or non-enrolling owner). Stale eligibility is
// consumed into enrolled for the same owner; an incompatible existing owner is
// suspended without changing the enrolled owner key.
func consumeEligibilityForSessionTx(tx *sql.Tx, service string, p Principal, owner, state string) error {
	if owner == "" || state == cardStateOff {
		return nil
	}
	if owner != p.ID {
		if state == cardStateSuspended {
			return nil
		}
		_, err := tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = ? WHERE name = ?`,
			cardStateSuspended, cardStopOwnerChanged, service)
		return err
	}
	if state == cardStateEligible {
		_, err := tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = '' WHERE name = ?`,
			cardStateEnrolled, service)
		return err
	}
	return nil
}

// consumeStaleEligibilityTx reads one service's card enrollment and consumes
// stale eligibility after a session save that does not enroll the card.
func consumeStaleEligibilityTx(tx *sql.Tx, service string, p Principal) error {
	var owner, state string
	err := tx.QueryRow(
		`SELECT card_owner, card_state FROM services WHERE name = ?`, service).
		Scan(&owner, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return consumeEligibilityForSessionTx(tx, service, p, owner, state)
}

// SaveCardLogin stores a card login. An automatic attempt requires the service
// to be enabled and card-eligible for the exact enrolled owner key, rechecks
// the pinned registry person through the standard login guard in the same
// transaction, and moves the enrollment back to enrolled on success. A
// non-automatic save follows the owner save path for enrollment intent.
func (s *Store) SaveCardLogin(p Principal, sess Session, automatic bool) error {
	if sess.Service == "" {
		return userError(errors.New("card login has no service"))
	}
	if p.ID == "" {
		return userError(errors.New("card login has no principal"))
	}
	if !sess.LoginPerson {
		return userError(errors.New("card login needs a verified person"))
	}
	if sess.PhoneHint != "" && !validPhone(sess.PhoneHint) {
		return userError(errors.New("card login has an invalid phone suggestion"))
	}
	if automatic && sess.ExpectedPersonID <= 0 {
		return userError(errors.New("automatic card login needs a positive expected person"))
	}
	sealed, serr := s.sealLogin(sess.Service, sess)
	if serr != nil {
		return serr
	}
	return s.writeClearingRoster(sess.Service, func(tx *sql.Tx) error {
		var enabled int64
		if automatic {
			var owner, state, stop string
			err := tx.QueryRow(
				`SELECT enabled, card_owner, card_state, card_stop FROM services WHERE name = ?`, sess.Service).
				Scan(&enabled, &owner, &state, &stop)
			if errors.Is(err, sql.ErrNoRows) {
				return userError(ErrNotFound)
			}
			if err != nil {
				return err
			}
			if enabled == 0 || state != cardStateEligible || stop != "" || owner == "" || owner != p.ID {
				return userError(ErrNotFound)
			}
			if err := saveLoginTx(tx, p, sess, sealed); err != nil {
				return err
			}
			res, err := tx.Exec(
				`UPDATE services SET card_state = ?, card_stop = '' WHERE name = ? AND card_state = ?`,
				cardStateEnrolled, sess.Service, cardStateEligible)
			if err != nil {
				return err
			}
			return requireOneRow(res)
		}
		err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, sess.Service).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && enabled == 0) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		if err := saveLoginTx(tx, p, sess, sealed); err != nil {
			return err
		}
		return applyOwnerCardTx(tx, p, sess)
	})
}

// SaveAgentCardLogin stores the session of a tool-started assistant card
// login. It requires the exact enrolled owner to be the verified principal,
// an enrollment in enrolled or eligible state, and rechecks the caller token's
// normal grant without MayLogin inside the same transaction. It never changes
// the enrolled owner or enrolls anyone.
func (s *Store) SaveAgentCardLogin(p Principal, sess Session, tokenID int64) error {
	if tokenID <= 0 {
		return userError(errors.New("agent card login needs a positive token id"))
	}
	if sess.Service == "" {
		return userError(errors.New("card login has no service"))
	}
	if p.ID == "" {
		return userError(errors.New("card login has no principal"))
	}
	if !sess.LoginPerson {
		return userError(errors.New("card login needs a verified person"))
	}
	if sess.ExpectedPersonID <= 0 {
		return userError(errors.New("agent card login needs a positive expected person"))
	}
	if sess.EnrollCard {
		return userError(errors.New("agent card login may not enroll card use"))
	}
	if sess.PhoneHint != "" && !validPhone(sess.PhoneHint) {
		return userError(errors.New("card login has an invalid phone suggestion"))
	}
	sealed, serr := s.sealLogin(sess.Service, sess)
	if serr != nil {
		return serr
	}
	return s.writeClearingRoster(sess.Service, func(tx *sql.Tx) error {
		var enabled int64
		err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, sess.Service).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && enabled == 0) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		var owner, state, stop string
		err = tx.QueryRow(
			`SELECT card_owner, card_state, card_stop FROM services WHERE name = ?`, sess.Service).
			Scan(&owner, &state, &stop)
		if errors.Is(err, sql.ErrNoRows) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		if owner == "" || owner != p.ID || stop != "" ||
			(state != cardStateEnrolled && state != cardStateEligible) {
			return userError(ErrNotFound)
		}
		allowed, err := canCardLoginTx(tx, tokenID, sess.Service, p.ID, s.suppressed)
		if err != nil {
			return err
		}
		if !allowed {
			return userError(ErrNotFound)
		}
		if err := saveLoginTx(tx, p, sess, sealed); err != nil {
			return err
		}
		res, err := tx.Exec(
			`UPDATE services SET card_state = ?, card_stop = ''
			 WHERE name = ? AND card_owner = ? AND card_state IN (?, ?) AND card_stop = ''`,
			cardStateEnrolled, sess.Service, p.ID, cardStateEnrolled, cardStateEligible)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// ServiceEnabled reports whether the service is enabled. An unknown name is
// not enabled.
func (s *Store) ServiceEnabled(name string) (bool, error) {
	var enabled int64
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, name).Scan(&enabled)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return enabled != 0, nil
}

// SetServiceEnabled records the enabled flag of a service, with its audit row
// when one is given.
func (s *Store) SetServiceEnabled(name string, enabled bool, audit *AuditRow) error {
	fn := func(tx *sql.Tx) error {
		if err := upsertService(tx, name, enabled); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	}
	if !enabled {
		return s.writeClearingRoster(name, fn)
	}
	return s.write(fn)
}

// DisableService clears the enabled flag and deletes the session row (not the
// principal) in one transaction, with its audit row when one is given.
func (s *Store) DisableService(name string, audit *AuditRow) error {
	return s.writeClearingRoster(name, func(tx *sql.Tx) error {
		if err := upsertService(tx, name, false); err != nil {
			return err
		}
		readable, derr := s.sessionSecretsReadableTx(tx, name)
		if derr != nil {
			return derr
		}
		if readable {
			if _, err := tx.Exec(`DELETE FROM sessions WHERE service = ?`, name); err != nil {
				return err
			}
		}
		return insertAudit(tx, audit)
	})
}

// upsertService writes the enabled flag of one service. Disabling a service
// clears its confirmed grant scope in the same transaction, so re-enabling it
// alone cannot reactivate selector rules from cached rows.
func upsertService(tx *sql.Tx, name string, enabled bool) error {
	flag := 0
	if enabled {
		flag = 1
	}
	if _, err := tx.Exec(
		`INSERT INTO services(name, enabled) VALUES(?, ?)
		 ON CONFLICT(name) DO UPDATE SET enabled = excluded.enabled`, name, flag); err != nil {
		return err
	}
	if !enabled {
		if _, err := tx.Exec(
			`UPDATE services SET card_owner = '', card_state = 'off', card_stop = '' WHERE name = ?`,
			name); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM grant_scope WHERE service = ?`, name); err != nil {
			return err
		}
	}
	return nil
}

// SaveOwnerLogin stores a principal and session together, only while the
// owner contact is still the revision the stored push pinned and its resolved
// identity is the logging-in person. A cleared, edited or differently
// resolved owner contact refuses the save and nothing is written.
func (s *Store) SaveOwnerLogin(p Principal, sess Session, contactRevision int64) error {
	if contactRevision <= 0 {
		return userError(errors.New("owner login needs a positive contact revision"))
	}
	if sess.Service == "" {
		return userError(errors.New("owner login has no service"))
	}
	if !sess.LoginPerson {
		return userError(errors.New("owner login needs a verified person"))
	}
	if sess.PhoneHint != "" && !validPhone(sess.PhoneHint) {
		return userError(errors.New("owner login has an invalid phone suggestion"))
	}
	sealed, serr := s.sealLogin(sess.Service, sess)
	if serr != nil {
		return serr
	}
	return s.writeClearingRoster(sess.Service, func(tx *sql.Tx) error {
		contact, _, _, err := resolvedContacts(tx)
		if err != nil {
			return err
		}
		if contact.Revision != contactRevision {
			return userError(errors.New("owner login details changed"))
		}
		code, ok := canonicalPersonCode(sess.Service, p.ID)
		if !ok || contact.IDCode == "" || code != contact.IDCode {
			return userError(errors.New("owner login does not match the owner contact"))
		}
		if err := saveLoginTx(tx, p, sess, sealed); err != nil {
			return err
		}
		return applyOwnerCardTx(tx, p, sess)
	})
}

// SaveAgentLogin stores an agent login after rechecking the enabled service,
// the starter token's live authorization, the expected owner and the pinned
// contact revision inside the session write transaction. Every refusal is
// ErrNotFound and changes nothing.
func (s *Store) SaveAgentLogin(p Principal, sess Session, tokenID, contactRevision int64) error {
	if tokenID <= 0 {
		return userError(errors.New("agent login needs a positive token id"))
	}
	if contactRevision < 0 {
		return userError(errors.New("agent login contact revision is invalid"))
	}
	if sess.Service == "" {
		return userError(errors.New("agent login has no service"))
	}
	if !sess.LoginPerson {
		return userError(errors.New("agent login needs a verified person"))
	}
	if sess.ExpectedPersonID <= 0 {
		return userError(errors.New("agent login needs a positive expected person"))
	}
	if sess.PhoneHint != "" && !validPhone(sess.PhoneHint) {
		return userError(errors.New("agent login has an invalid phone suggestion"))
	}
	if sess.EnrollCard {
		return userError(errors.New("agent login may not enroll card use"))
	}
	sealed, serr := s.sealLogin(sess.Service, sess)
	if serr != nil {
		return serr
	}
	return s.writeClearingRoster(sess.Service, func(tx *sql.Tx) error {
		var enabled int64
		err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, sess.Service).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && enabled == 0) {
			return userError(ErrNotFound)
		}
		if err != nil {
			return err
		}
		allowed, err := canLoginTx(tx, tokenID, sess.Service, p.ID, s.suppressed)
		if err != nil {
			return err
		}
		if !allowed {
			return userError(ErrNotFound)
		}
		if contactRevision > 0 {
			contact, _, _, err := resolvedContacts(tx)
			if errors.Is(err, ErrNotFound) {
				return userError(ErrNotFound)
			}
			if err != nil {
				return err
			}
			if contact.Revision != contactRevision {
				return userError(ErrNotFound)
			}
			code, ok := canonicalPersonCode(sess.Service, p.ID)
			if !ok || contact.IDCode == "" || contact.IDCode != code {
				return userError(ErrNotFound)
			}
			if contact.PersonID > 0 && contact.PersonID != sess.ExpectedPersonID {
				return userError(ErrNotFound)
			}
		}
		if err := saveLoginTx(tx, p, sess, sealed); err != nil {
			return err
		}
		return consumeStaleEligibilityTx(tx, sess.Service, p)
	})
}

// SaveLogin stores the principal and the session in one transaction. The
// principal's updated_at is the session's creation time.
func (s *Store) SaveLogin(p Principal, sess Session) error {
	sealed, serr := s.sealLogin(sess.Service, sess)
	if serr != nil {
		return serr
	}
	return s.writeClearingRoster(sess.Service, func(tx *sql.Tx) error {
		if err := saveLoginTx(tx, p, sess, sealed); err != nil {
			return err
		}
		return applyOwnerCardTx(tx, p, sess)
	})
}

// guardLoginPersonTx is the shared transactional predicate of a guarded login
// save. It requires a nonzero expected person reference captured before the
// attempt, a verified person, the authenticated code matching that existing
// identity and the service's current principal row matching both. It runs
// before any write and never creates a person row to justify a match.
func guardLoginPersonTx(tx *sql.Tx, p Principal, sess Session) error {
	if sess.ExpectedPersonID < 0 {
		return userError(errors.New("login expected person reference is invalid"))
	}
	if sess.ExpectedPersonID == 0 {
		return nil
	}
	if !sess.LoginPerson {
		return userError(errors.New("guarded login needs a verified person"))
	}
	code, ok := canonicalPersonCode(sess.Service, p.ID)
	if !ok {
		return userError(ErrNotFound)
	}
	var expectedCode string
	err := tx.QueryRow(
		`SELECT personal_code FROM known_identities WHERE person_id = ?`, sess.ExpectedPersonID).
		Scan(&expectedCode)
	if errors.Is(err, sql.ErrNoRows) {
		return userError(ErrNotFound)
	}
	if err != nil {
		return err
	}
	if expectedCode != code {
		return userError(ErrNotFound)
	}
	personID, err := loginPersonTx(tx, sess.Service, p.ID)
	if err != nil {
		return err
	}
	if personID != sess.ExpectedPersonID {
		return userError(ErrNotFound)
	}
	return nil
}

// sealedLogin holds the encrypted session secrets prepared before the write
// transaction, so the store never takes the keyring lock while holding its own.
type sealedLogin struct {
	cookies string
	landing any
}

func (s *Store) sealLogin(service string, sess Session) (sealedLogin, error) {
	encoded, err := encodeCookies(sess.Cookies)
	if err != nil {
		return sealedLogin{}, userError(err)
	}
	cookies, err := s.encryptSessionCookies(service, encoded)
	if err != nil {
		return sealedLogin{}, err
	}
	var landing any
	if sess.LandingValue != "" {
		sealed, err := s.encryptSessionLanding(service, sess.LandingValue)
		if err != nil {
			return sealedLogin{}, err
		}
		landing = sealed
	}
	return sealedLogin{cookies: cookies, landing: landing}, nil
}

// saveLoginTx writes the principal row, the optional verified-person
// observation and the session row in the caller's transaction. It is the one
// login save path every guarded save shares: a failed write leaves neither
// the session nor an identity observation behind. The observation is recorded
// only when sess.LoginPerson is set and the principal key is a canonical person
// code for the service; opaque keys and companies are skipped.
func saveLoginTx(tx *sql.Tx, p Principal, sess Session, sealed sealedLogin) error {
	if sess.PhoneHint != "" && !validPhone(sess.PhoneHint) {
		return userError(errors.New("login phone hint is not a valid phone number"))
	}
	if err := guardLoginPersonTx(tx, p, sess); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO principals(service, id, name, updated_at) VALUES(?, ?, ?, ?)
		 ON CONFLICT(service) DO UPDATE SET id = excluded.id, name = excluded.name, updated_at = excluded.updated_at`,
		sess.Service, p.ID, p.Name, sess.CreatedAt); err != nil {
		return err
	}
	var scopePersonID int64
	if sess.LoginPerson {
		if code, ok := canonicalPersonCode(sess.Service, p.ID); ok {
			personID, err := mergePerson(tx, sess.Service, rolePrincipal, code, p.Name, sess.CreatedAt)
			if err != nil {
				return err
			}
			if sess.ExpectedPersonID > 0 && personID != sess.ExpectedPersonID {
				return userError(ErrNotFound)
			}
			if sess.PhoneHint != "" {
				if err := storePhoneHint(tx, personID, sess.PhoneHint); err != nil {
					return err
				}
			}
			scopePersonID = personID
		}
	}
	if err := confirmLoginScopeTx(tx, sess.Service, scopePersonID); err != nil {
		return err
	}
	_, err := tx.Exec(
		`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at, landing_value, landing_origin)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(service) DO UPDATE SET user_agent = excluded.user_agent, cookies = excluded.cookies,
			expires_at = excluded.expires_at, refreshed_at = excluded.refreshed_at,
			unsettled_since = excluded.unsettled_since, created_at = excluded.created_at,
			binding = excluded.binding, auth_at = excluded.auth_at, landing_value = excluded.landing_value,
			landing_origin = excluded.landing_origin`,
		sess.Service, sess.UserAgent, sealed.cookies, sess.ExpiresAt, sess.RefreshedAt,
		nullableSeconds(sess.UnsettledSince), sess.CreatedAt,
		nullableText(sess.Binding), nullableSeconds(sess.AuthAt), sealed.landing,
		nullableText(sess.LandingOrigin))
	return err
}

// LoadSession returns the stored session of a service. A row whose columns
// cannot be decoded is ErrCorrupt; a query that failed is that error.
func (s *Store) LoadSession(service string) (Session, error) {
	sess := Session{Service: service}
	err := s.read(func(tx *sql.Tx) error {
		// The integer columns are scanned as driver values and decoded here, so
		// that a stored value that is not a number reads as ErrCorrupt instead
		// of as a scan error.
		var rawCookies string
		var expiresAt, refreshedAt, unsettledSince, createdAt, binding, authAt, landingValue, landingOrigin any
		if err := tx.QueryRow(
			`SELECT user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at, landing_value, landing_origin
			 FROM sessions WHERE service = ?`, service).
			Scan(&sess.UserAgent, &rawCookies, &expiresAt, &refreshedAt, &unsettledSince, &createdAt, &binding, &authAt, &landingValue, &landingOrigin); err != nil {
			return err
		}
		var ok bool
		if sess.ExpiresAt, ok = requiredSeconds(expiresAt); !ok {
			return corruptSession(service, "expires_at")
		}
		if sess.RefreshedAt, ok = requiredSeconds(refreshedAt); !ok {
			return corruptSession(service, "refreshed_at")
		}
		if sess.UnsettledSince, ok = optionalSeconds(unsettledSince); !ok {
			return corruptSession(service, "unsettled_since")
		}
		if sess.CreatedAt, ok = requiredSeconds(createdAt); !ok {
			return corruptSession(service, "created_at")
		}
		if sess.Binding, ok = optionalText(binding); !ok {
			return corruptSession(service, "binding")
		}
		if sess.AuthAt, ok = optionalSeconds(authAt); !ok {
			return corruptSession(service, "auth_at")
		}
		if landingValue == nil {
			sess.LandingValue = ""
		} else {
			rawLanding, isText := landingValue.(string)
			if !isText {
				return corruptSession(service, "landing_value")
			}
			plain, derr := s.decryptSessionLanding(service, rawLanding)
			if derr != nil {
				return sessionSecretError(service, "landing_value", derr)
			}
			sess.LandingValue = plain
		}
		if sess.LandingOrigin, ok = optionalText(landingOrigin); !ok {
			return corruptSession(service, "landing_origin")
		}
		plainCookies, derr := s.decryptSessionCookies(service, rawCookies)
		if derr != nil {
			return sessionSecretError(service, "cookies", derr)
		}
		cookies, err := decodeCookies(plainCookies)
		if err != nil {
			return corruptSession(service, "cookies")
		}
		sess.Cookies = cookies
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

// LoadPrincipal returns the stored principal of a service.
func (s *Store) LoadPrincipal(service string) (Principal, error) {
	var p Principal
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT id, name FROM principals WHERE service = ?`, service).Scan(&p.ID, &p.Name)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, ErrNotFound
	}
	if err != nil {
		return Principal{}, err
	}
	return p, nil
}

// UpdateSessionState writes the mutable state of exactly one existing stored
// session — its cookies, expiry, refresh time and unsettled flag — as one
// snapshot. It preserves the row's original creation time, user agent, binding,
// authentication anchor, landing secret and landing origin, and refuses a
// missing row instead of inserting one.
func (s *Store) UpdateSessionState(row Session) error {
	if row.Service == "" {
		return userError(errors.New("session update has no service"))
	}
	if row.ExpiresAt < 0 || row.RefreshedAt < 0 || row.UnsettledSince < 0 {
		return userError(errors.New("session update has a negative time"))
	}
	encoded, err := encodeCookies(row.Cookies)
	if err != nil {
		return userError(err)
	}
	sealed, err := s.encryptSessionCookies(row.Service, encoded)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE sessions SET cookies = ?, expires_at = ?, refreshed_at = ?, unsettled_since = ?
			 WHERE service = ?`,
			sealed, row.ExpiresAt, row.RefreshedAt, nullableSeconds(row.UnsettledSince), row.Service)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// UpdateCookies replaces the cookies of a stored session.
func (s *Store) UpdateCookies(service string, cookies []Cookie) error {
	encoded, err := encodeCookies(cookies)
	if err != nil {
		return userError(err)
	}
	sealed, err := s.encryptSessionCookies(service, encoded)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE sessions SET cookies = ? WHERE service = ?`, sealed, service)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// UpdateExpiry replaces the expiry of a stored session.
func (s *Store) UpdateExpiry(service string, expiresAt, refreshedAt int64) error {
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE sessions SET expires_at = ?, refreshed_at = ? WHERE service = ?`,
			expiresAt, refreshedAt, service)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// SetUnsettled sets or clears (since 0) the unsettled flag of a stored session.
func (s *Store) SetUnsettled(service string, since int64) error {
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE sessions SET unsettled_since = ? WHERE service = ?`,
			nullableSeconds(since), service)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// DeleteSession deletes the session row of a service, keeping the principal.
// Deleting a session that is not there is not an error.
func (s *Store) DeleteSession(service string) error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM sessions WHERE service = ?`, service)
		return err
	})
}

// requireOneRow turns an UPDATE that matched nothing into a caller error.
func requireOneRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return userError(ErrNotFound)
	}
	return nil
}

// nullableText is a TEXT column where the empty string means "no value":
// SQLite stores it as NULL.
func nullableText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// optionalText decodes a TEXT column that may be NULL; NULL is the empty
// string.
func optionalText(v any) (string, bool) {
	if v == nil {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

// nullableSeconds is the column value of a Unix-seconds field where 0 means "no
// value": SQLite stores it as NULL.
func nullableSeconds(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// requiredSeconds decodes a NOT NULL Unix-seconds column.
func requiredSeconds(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}

// optionalSeconds decodes an integer column that may be NULL; NULL is 0.
func optionalSeconds(v any) (int64, bool) {
	if v == nil {
		return 0, true
	}
	return requiredSeconds(v)
}

// corruptSession is the error of a stored session row that cannot be decoded.
// It names the column, never its value: cookies carry session secrets.
func corruptSession(service, field string) error {
	return fmt.Errorf("unreadable session for service %q: %s: %w", service, field, ErrCorrupt)
}

// encodeCookies is the cookies column of a session. A nil slice becomes "[]":
// the column is NOT NULL and always holds a JSON array.
func encodeCookies(cookies []Cookie) (string, error) {
	if cookies == nil {
		cookies = []Cookie{}
	}
	data, err := json.Marshal(cookies)
	if err != nil {
		return "", fmt.Errorf("encoding cookies: %w", err)
	}
	return string(data), nil
}

// decodeCookies reads the cookies column of a session. The value has to be a
// JSON array: "null" is valid JSON but not a cookie list.
func decodeCookies(raw string) ([]Cookie, error) {
	var cookies *[]Cookie
	if err := json.Unmarshal([]byte(raw), &cookies); err != nil {
		return nil, err
	}
	if cookies == nil {
		return nil, errors.New("cookies is not a JSON array")
	}
	return *cookies, nil
}
