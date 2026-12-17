package store

import (
	"database/sql"
	"errors"
	"sort"
)

// The three selector values a Grant may carry. An empty Selector marks a
// legacy exact (service, principal, actor) triple.
const (
	GrantSelf           = "self"
	GrantPerson         = "person"
	GrantAllRepresented = "all_represented"
)

// ruleKey identifies one selector rule of a token, exactly the columns of the
// unique index one_grant_rule: token, service, selector and person reference.
// The token id is supplied by the query; within one token's list the three
// fields below are the key.
type ruleKey struct {
	service  string
	selector string
	personID int64
}

// ruleKeyFor returns the uniqueness key of a selector rule.
func ruleKeyFor(g Grant) ruleKey {
	return ruleKey{service: g.Service, selector: g.Selector, personID: g.PersonID}
}

// selectorWord reports whether s is one of the reserved selector words that
// may never be stored as an actor or principal id.
func selectorWord(s string) bool {
	switch s {
	case GrantSelf, GrantPerson, GrantAllRepresented:
		return true
	default:
		return false
	}
}

// knownPersonExists reports whether personID is a row of the shared registry.
func knownPersonExists(tx *sql.Tx, personID int64) (bool, error) {
	var n int64
	if err := tx.QueryRow(
		`SELECT count(*) FROM known_identities WHERE person_id = ?`, personID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// validateGrantShape validates one Grant of either kind before anything is
// written. Errors are caller errors with fixed messages: no actor id, personal
// code or whole grant is ever echoed.
func validateGrantShape(tx *sql.Tx, g Grant) error {
	if g.Service == "" {
		return userError(errors.New("a grant has no service"))
	}
	if err := validateGrantTools(g.Tools); err != nil {
		return err
	}
	if g.Selector == "" {
		if g.PrincipalID == "" || g.ActorID == "" {
			return userError(errors.New("a legacy grant needs a principal and an actor"))
		}
		if selectorWord(g.PrincipalID) || selectorWord(g.ActorID) {
			return userError(errors.New("a legacy grant has a selector word in an actor id"))
		}
		if g.PersonID != 0 || g.OwnerID != 0 {
			return userError(errors.New("a legacy grant has selector fields"))
		}
		return nil
	}
	if g.PrincipalID != "" || g.ActorID != "" {
		return userError(errors.New("a selector rule has no principal or actor id"))
	}
	if g.OwnerID < 0 {
		return userError(errors.New("a grant rule has an invalid owner reference"))
	}
	switch g.Selector {
	case GrantSelf, GrantAllRepresented:
		if g.PersonID != 0 {
			return userError(errors.New("a symbolic grant rule has a person reference"))
		}
	case GrantPerson:
		if g.PersonID <= 0 {
			return userError(errors.New("a named-person grant rule needs a person reference"))
		}
		ok, err := knownPersonExists(tx, g.PersonID)
		if err != nil {
			return err
		}
		if !ok {
			return userError(errors.New("a grant rule refers to an unknown person"))
		}
	default:
		return userError(errors.New("a grant rule has an unknown selector"))
	}
	if g.OwnerID > 0 {
		ok, err := knownPersonExists(tx, g.OwnerID)
		if err != nil {
			return err
		}
		if !ok {
			return userError(errors.New("a grant rule refers to an unknown owner"))
		}
	}
	return nil
}

// readRulePins reads the owner pins of a token's selector rules before an
// edit. A rule with a NULL owner_id is recorded with pin zero.
func readRulePins(tx *sql.Tx, tokenID int64) (map[ruleKey]int64, error) {
	rows, err := tx.Query(
		`SELECT service, selector, person_id, owner_id FROM grant_rules WHERE token_id = ?`, tokenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pins := make(map[ruleKey]int64)
	for rows.Next() {
		var service, selector string
		var personID, ownerID sql.NullInt64
		if err := rows.Scan(&service, &selector, &personID, &ownerID); err != nil {
			return nil, err
		}
		key := ruleKey{service: service, selector: selector}
		if personID.Valid {
			key.personID = personID.Int64
		}
		pins[key] = ownerID.Int64
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pins, nil
}

// resolveRuleOwner returns the owner pin to store for a selector rule.
// previous holds the pins of the token's rules before an edit and is nil on
// create. A bound owner is immutable; an explicit owner must be a verified
// owner candidate; an omitted owner is bound only when exactly one verified
// owner exists; and with no verified owner the rule stays explicitly unbound
// until the first human owner enrollment.
func resolveRuleOwner(tx *sql.Tx, g Grant, previous map[ruleKey]int64) (int64, error) {
	if previous != nil {
		if old, had := previous[ruleKeyFor(g)]; had && old > 0 {
			if g.OwnerID != 0 && g.OwnerID != old {
				return 0, userError(errors.New("a grant rule's owner is already bound"))
			}
			return old, nil
		}
	}
	if g.OwnerID > 0 {
		candidates, err := ownerCandidateIDs(tx)
		if err != nil {
			return 0, err
		}
		if !containsPersonID(candidates, g.OwnerID) {
			return 0, userError(errors.New("a grant rule's owner is not a verified owner"))
		}
		return g.OwnerID, nil
	}
	candidates, err := ownerCandidateIDs(tx)
	if err != nil {
		return 0, err
	}
	switch len(candidates) {
	case 0:
		return 0, nil
	case 1:
		return candidates[0], nil
	default:
		return 0, userError(errors.New("a grant rule needs an explicit owner choice"))
	}
}

// containsPersonID reports whether ids contains want.
func containsPersonID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// insertGrantRules writes the validated selector rules of one token and their
// tool rows. owners[i] is the resolved owner pin of rules[i].
func insertGrantRules(tx *sql.Tx, tokenID int64, rules []Grant, owners []int64) error {
	for i, g := range rules {
		write := 0
		if grantWrites(g) {
			write = 1
		}
		limited := 0
		if g.Tools != nil {
			limited = 1
		}
		var personID any
		if g.Selector == GrantPerson {
			personID = g.PersonID
		}
		var ownerID any
		if owners[i] > 0 {
			ownerID = owners[i]
		}
		res, err := tx.Exec(
			`INSERT INTO grant_rules(token_id, service, selector, person_id, owner_id, write, limited)
			 VALUES(?, ?, ?, ?, ?, ?, ?)`,
			tokenID, g.Service, g.Selector, personID, ownerID, write, limited)
		if err != nil {
			return err
		}
		ruleID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, tool := range g.Tools {
			toolWrite := 0
			if tool.Write {
				toolWrite = 1
			}
			if _, err := tx.Exec(
				`INSERT INTO grant_rule_tools(rule_id, tool, write) VALUES(?, ?, ?)`,
				ruleID, tool.Name, toolWrite); err != nil {
				return err
			}
		}
	}
	return nil
}

// EffectiveGrants returns the exact local grants the token confers right now.
// Legacy exact triples are returned under their existing rules. Each selector
// rule is expanded separately into ordinary exact local triples, only when its
// service is enabled, its owner pin matches the current confirmed scope owner,
// and the scope matches the service's current verified principal. Unresolved
// selectors never become wildcard triples. The saved configuration is not
// modified.
func (s *Store) EffectiveGrants(tokenID int64) ([]Grant, error) {
	if tokenID <= 0 {
		return nil, userError(errors.New("token id is invalid"))
	}
	var grants []Grant
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.readLocked(func(tx *sql.Tx) error {
		var err error
		grants, err = effectiveGrantsTx(tx, tokenID, s.suppressed)
		return err
	})
	if err != nil {
		return nil, err
	}
	return grants, nil
}

// effectiveScope is the confirmed activation state of one service within one
// read snapshot.
type effectiveScope struct {
	principalID string
	ownerID     int64
	ready       bool
}

// effectiveGrantsTx is the transaction-local form of EffectiveGrants, shared
// with the guarded predicates of later tasks. suppressed is the caller's
// in-memory suppression snapshot and only removes selector expansions, never
// legacy exact grants.
func effectiveGrantsTx(tx *sql.Tx, tokenID int64, suppressed map[string]bool) ([]Grant, error) {
	exact, err := scanExactGrants(tx, tokenID)
	if err != nil {
		return nil, err
	}
	rules, err := scanGrantRules(tx, tokenID)
	if err != nil {
		return nil, err
	}
	out := make([]Grant, 0, len(exact))
	out = append(out, exact...)
	scopes := make(map[string]*effectiveScope)
	for _, rule := range rules {
		if rule.OwnerID <= 0 {
			continue
		}
		sc, cached := scopes[rule.Service]
		if !cached {
			sc, err = loadEffectiveScope(tx, rule.Service)
			if err != nil {
				return nil, err
			}
			scopes[rule.Service] = sc
		}
		if sc == nil || sc.ownerID != rule.OwnerID {
			continue
		}
		var targets []string
		switch rule.Selector {
		case GrantSelf:
			targets = []string{sc.principalID}
		case GrantPerson:
			targets, err = personRuleTargets(tx, rule, sc)
		case GrantAllRepresented:
			targets, err = allRepresentedTargets(tx, rule, sc)
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, actorID := range targets {
			if suppressed[rule.Service] && actorID != sc.principalID {
				continue
			}
			out = append(out, expandedGrant(rule, sc.principalID, actorID))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return effectiveGrantLess(out[i], out[j]) })
	return out, nil
}

// loadEffectiveScope resolves whether a service can activate selector rules
// right now: the service is enabled, a scope row is confirmed for its current
// principal's verified registry person, and the current stored principal still
// resolves to that same person. Anything less is nil, keeping the rules inert.
func loadEffectiveScope(tx *sql.Tx, service string) (*effectiveScope, error) {
	var enabled int64
	err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, service).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if enabled == 0 {
		return nil, nil
	}
	var ownerID int64
	var ready int64
	err = tx.QueryRow(`SELECT owner_id, roster_ready FROM grant_scope WHERE service = ?`, service).
		Scan(&ownerID, &ready)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var principalID string
	err = tx.QueryRow(`SELECT id FROM principals WHERE service = ?`, service).Scan(&principalID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	personID, err := loginPersonTx(tx, service, principalID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if personID != ownerID {
		return nil, nil
	}
	return &effectiveScope{principalID: principalID, ownerID: ownerID, ready: ready != 0}, nil
}

// actorRowsTx reads the accepted cache rows of one principal in a stable order.
func actorRowsTx(tx *sql.Tx, service, principalID string) ([]ActorRow, error) {
	return scanActorRows(tx,
		`SELECT id, name, kind, relation, switchable, checked_at FROM actors
		 WHERE service = ? AND principal_id = ? ORDER BY id`, service, principalID)
}

// eligibleRepresented reports whether one cached actor row is an eligible
// represented person of the principal: a person with a canonical code, not the
// principal itself, and not refused. Unknown switchability stays eligible; the
// ordinary switch and live read-back decide the actual data access.
func eligibleRepresented(service string, row ActorRow, principalCode string) (string, bool) {
	if row.Kind != "person" {
		return "", false
	}
	if row.Switchable != "yes" && row.Switchable != "unknown" {
		return "", false
	}
	code, ok := canonicalPersonCode(service, row.ID)
	if !ok || code == "" {
		return "", false
	}
	if principalCode != "" && code == principalCode {
		return "", false
	}
	return code, true
}

// personRuleTargets expands one named-person rule against the confirmed scope.
// The same registry person as the principal matches the principal itself on a
// trusted login alone; any other person requires fresh represented membership
// and the exact target actor code.
func personRuleTargets(tx *sql.Tx, rule Grant, sc *effectiveScope) ([]string, error) {
	if rule.PersonID == sc.ownerID {
		return []string{sc.principalID}, nil
	}
	if !sc.ready {
		return nil, nil
	}
	var code string
	err := tx.QueryRow(`SELECT personal_code FROM known_identities WHERE person_id = ?`, rule.PersonID).Scan(&code)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	principalCode, _ := canonicalPersonCode(rule.Service, sc.principalID)
	if code == "" || (principalCode != "" && code == principalCode) {
		return nil, nil
	}
	rows, err := actorRowsTx(tx, rule.Service, sc.principalID)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, row := range rows {
		actorCode, ok := eligibleRepresented(rule.Service, row, principalCode)
		if ok && actorCode == code {
			targets = append(targets, row.ID)
		}
	}
	return targets, nil
}

// allRepresentedTargets expands one all_represented rule over the currently
// accepted represented people of the principal.
func allRepresentedTargets(tx *sql.Tx, rule Grant, sc *effectiveScope) ([]string, error) {
	if !sc.ready {
		return nil, nil
	}
	principalCode, _ := canonicalPersonCode(rule.Service, sc.principalID)
	rows, err := actorRowsTx(tx, rule.Service, sc.principalID)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, row := range rows {
		if _, ok := eligibleRepresented(rule.Service, row, principalCode); ok {
			targets = append(targets, row.ID)
		}
	}
	return targets, nil
}

// expandedGrant turns one selector rule into an ordinary exact local triple,
// keeping its write bit and tool limits and no selector configuration.
func expandedGrant(rule Grant, principalID, actorID string) Grant {
	g := Grant{Service: rule.Service, PrincipalID: principalID, ActorID: actorID, Write: rule.Write}
	if rule.Tools != nil {
		g.Tools = make([]ToolAccess, len(rule.Tools))
		copy(g.Tools, rule.Tools)
	}
	return g
}

// effectiveGrantLess orders effective grants deterministically without
// comparing any identity value for display.
func effectiveGrantLess(a, b Grant) bool {
	if a.Service != b.Service {
		return a.Service < b.Service
	}
	if a.PrincipalID != b.PrincipalID {
		return a.PrincipalID < b.PrincipalID
	}
	if a.ActorID != b.ActorID {
		return a.ActorID < b.ActorID
	}
	if a.Write != b.Write {
		return !a.Write
	}
	if (a.Tools == nil) != (b.Tools == nil) {
		return a.Tools == nil
	}
	if len(a.Tools) != len(b.Tools) {
		return len(a.Tools) < len(b.Tools)
	}
	for k := range a.Tools {
		if a.Tools[k].Name != b.Tools[k].Name {
			return a.Tools[k].Name < b.Tools[k].Name
		}
		if a.Tools[k].Write != b.Tools[k].Write {
			return !a.Tools[k].Write
		}
	}
	if a.Selector != b.Selector {
		return a.Selector < b.Selector
	}
	if a.PersonID != b.PersonID {
		return a.PersonID < b.PersonID
	}
	return a.OwnerID < b.OwnerID
}

// ConfirmGrantScope records the verified owner scope of one service after a
// verified recovery of its current stored principal. A callback for a
// principal that is no longer current is ignored; a principal without a
// verified registry person clears the scope so its selectors stay inert. A
// verified person scope starts with represented readiness cleared until a
// successful principal-scoped roster replacement marks it ready.
func (s *Store) ConfirmGrantScope(service, principalID string) error {
	if service == "" {
		return userError(errors.New("grant scope has no service"))
	}
	if principalID == "" {
		return userError(errors.New("grant scope has no principal"))
	}
	return s.writeClearingRosterIf(service, func(tx *sql.Tx) (bool, error) {
		return confirmGrantScopeTx(tx, service, principalID)
	})
}

// writeClearingRosterIf runs fn in one transaction under the store mutex and,
// only when the transaction commits and fn reports a reset, clears the pending
// in-memory suppression of the service.
func (s *Store) writeClearingRosterIf(service string, fn func(tx *sql.Tx) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	reset := false
	err := s.writeLocked(func(tx *sql.Tx) error {
		var err error
		reset, err = fn(tx)
		return err
	})
	if err != nil {
		return err
	}
	if reset {
		delete(s.suppressed, service)
	}
	return nil
}

// writeClearingRoster is writeClearingRosterIf for transactions that always
// perform a readiness reset when they commit.
func (s *Store) writeClearingRoster(service string, fn func(tx *sql.Tx) error) error {
	return s.writeClearingRosterIf(service, func(tx *sql.Tx) (bool, error) {
		return true, fn(tx)
	})
}

// ClearRosterReady clears represented readiness of one service while keeping
// its confirmed owner. A new recovery generation calls it before entering the
// recovering state, so cached actors cannot keep represented grants effective
// until a fresh principal-scoped discovery succeeds. Pending suppression is
// cleared only after this reset transaction commits successfully.
func (s *Store) ClearRosterReady(service string) error {
	if service == "" {
		return userError(errors.New("grant scope has no service"))
	}
	return s.writeClearingRoster(service, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE grant_scope SET roster_ready = 0 WHERE service = ?`, service)
		return err
	})
}

// SuppressRoster marks represented grants of one service as suppressed in Go
// memory under the store mutex. EffectiveGrants excludes represented selector
// actors for that service while the marker is present. The marker does not
// depend on any SQLite write and is cleared only after a readiness reset
// transaction commits successfully.
func (s *Store) SuppressRoster(service string) error {
	if service == "" {
		return userError(errors.New("grant scope has no service"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.suppressed == nil {
		s.suppressed = make(map[string]bool)
	}
	s.suppressed[service] = true
	return nil
}

// confirmGrantScopeTx is the transaction-local form of ConfirmGrantScope. It
// reports whether the transaction performs a readiness reset.
func confirmGrantScopeTx(tx *sql.Tx, service, principalID string) (bool, error) {
	var current string
	err := tx.QueryRow(`SELECT id FROM principals WHERE service = ?`, service).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current != principalID {
		return false, nil
	}
	personID, err := loginPersonTx(tx, service, principalID)
	if errors.Is(err, ErrNotFound) {
		if _, derr := tx.Exec(`DELETE FROM grant_scope WHERE service = ?`, service); derr != nil {
			return false, derr
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// A duplicate confirmation for the same current owner is idempotent and
	// keeps an already confirmed roster. Readiness resets belong to a new login
	// or recovery generation, not to a repeated callback.
	var existingOwner int64
	err = tx.QueryRow(`SELECT owner_id FROM grant_scope WHERE service = ?`, service).Scan(&existingOwner)
	if err == nil && existingOwner == personID {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if _, err := writeGrantScopeTx(tx, service, personID); err != nil {
		return false, err
	}
	return true, nil
}

// writeGrantScopeTx writes the confirmed owner of one enabled service with
// represented readiness cleared and reports whether a scope was written. A
// disabled service cannot establish a scope: any previous scope row is removed
// instead.
func writeGrantScopeTx(tx *sql.Tx, service string, personID int64) (bool, error) {
	var enabled int64
	err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, service).Scan(&enabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if errors.Is(err, sql.ErrNoRows) || enabled == 0 {
		_, derr := tx.Exec(`DELETE FROM grant_scope WHERE service = ?`, service)
		return false, derr
	}
	_, err = tx.Exec(
		`INSERT INTO grant_scope(service, owner_id, roster_ready) VALUES(?, ?, 0)
		 ON CONFLICT(service) DO UPDATE SET owner_id = excluded.owner_id, roster_ready = 0`,
		service, personID)
	return err == nil, err
}

// confirmLoginScopeTx confirms the service scope inside the login save
// transaction. A login whose principal proved a person with a canonical code
// writes that person as the scope owner with represented readiness cleared, and
// pins any still-unbound selector rules when this is the only verified owner.
// Any other login clears the confirmed scope for the service.
func confirmLoginScopeTx(tx *sql.Tx, service string, personID int64) error {
	if personID <= 0 {
		_, err := tx.Exec(`DELETE FROM grant_scope WHERE service = ?`, service)
		return err
	}
	written, err := writeGrantScopeTx(tx, service, personID)
	if err != nil || !written {
		return err
	}
	return pinUnboundGrantRulesTx(tx, personID)
}

// pinUnboundGrantRulesTx pins selector rules left explicitly unbound to the
// first successful human owner enrollment, never guessing between owners.
func pinUnboundGrantRulesTx(tx *sql.Tx, personID int64) error {
	if personID <= 0 {
		return nil
	}
	candidates, err := ownerCandidateIDs(tx)
	if err != nil {
		return err
	}
	if len(candidates) != 1 || candidates[0] != personID {
		return nil
	}
	_, err = tx.Exec(`UPDATE grant_rules SET owner_id = ? WHERE owner_id IS NULL`, personID)
	return err
}

// markRosterReadyTx marks the confirmed scope ready inside a successful
// principal-scoped actor-cache replacement. A replacement for a principal that
// is not current is a stale callback and leaves the scope untouched; a roster
// whose verified person no longer matches the scope owner clears readiness.
func markRosterReadyTx(tx *sql.Tx, service, principalID string) error {
	var current string
	err := tx.QueryRow(`SELECT id FROM principals WHERE service = ?`, service).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if current != principalID {
		return nil
	}
	var ownerID int64
	err = tx.QueryRow(`SELECT owner_id FROM grant_scope WHERE service = ?`, service).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	personID, err := loginPersonTx(tx, service, principalID)
	if errors.Is(err, ErrNotFound) {
		_, uerr := tx.Exec(`UPDATE grant_scope SET roster_ready = 0 WHERE service = ?`, service)
		return uerr
	}
	if err != nil {
		return err
	}
	ready := int64(0)
	if personID == ownerID {
		ready = 1
	}
	_, err = tx.Exec(`UPDATE grant_scope SET roster_ready = ? WHERE service = ?`, ready, service)
	return err
}

// scanGrantRules reads the selector rules of one token and their tool lists.
// A rule with no list has Tools nil; a limited rule has a non-nil list sorted
// by tool name.
func scanGrantRules(tx *sql.Tx, tokenID int64) ([]Grant, error) {
	rows, err := tx.Query(
		`SELECT r.rule_id, r.service, r.selector, r.person_id, r.owner_id, r.write, r.limited, t.tool, t.write
		 FROM grant_rules r
		 LEFT JOIN grant_rule_tools t ON r.limited = 1 AND t.rule_id = r.rule_id
		 WHERE r.token_id = ?
		 ORDER BY r.service, r.selector, coalesce(r.person_id, 0), coalesce(r.owner_id, 0), r.rule_id, t.tool`,
		tokenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var rules []Grant
	lastRuleID := int64(-1)
	for rows.Next() {
		var ruleID, write, limited int64
		var service, selector string
		var personID, ownerID sql.NullInt64
		var tool sql.NullString
		var toolWrite sql.NullInt64
		if err := rows.Scan(&ruleID, &service, &selector, &personID, &ownerID,
			&write, &limited, &tool, &toolWrite); err != nil {
			return nil, err
		}
		if ruleID != lastRuleID {
			g := Grant{
				Service:  service,
				Selector: selector,
				PersonID: personID.Int64,
				OwnerID:  ownerID.Int64,
				Write:    write != 0,
			}
			if limited != 0 {
				g.Tools = make([]ToolAccess, 0)
			}
			rules = append(rules, g)
			lastRuleID = ruleID
		}
		if !tool.Valid {
			continue
		}
		last := &rules[len(rules)-1]
		last.Tools = append(last.Tools, ToolAccess{Name: tool.String, Write: toolWrite.Int64 != 0})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rules, nil
}
