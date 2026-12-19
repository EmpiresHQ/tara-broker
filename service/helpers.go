package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// NoArguments is the input schema of a tool that takes no arguments. It still
// declares an object with no properties, so that every key an agent sends is
// refused.
const NoArguments = `{
	"type": "object",
	"properties": {},
	"additionalProperties": false
}`

// CopyEndpoints returns the caller its own copy of every endpoint, including
// the query-argument lists, so that a plugin cannot expose a shared table.
func CopyEndpoints(endpoints []tara.Endpoint) []tara.Endpoint {
	if endpoints == nil {
		return nil
	}
	out := make([]tara.Endpoint, len(endpoints))
	for i, ep := range endpoints {
		out[i] = ep
		out[i].Query = append([]string(nil), ep.Query...)
	}
	return out
}

// CheckOp rejects an operation that cannot be carried out: a tool needs a
// client to send requests with and the verified subject it acts for.
func CheckOp(op *tara.Op) error {
	if op == nil || op.Client == nil {
		return tara.Errf(tara.CodeBadRequest, "no operation")
	}
	if op.Subject.ID == "" {
		return tara.Errf(tara.CodeBadRequest, "operation has no subject")
	}
	return nil
}

// CheckSize refuses a result that would not fit under the agent limit, keeping
// the same 2048 bytes of headroom below tara.ResultLimit as the envelope.
func CheckSize(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	if len(encoded) > tara.ResultLimit-2048 {
		return tara.Errf(tara.CodeUpstream, "result too large")
	}
	return nil
}

// DecodeOne decodes exactly one JSON value from body into v and refuses a
// malformed answer or data after it. UseNumber keeps every number as it was
// written: an id above 2^53 must not be rounded into a different document. The
// message is ours: the body is the portal's and is never repeated.
func DecodeOne(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	// The answer is one JSON value and nothing after it.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	return nil
}
