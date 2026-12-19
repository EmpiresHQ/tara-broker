package service

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestCopyEndpointsIndependentCopy(t *testing.T) {
	source := []tara.Endpoint{
		{Name: "alpha", Method: "GET", Path: "/alpha", Query: []string{"a", "b"}},
		{Name: "beta", Method: "POST", Path: "/beta", StateChanging: true},
	}
	copied := CopyEndpoints(source)
	if len(copied) != len(source) {
		t.Fatalf("len(CopyEndpoints) = %d, want %d", len(copied), len(source))
	}
	for i := range source {
		if copied[i].Name != source[i].Name || copied[i].Method != source[i].Method ||
			copied[i].Path != source[i].Path || copied[i].StateChanging != source[i].StateChanging {
			t.Fatalf("CopyEndpoints()[%d] = %+v, want %+v", i, copied[i], source[i])
		}
		if strings.Join(copied[i].Query, ",") != strings.Join(source[i].Query, ",") {
			t.Fatalf("CopyEndpoints()[%d].Query = %v, want %v", i, copied[i].Query, source[i].Query)
		}
	}
	copied[0].Query[0] = "changed"
	copied[0].Path = "/changed"
	if source[0].Query[0] != "a" {
		t.Errorf("CopyEndpoints shares the query slice with its source")
	}
	if source[0].Path != "/alpha" {
		t.Errorf("CopyEndpoints shares the endpoint values with its source")
	}
	if got := CopyEndpoints(nil); got != nil {
		t.Errorf("CopyEndpoints(nil) = %v, want nil", got)
	}
}

func TestCheckOpRefusesMissingOperation(t *testing.T) {
	cases := []struct {
		name string
		op   *tara.Op
		want string
	}{
		{name: "nil operation", op: nil, want: "bad_request: no operation"},
		{name: "nil client", op: &tara.Op{}, want: "bad_request: no operation"},
		{
			name: "missing subject",
			op:   &tara.Op{Client: &opClient{}},
			want: "bad_request: operation has no subject",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckOp(tc.op)
			if err == nil {
				t.Fatalf("CheckOp(%s) = nil, want %q", tc.name, tc.want)
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("CheckOp(%s) code = %q, want %q", tc.name, tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("CheckOp(%s) error = %q, want %q", tc.name, err.Error(), tc.want)
			}
		})
	}
	ok := &tara.Op{Client: &opClient{}, Subject: tara.Actor{ID: "TEST-SUBJECT"}}
	if err := CheckOp(ok); err != nil {
		t.Errorf("CheckOp(valid operation) = %q, want nil", err.Error())
	}
}

// opClient is a minimal tara.Client for CheckOp's acceptance case.
type opClient struct{}

func (*opClient) Do(context.Context, tara.Request) (*tara.Response, error) {
	return nil, nil
}

func TestCheckSizeRefusesOversized(t *testing.T) {
	if err := CheckSize(map[string]any{"ok": true}); err != nil {
		t.Errorf("CheckSize(small value) = %q, want nil", err.Error())
	}
	oversized := strings.Repeat("a", tara.ResultLimit)
	err := CheckSize(map[string]any{"text": oversized})
	if err == nil {
		t.Fatalf("CheckSize(oversized value) = nil, want refusal")
	}
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Errorf("CheckSize(oversized value) code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
	}
	if err.Error() != "upstream_failure: result too large" {
		t.Errorf("CheckSize(oversized value) error = %q, want %q",
			err.Error(), "upstream_failure: result too large")
	}
	for _, bad := range []any{make(chan int), math.Inf(1)} {
		err := CheckSize(bad)
		if err == nil {
			t.Fatalf("CheckSize(%T) = nil, want refusal", bad)
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("CheckSize(%T) code = %q, want %q", bad, tara.CodeOf(err), tara.CodeUpstream)
		}
		if err.Error() != "upstream_failure: result does not marshal" {
			t.Errorf("CheckSize(%T) error = %q, want %q", bad, err.Error(),
				"upstream_failure: result does not marshal")
		}
	}
}

func TestDecodeOneRefusesTrailingJSON(t *testing.T) {
	var answer struct {
		Number json.Number `json:"number"`
	}
	if err := DecodeOne([]byte(`{"number":9007199254740993}`), &answer); err != nil {
		t.Fatalf("DecodeOne(valid value) = %q, want nil", err.Error())
	}
	if answer.Number.String() != "9007199254740993" {
		t.Errorf("DecodeOne number = %q, want %q", answer.Number.String(), "9007199254740993")
	}
	for _, body := range []string{`{"a":1}{"b":2}`, `{"a":1} 2`, `{"a":`, `not json`} {
		var v any
		err := DecodeOne([]byte(body), &v)
		if err == nil {
			t.Fatalf("DecodeOne(%q) = nil, want refusal", body)
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("DecodeOne(%q) code = %q, want %q", body, tara.CodeOf(err), tara.CodeUpstream)
		}
		if err.Error() != "upstream_failure: unreadable answer" {
			t.Errorf("DecodeOne(%q) error = %q, want %q", body, err.Error(),
				"upstream_failure: unreadable answer")
		}
	}
}

func TestNoArgumentsSchema(t *testing.T) {
	const want = `{
	"type": "object",
	"properties": {},
	"additionalProperties": false
}`
	if NoArguments != want {
		t.Fatalf("NoArguments schema does not match the no-arguments schema")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(NoArguments), &decoded); err != nil {
		t.Fatalf("NoArguments is not valid JSON")
	}
	if decoded["type"] != "object" {
		t.Errorf("NoArguments type = %v, want object", decoded["type"])
	}
	properties, ok := decoded["properties"].(map[string]any)
	if !ok || len(properties) != 0 {
		t.Errorf("NoArguments properties = %v, want an empty object", decoded["properties"])
	}
	if decoded["additionalProperties"] != false {
		t.Errorf("NoArguments additionalProperties = %v, want false", decoded["additionalProperties"])
	}
	var target struct{}
	if err := DecodeArgs([]byte(`{}`), &target); err != nil {
		t.Errorf("DecodeArgs({}) = %q, want nil", err.Error())
	}
	err := DecodeArgs([]byte(`{"offset":0}`), &target)
	if err == nil {
		t.Fatalf("DecodeArgs(unexpected argument) = nil, want refusal")
	}
	if err.Error() != "bad_request: invalid arguments" {
		t.Errorf("DecodeArgs(unexpected argument) error = %q, want %q",
			err.Error(), "bad_request: invalid arguments")
	}
}
