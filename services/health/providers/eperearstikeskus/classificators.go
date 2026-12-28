package eperearstikeskus

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

var classificatorSystems = []string{"MESSAGE_TYPE", "MESSAGE_DIRECTION", "MESSAGE_STATUS"}

var (
	errInvalidClassificatorBody = tara.Errf(tara.CodeBadRequest, "invalid classificator request body")
	errUnknownClassificator     = tara.Errf(tara.CodeUpstream, "classificator code missing")
)

// codeTables is one operation's immutable mapping from system and exact code
// string to the numeric wire id. It is never cached across operations.
type codeTables struct {
	systems map[string]map[string]int64
}

// validateClassificatorsBody accepts only the measured three-system request.
func validateClassificatorsBody(body []byte) error {
	var requested []string
	if err := service.DecodeOne(body, &requested); err != nil {
		return errInvalidClassificatorBody
	}
	if len(requested) != len(classificatorSystems) {
		return errInvalidClassificatorBody
	}
	for i := range classificatorSystems {
		if requested[i] != classificatorSystems[i] {
			return errInvalidClassificatorBody
		}
	}
	return nil
}

// fetchCodeTables loads the code tables for the current session. The service
// keeps no cache, so a re-login with different ids gets fresh tables.
func fetchCodeTables(ctx context.Context, c tara.Client) (codeTables, error) {
	if ctx == nil {
		return codeTables{}, errNoContext
	}
	if c == nil {
		return codeTables{}, errNoClient
	}
	body, err := json.Marshal(classificatorSystems)
	if err != nil {
		return codeTables{}, tara.Errf(tara.CodeUpstream, "request does not marshal")
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: classificatorsEndpoint,
		Header:   portalJSONHeaders(),
		Body:     body,
	})
	if err != nil {
		return codeTables{}, err
	}
	if resp == nil {
		return codeTables{}, errNoResponse
	}
	if err := statusFailure(resp.Status); err != nil {
		return codeTables{}, err
	}
	return parseCodeTables(resp.Body)
}

// parseCodeTables validates the table answer strictly. Systems must be the
// requested three, once each, and every code and numeric id must be unique
// within its system. The localized name is ignored.
func parseCodeTables(body []byte) (codeTables, error) {
	if jsonHasDuplicateKeys(body) {
		return codeTables{}, errUnreadableAnswer
	}
	var groups []json.RawMessage
	if err := service.DecodeOne(body, &groups); err != nil || groups == nil {
		return codeTables{}, errUnreadableAnswer
	}
	if len(groups) != len(classificatorSystems) {
		return codeTables{}, errUnreadableAnswer
	}
	wanted := make(map[string]bool, len(classificatorSystems))
	for _, system := range classificatorSystems {
		wanted[system] = true
	}
	tables := codeTables{systems: make(map[string]map[string]int64, len(groups))}
	for _, raw := range groups {
		if !isJSONObject(raw) {
			return codeTables{}, errUnreadableAnswer
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			return codeTables{}, errUnreadableAnswer
		}
		systemRaw, ok := doc["systemCode"]
		if !ok {
			return codeTables{}, errUnreadableAnswer
		}
		system, ok := decodeJSONString(systemRaw)
		if !ok || !wanted[system] {
			return codeTables{}, errUnreadableAnswer
		}
		if _, duplicate := tables.systems[system]; duplicate {
			return codeTables{}, errUnreadableAnswer
		}
		codesRaw, ok := doc["classificatorCodes"]
		if !ok || isJSONNull(codesRaw) || !isJSONArray(codesRaw) {
			return codeTables{}, errUnreadableAnswer
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(codesRaw, &entries); err != nil || entries == nil {
			return codeTables{}, errUnreadableAnswer
		}
		systemCodes := make(map[string]int64, len(entries))
		systemIDs := make(map[int64]bool, len(entries))
		for _, entryRaw := range entries {
			if !isJSONObject(entryRaw) {
				return codeTables{}, errUnreadableAnswer
			}
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(entryRaw, &entry); err != nil || entry == nil {
				return codeTables{}, errUnreadableAnswer
			}
			idRaw, ok := entry["id"]
			if !ok {
				return codeTables{}, errUnreadableAnswer
			}
			id, ok := decodeJSONInteger(idRaw)
			if !ok || id <= 0 {
				return codeTables{}, errUnreadableAnswer
			}
			codeRaw, ok := entry["code"]
			if !ok {
				return codeTables{}, errUnreadableAnswer
			}
			code, ok := decodeJSONString(codeRaw)
			if !ok || code == "" {
				return codeTables{}, errUnreadableAnswer
			}
			if _, duplicate := systemCodes[code]; duplicate {
				return codeTables{}, errUnreadableAnswer
			}
			if systemIDs[id] {
				return codeTables{}, errUnreadableAnswer
			}
			systemCodes[code] = id
			systemIDs[id] = true
		}
		tables.systems[system] = systemCodes
	}
	if len(tables.systems) != len(classificatorSystems) {
		return codeTables{}, errUnreadableAnswer
	}
	return tables, nil
}

// lookup resolves one exact code string within one exact system.
func (t codeTables) lookup(system, code string) (int64, error) {
	systemCodes, ok := t.systems[system]
	if !ok {
		return 0, errUnknownClassificator
	}
	id, ok := systemCodes[code]
	if !ok || id <= 0 {
		return 0, errUnknownClassificator
	}
	return id, nil
}
