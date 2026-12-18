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
	StoredRead   string // empty, or "care_team" only for the registered CareSource
	Write        bool   // the tool changes something on the portal; needs a grant with write access
	Effect       string // empty except "acknowledges receipt" on fines.fine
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
	names := argFieldNames(target.Type())

	// encoding/json matches keys to tags without regard to case and accepts
	// null for any field. Both gaps are closed here, before the decode. The
	// members are walked one at a time: a map would keep only the last value of
	// a repeated key, so {"service":null,"service":"health"} would hide the
	// null.
	if err := scanObject(json.NewDecoder(bytes.NewReader(body)), names); err != nil {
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
// be an object, every key must be one of names, and no value may be null.
func scanObject(dec *json.Decoder, names map[string]bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errNotObject
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok || !names[key] {
			return errBadMember
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if string(bytes.TrimSpace(value)) == "null" {
			return errNullMember
		}
	}
	_, err = dec.Token() // the closing '}'
	return err
}

// errNotObject and errBadMember mark the two ways scanObject refuses an
// object; DecodeArgs turns every one of them into the same bad_request.
var (
	errNotObject  = errors.New("arguments are not an object")
	errBadMember  = errors.New("arguments have a bad member")
	errNullMember = errors.New("arguments have a null member")
)

// argFieldNames returns the JSON object keys a struct accepts: the names its
// json tags spell, exactly. A field without a tag name, whether it has no tag
// at all or only options such as ",omitempty", accepts no key.
func argFieldNames(rt reflect.Type) map[string]bool {
	names := make(map[string]bool, rt.NumField())
	for i := range rt.NumField() {
		field := rt.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		names[name] = true
	}
	return names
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
