package router

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The shared argument contract of every confirmed tool. The two fields are
// removed from the tool arguments before the plugin sees them and before the
// binding is compared; the id is never logged, audited or put in an error.
const (
	confirmArg         = "confirm"
	confirmationIDArg  = "confirmation_id"
	confirmationTTL    = 10 * time.Minute
	confirmationIDSize = 32
)

// previewAnswer is the public data of a preview call. The plugin's private
// state is never part of it.
type previewAnswer struct {
	Preview        any    `json:"preview"`
	ConfirmationID string `json:"confirmation_id"`
}

// confirmationRecord is one one-time id kept in broker memory only.
type confirmationRecord struct {
	tokenID     int64
	service     string
	tool        string
	args        []byte
	as          string
	principalID string
	sessionGen  uint64
	state       []byte
	expiresAt   time.Time
}

// confirmationFields are the confirmation members stripped from the call
// arguments, with the clean arguments and their canonical binding form.
type confirmationFields struct {
	confirm    bool
	hasConfirm bool
	id         string
	hasID      bool
	clean      json.RawMessage
	normalized []byte
}

// splitConfirmationArgs removes confirm and confirmation_id from a confirmed
// tool's argument object and canonicalizes what remains for binding.
func splitConfirmationArgs(raw json.RawMessage) (confirmationFields, error) {
	bad := tara.Errf(tara.CodeBadRequest, "invalid arguments")
	body := bytes.TrimSpace(raw)
	if len(body) == 0 {
		body = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return confirmationFields{}, bad
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return confirmationFields{}, bad
	}
	members := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return confirmationFields{}, bad
		}
		key, ok := keyTok.(string)
		if !ok {
			return confirmationFields{}, bad
		}
		if _, dup := members[key]; dup {
			return confirmationFields{}, bad
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return confirmationFields{}, bad
		}
		members[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return confirmationFields{}, bad
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return confirmationFields{}, bad
	}

	var out confirmationFields
	if value, ok := members[confirmArg]; ok {
		delete(members, confirmArg)
		var b *bool
		if err := json.Unmarshal(value, &b); err != nil || b == nil {
			return confirmationFields{}, bad
		}
		out.hasConfirm, out.confirm = true, *b
	}
	if value, ok := members[confirmationIDArg]; ok {
		delete(members, confirmationIDArg)
		var id *string
		if err := json.Unmarshal(value, &id); err != nil || id == nil || *id == "" {
			return confirmationFields{}, bad
		}
		out.hasID, out.id = true, *id
	}
	clean, err := json.Marshal(members)
	if err != nil {
		return confirmationFields{}, bad
	}
	normalized, err := canonicalJSON(clean)
	if err != nil {
		return confirmationFields{}, bad
	}
	out.clean = json.RawMessage(clean)
	out.normalized = normalized
	return out, nil
}

// canonicalJSON normalizes an argument object for binding: object keys are
// sorted at every depth and whitespace is removed, while numbers keep their
// exact literal form as json.Number.
func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	return json.Marshal(v)
}

// newConfirmationID returns a fresh random one-time id. Its value is a
// secret: it is never logged or put into an error.
func newConfirmationID() (string, error) {
	var buf [confirmationIDSize]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// copyPrivateState copies the opaque private state bytes for comparison in
// memory only; the bytes are never JSON-encoded or otherwise reinterpreted.
func copyPrivateState(state []byte) []byte {
	return append([]byte(nil), state...)
}

// previewBody wraps the public preview and the issued id in the ordinary call
// envelope and enforces the broker's result limit on the whole answer.
func previewBody(subject tara.Actor, preview any, id string) (json.RawMessage, error) {
	body, err := json.Marshal(callAnswer{
		Subject: callSubject{ID: subject.ID, Name: subject.Name},
		Data:    previewAnswer{Preview: preview, ConfirmationID: id},
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "result could not be encoded")
	}
	if len(body) > tara.ResultLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return json.RawMessage(body), nil
}

// storeConfirmation records one issued id in memory and drops expired ones.
func (r *Router) storeConfirmation(id string, rec confirmationRecord) {
	r.confirmMu.Lock()
	defer r.confirmMu.Unlock()
	now := r.opt.Clock.Now()
	for key, old := range r.confirmations {
		if !now.Before(old.expiresAt) {
			delete(r.confirmations, key)
		}
	}
	rec.expiresAt = now.Add(confirmationTTL)
	r.confirmations[id] = rec
}

// consumeConfirmation validates every binding of id against the fresh state
// and consumes it atomically before dispatch. A mismatch sends nothing; an
// expired id is removed.
func (r *Router) consumeConfirmation(id string, tokenID int64, serviceName, toolName string,
	args []byte, as, principalID string, sessionGen uint64, state []byte) error {
	r.confirmMu.Lock()
	defer r.confirmMu.Unlock()
	rec, ok := r.confirmations[id]
	if !ok {
		return tara.Errf(tara.CodeBadRequest, "confirmation is not valid")
	}
	now := r.opt.Clock.Now()
	if !now.Before(rec.expiresAt) {
		delete(r.confirmations, id)
		return tara.Errf(tara.CodeBadRequest, "confirmation has expired")
	}
	if rec.tokenID != tokenID || rec.service != serviceName || rec.tool != toolName ||
		rec.as != as || rec.principalID != principalID || rec.sessionGen != sessionGen ||
		!bytes.Equal(rec.args, args) || !bytes.Equal(rec.state, state) {
		return tara.Errf(tara.CodeBadRequest, "confirmation is not valid")
	}
	delete(r.confirmations, id)
	return nil
}

// publishedInputSchema returns the schema describe_service shows for a tool.
// Confirmed tools carry the shared confirm and confirmation_id fields.
func publishedInputSchema(tool service.Tool) json.RawMessage {
	if !tool.Confirmed {
		return tool.InputSchema
	}
	var doc map[string]any
	if err := json.Unmarshal(tool.InputSchema, &doc); err != nil || doc == nil {
		return tool.InputSchema
	}
	props, ok := doc["properties"].(map[string]any)
	if !ok || props == nil {
		props = make(map[string]any)
	}
	props[confirmArg] = map[string]any{
		"type":        "boolean",
		"description": "true together with confirmation_id to carry out the previewed write",
	}
	props[confirmationIDArg] = map[string]any{
		"type":        "string",
		"description": "the one-time confirmation id returned with the preview",
	}
	doc["properties"] = props
	raw, err := json.Marshal(doc)
	if err != nil {
		return tool.InputSchema
	}
	return raw
}

// confirmationFieldsFromArgs validates the shared confirmation contract of a
// confirmed tool before any broker operation runs.
func confirmationFieldsFromArgs(raw json.RawMessage) (confirmationFields, error) {
	cf, err := splitConfirmationArgs(raw)
	if err != nil {
		return confirmationFields{}, err
	}
	if cf.hasID && (!cf.hasConfirm || !cf.confirm) {
		return confirmationFields{}, tara.Errf(tara.CodeBadRequest, "confirmation requires confirm true")
	}
	if cf.hasConfirm && cf.confirm && !cf.hasID {
		return confirmationFields{}, tara.Errf(tara.CodeBadRequest, "confirmation id is required")
	}
	return cf, nil
}

// confirmPreview handles the preview/state result of a confirmed tool. A
// preview call issues a fresh id with the public preview; a confirming call
// compares the fresh state under the store lock, consumes the id and asks for
// the one dispatch. The private state never leaves the broker.
func (r *Router) confirmPreview(tokenID int64, subject, principal tara.Actor, sessionGen uint64,
	serviceName, toolName string, normalized []byte, as, wantID string, confirmMode bool,
	preview any, state []byte) (dispatch bool, body json.RawMessage, err error) {
	stateBytes := copyPrivateState(state)
	if !confirmMode {
		id, err := newConfirmationID()
		if err != nil {
			return false, nil, tara.Errf(tara.CodeUpstream, "could not create a confirmation")
		}
		body, err := previewBody(subject, preview, id)
		if err != nil {
			return false, nil, err
		}
		r.storeConfirmation(id, confirmationRecord{
			tokenID:     tokenID,
			service:     serviceName,
			tool:        toolName,
			args:        append([]byte(nil), normalized...),
			as:          as,
			principalID: principal.ID,
			sessionGen:  sessionGen,
			state:       stateBytes,
		})
		return false, body, nil
	}
	if err := r.consumeConfirmation(wantID, tokenID, serviceName, toolName, normalized,
		as, principal.ID, sessionGen, stateBytes); err != nil {
		return false, nil, err
	}
	return true, nil, nil
}
