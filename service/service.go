// Package service is the service contract and the registry of built-in
// services; it implements the interfaces tara declares.
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// Tool is one typed call an agent can make on a service.
type Tool struct {
	Name         string          // "prescriptions"
	Description  string          // one or two sentences for the agent
	InputSchema  json.RawMessage // JSON Schema, type "object", "additionalProperties": false
	OutputSchema json.RawMessage // JSON Schema of the result; may be nil
	Handler      Handler
	StoredRead   string   // empty, or "care_team" only for the registered CareSource
	Write        bool     // the tool changes something on the portal; needs a grant with write access
	Effect       string   // empty except "acknowledges receipt" on fines.fine
	Actions      []string // optional fixed audit action words the tool may record
	// Confirmed marks a write tool that previews first and dispatches only
	// after a one-time confirmation id. Its Handler reads the current state
	// and returns Preview or Choices; Dispatch performs the one mutation.
	Confirmed bool
	Dispatch  Handler // required when Confirmed; nil otherwise
}

// Preview is the result of a confirmed tool's read step: Preview is public,
// State is opaque private state bytes the broker copies verbatim and compares
// exactly in memory only. The plugin must put every relevant field in State.
type Preview struct {
	Preview any    `json:"preview"`
	State   []byte `json:"-"`
}

// Choices is a public list a confirmed tool returns instead of a preview.
// It has no confirmation id, no private state and cannot be dispatched.
type Choices struct {
	Choices any `json:"choices"`
}

// Delivery is the receipt of a confirmed clinical write (contracts section 7).
// Status is "sent" for a completed write and "partial" when the first send
// was accepted but the follow-up failed or its outcome is unknown. Completion
// says "completed", "rejected" or "unknown" when it adds to the follow-up.
type Delivery struct {
	Status         string `json:"status"` // "sent" or "partial"
	MessageID      string `json:"message_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	ActionID       string `json:"action_id,omitempty"`
	Operation      string `json:"operation,omitempty"`
	Completion     string `json:"completion,omitempty"` // "completed", "rejected", "unknown"
}

// WriteResult is the shared result of a new portal write (contracts section
// 7). Status is "sent" when the write was accepted, carrying the optional
// plain observed State. When the write was accepted but the state could not be
// read again afterwards, Status is "accepted" (accepted, but the state could
// not be read again) and State is omitted; that failed read is never an error.
type WriteResult struct {
	Status string `json:"status"` // "sent" or "accepted"
	State  any    `json:"state,omitempty"`
}

// Booking is the receipt of a confirmed appointment (contracts section 7).
// Status is always "booked". Terms are the clinic's own conditions by language
// (arrival, cancellation deadline, fee for a missed visit); Payment is what the
// portal said about paying. Incomplete means the booking is confirmed but some
// of its details could not be read; the appointments tool has them.
type Booking struct {
	Status       string            `json:"status"`
	ID           string            `json:"id"`
	Time         string            `json:"time,omitempty"`
	Practitioner string            `json:"practitioner,omitempty"`
	Place        string            `json:"place,omitempty"`
	Address      string            `json:"address,omitempty"`
	Service      string            `json:"service,omitempty"`
	Terms        map[string]string `json:"terms,omitempty"`
	Payment      map[string]any    `json:"payment,omitempty"`
	Incomplete   bool              `json:"incomplete,omitempty"`
}

// CareQuery is the closed query of the stored care_team read. Before is an
// exclusive history cursor (zero means no older route) and Limit is the page
// size, defaulted and bounded by the handler.
type CareQuery struct {
	Before int64 `json:"before"`
	Limit  int   `json:"limit"`
}

// Handler runs one tool call. op.Subject is the identity the session was
// verified to resolve to, and args is exactly what the agent sent.
type Handler func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error)

// Provider is a service that offers tools.
type Provider interface {
	tara.Service
	Tools() []Tool
}

// DecodeArgs decodes args into v and rejects unknown fields.
// Empty or null args decode as an empty object.
func DecodeArgs(args json.RawMessage, v any) error {
	// Every failure gets the same message: the agent learns that its
	// arguments were wrong, never which byte the decoder disliked.
	bad := tara.Errf(tara.CodeBadRequest, "invalid arguments")

	body := bytes.TrimSpace(args)
	if len(body) == 0 || string(body) == "null" {
		body = []byte("{}")
	}

	// A decode that fails half way must not leave half-filled arguments
	// behind, so v is written only once everything has been accepted.
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return bad
	}
	target := rv.Elem()
	fields := argFieldTypes(target.Type())

	// encoding/json matches keys to tags without regard to case and accepts
	// null for any field. Both gaps are closed here, before the decode, all the
	// way down nested structs and their slices. The members are walked one at a
	// time: a map would keep only the last value of a repeated key, so
	// {"service":null,"service":"health"} would hide the null.
	if err := scanObject(json.NewDecoder(bytes.NewReader(body)), fields); err != nil {
		return bad
	}

	decoded := reflect.New(target.Type())
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(decoded.Interface()); err != nil {
		return bad
	}
	// No trailing data: the arguments are one object and nothing else.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return bad
	}
	target.Set(decoded.Elem())
	return nil
}

// scanObject checks every member of the JSON object dec reads: the value must
// be an object, every key must be one of fields with exact spelling, no key
// may repeat and no value may be null. Nested values are checked against the
// field's type with the same rules.
func scanObject(dec *json.Decoder, fields map[string]reflect.Type) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errNotObject
	}
	seen := make(map[string]bool, len(fields))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errBadMember
		}
		fieldType, ok := fields[key]
		if !ok {
			return errBadMember
		}
		if seen[key] {
			return errDuplicateMember
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if string(bytes.TrimSpace(value)) == "null" {
			return errNullMember
		}
		if err := checkArgumentValue(value, fieldType); err != nil {
			return err
		}
	}
	_, err = dec.Token() // the closing '}'
	return err
}

// checkArgumentValue applies the duplicate-member, null-member and exact-key
// checks of DecodeArgs to one already-decoded field value, following the field
// type through nested structs, slices, arrays and maps.
func checkArgumentValue(raw json.RawMessage, t reflect.Type) error {
	if err := scanNoDuplicateMembers(raw); err != nil {
		return err
	}
	return checkJSONType(json.NewDecoder(bytes.NewReader(raw)), t)
}

func checkJSONType(dec *json.Decoder, t reflect.Type) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return errNullMember
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeOf(json.RawMessage(nil)) {
		return skipJSONDelim(dec, delim)
	}
	switch delim {
	case '{':
		switch {
		case t != nil && t.Kind() == reflect.Struct:
			fields := argFieldTypes(t)
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return errBadMember
				}
				fieldType, ok := fields[key]
				if !ok {
					return errBadMember
				}
				if err := checkJSONType(dec, fieldType); err != nil {
					return err
				}
			}
			_, err = dec.Token() // the closing '}'
			return err
		case t != nil && t.Kind() == reflect.Map:
			elem := t.Elem()
			for dec.More() {
				if _, err := dec.Token(); err != nil { // the key
					return err
				}
				if err := checkJSONType(dec, elem); err != nil {
					return err
				}
			}
			_, err = dec.Token() // the closing '}'
			return err
		default:
			return skipJSONDelim(dec, delim)
		}
	case '[':
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for dec.More() {
			if err := checkJSONType(dec, elem); err != nil {
				return err
			}
		}
		_, err = dec.Token() // the closing ']'
		return err
	default:
		return errBadMember
	}
}

// skipJSONDelim consumes the rest of a JSON object or array whose opening
// delimiter has already been read.
func skipJSONDelim(dec *json.Decoder, open json.Delim) error {
	if open != '{' && open != '[' {
		return errBadMember
	}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			continue
		}
		switch delim {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}
	return nil
}

// scanNoDuplicateMembers rejects a repeated key in any object or nested
// object of already-decoded JSON.
func scanNoDuplicateMembers(raw json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return walkJSONValue(dec)
}

func walkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return errBadMember
			}
			if seen[key] {
				return errDuplicateMember
			}
			seen[key] = true
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // the closing '}'
		return err
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // the closing ']'
		return err
	default:
		return errBadMember
	}
}

// errNotObject, errBadMember, errNullMember and errDuplicateMember mark the
// ways scanObject refuses an object; DecodeArgs turns every one of them into
// the same bad_request.
var (
	errNotObject       = errors.New("arguments are not an object")
	errBadMember       = errors.New("arguments have a bad member")
	errNullMember      = errors.New("arguments have a null member")
	errDuplicateMember = errors.New("arguments repeat a member")
)

// argFieldTypes returns the JSON object keys a struct accepts with exact
// spelling, and the Go type each key decodes into. A field without a tag name,
// whether it has no tag at all or only options such as ",omitempty", accepts
// no key.
func argFieldTypes(rt reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, rt.NumField())
	for i := range rt.NumField() {
		field := rt.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		fields[name] = field.Type
	}
	return fields
}

// FindTool finds the tool of a provider with this name.
func FindTool(tools []Tool, name string) (Tool, bool) {
	for _, tool := range tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}
