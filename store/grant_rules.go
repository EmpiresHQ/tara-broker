package store

import (
	"database/sql"
	"errors"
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
