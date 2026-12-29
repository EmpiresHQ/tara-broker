package service

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// decodeTarget is the shape every test decodes into.
type decodeTarget struct {
	Service string `json:"service"`
	Months  int    `json:"months"`
	Offset  int    `json:"offset"`
	Deep    bool   `json:"deep"`
}

// wantBadRequest asserts that err is a bad_request with the fixed message and
// that nothing was decoded.
func wantBadRequest(t *testing.T, err error, got decodeTarget) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want bad_request")
	}
	if code := tara.CodeOf(err); code != tara.CodeBadRequest {
		t.Fatalf("code = %q, want %q", code, tara.CodeBadRequest)
	}
	if want := "bad_request: invalid arguments"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if got != (decodeTarget{}) {
		t.Fatalf("target = %+v, want the zero value", got)
	}
}

func TestDecodeArgsValid(t *testing.T) {
	var v decodeTarget
	args := json.RawMessage(`{"service":"health","months":12,"deep":true}`)
	if err := DecodeArgs(args, &v); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	want := decodeTarget{Service: "health", Months: 12, Deep: true}
	if v != want {
		t.Fatalf("target = %+v, want %+v", v, want)
	}
}

func TestDecodeArgsEmpty(t *testing.T) {
	// Empty means no arguments at all: nothing, blanks, or the JSON null. It
	// decodes as an empty object.
	for _, args := range []json.RawMessage{nil, {}, []byte(""), []byte("  \t\n "), []byte("null"), []byte(" null ")} {
		var v decodeTarget
		if err := DecodeArgs(args, &v); err != nil {
			t.Fatalf("DecodeArgs(%q) err = %v, want nil", string(args), err)
		}
		if v != (decodeTarget{}) {
			t.Fatalf("DecodeArgs(%q) target = %+v, want the zero value", string(args), v)
		}
	}
	// Anything that is not an object is not empty: it is a bad request.
	for _, args := range []string{`[]`, `""`, `"x"`, `0`, `true`} {
		var v decodeTarget
		wantBadRequest(t, DecodeArgs(json.RawMessage(args), &v), v)
	}
}

func TestDecodeArgsUnknownField(t *testing.T) {
	var v decodeTarget
	args := json.RawMessage(`{"service":"health","bogus":1}`)
	wantBadRequest(t, DecodeArgs(args, &v), v)
}

func TestDecodeArgsTrailingData(t *testing.T) {
	for _, args := range []string{
		`{"service":"health"} {"months":1}`,
		`{"service":"health"} x`,
	} {
		var v decodeTarget
		wantBadRequest(t, DecodeArgs(json.RawMessage(args), &v), v)
	}
}

func TestDecodeArgsWrongType(t *testing.T) {
	var v decodeTarget
	args := json.RawMessage(`{"months":"twelve"}`)
	wantBadRequest(t, DecodeArgs(args, &v), v)
}

func TestDecodeArgsWrongCase(t *testing.T) {
	for _, args := range []string{`{"Service":"health"}`, `{"SERVICE":"health"}`} {
		var v decodeTarget
		wantBadRequest(t, DecodeArgs(json.RawMessage(args), &v), v)
	}
}

func TestDecodeArgsNullValue(t *testing.T) {
	for _, args := range []string{
		`{"service":null}`,
		// A repeated key must not hide the null behind a later value.
		`{"service":null,"service":"health"}`,
		`{"service":"health","service":null}`,
	} {
		var v decodeTarget
		wantBadRequest(t, DecodeArgs(json.RawMessage(args), &v), v)
	}
}

// tagless has fields whose json tag names nothing: no key may set them.
type tagless struct {
	Service  string `json:"service"`
	Untagged string // no json tag at all
	Omit     string `json:",omitempty"` // options only, no name
}

func TestDecodeArgsUntaggedField(t *testing.T) {
	for _, args := range []string{`{"Untagged":"x"}`, `{"untagged":"x"}`} {
		var v tagless
		err := DecodeArgs(json.RawMessage(args), &v)
		if err == nil {
			t.Fatalf("DecodeArgs(%q) err = nil, want bad_request", args)
		}
		if code := tara.CodeOf(err); code != tara.CodeBadRequest {
			t.Fatalf("DecodeArgs(%q) code = %q, want %q", args, code, tara.CodeBadRequest)
		}
		if want := "bad_request: invalid arguments"; err.Error() != want {
			t.Fatalf("DecodeArgs(%q) err = %q, want %q", args, err.Error(), want)
		}
		if v != (tagless{}) {
			t.Fatalf("DecodeArgs(%q) target = %+v, want the zero value", args, v)
		}
	}
	// The tagged field still decodes.
	var v tagless
	if err := DecodeArgs(json.RawMessage(`{"service":"health"}`), &v); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if want := (tagless{Service: "health"}); v != want {
		t.Fatalf("target = %+v, want %+v", v, want)
	}
}

func TestDecodeArgsEmptyTagName(t *testing.T) {
	for _, args := range []string{`{"Omit":"x"}`, `{"omit":"x"}`} {
		var v tagless
		err := DecodeArgs(json.RawMessage(args), &v)
		if err == nil {
			t.Fatalf("DecodeArgs(%q) err = nil, want bad_request", args)
		}
		if code := tara.CodeOf(err); code != tara.CodeBadRequest {
			t.Fatalf("DecodeArgs(%q) code = %q, want %q", args, code, tara.CodeBadRequest)
		}
		if want := "bad_request: invalid arguments"; err.Error() != want {
			t.Fatalf("DecodeArgs(%q) err = %q, want %q", args, err.Error(), want)
		}
		if v != (tagless{}) {
			t.Fatalf("DecodeArgs(%q) target = %+v, want the zero value", args, v)
		}
	}
}

func TestFindTool(t *testing.T) {
	tools := []Tool{
		{Name: "prescriptions", Description: "reads prescriptions"},
		{Name: "book", Description: "books an appointment", Write: true},
	}
	got, ok := FindTool(tools, "book")
	if !ok {
		t.Fatal("FindTool(book) ok = false, want true")
	}
	if got.Name != "book" || got.Description != "books an appointment" || !got.Write {
		t.Fatalf("FindTool(book) = name %q description %q write %v, want the book tool",
			got.Name, got.Description, got.Write)
	}
	for _, name := range []string{"missing", "Book", "books an appointment", ""} {
		got, ok := FindTool(tools, name)
		if ok {
			t.Fatalf("FindTool(%q) ok = true, want false", name)
		}
		if got.Name != "" {
			t.Fatalf("FindTool(%q) name = %q, want empty", name, got.Name)
		}
	}
	if got, ok := FindTool(nil, "book"); ok || got.Name != "" {
		t.Fatalf("FindTool on an empty list = %q, %v, want empty and false", got.Name, ok)
	}
}

// TestRepeatedArgument checks that DecodeArgs rejects a repeated member in the
// arguments object, at the top level and inside a nested object, instead of
// letting the last value silently win.
func TestRepeatedArgument(t *testing.T) {
	topCases := []string{
		`{"service":"health","service":"health"}`,
		`{"service":"health","months":1,"months":2}`,
		`{"service":"health","months":1,"deep":false,"deep":true}`,
	}
	for _, args := range topCases {
		var v decodeTarget
		err := DecodeArgs(json.RawMessage(args), &v)
		if err == nil {
			t.Fatalf("DecodeArgs(%s) = nil, want bad_request", args)
		}
		if code := tara.CodeOf(err); code != tara.CodeBadRequest {
			t.Fatalf("DecodeArgs(%s) code = %q, want %q", args, code, tara.CodeBadRequest)
		}
		if want := "bad_request: invalid arguments"; err.Error() != want {
			t.Fatalf("DecodeArgs(%s) err = %q, want %q", args, err.Error(), want)
		}
		if v != (decodeTarget{}) {
			t.Fatalf("DecodeArgs(%s) left a partly decoded target", args)
		}
	}

	type nestedInner struct {
		Mode string `json:"mode"`
	}
	type nestedTarget struct {
		Inner nestedInner `json:"inner"`
	}
	nestedCases := []string{
		`{"inner":{"mode":"FETCH","mode":"SAVE"}}`,
		`{"inner":{"mode":"FETCH","mode":"FETCH"}}`,
	}
	for _, args := range nestedCases {
		var v nestedTarget
		err := DecodeArgs(json.RawMessage(args), &v)
		if err == nil {
			t.Fatalf("DecodeArgs(%s) = nil, want bad_request", args)
		}
		if code := tara.CodeOf(err); code != tara.CodeBadRequest {
			t.Fatalf("DecodeArgs(%s) code = %q, want %q", args, code, tara.CodeBadRequest)
		}
		if want := "bad_request: invalid arguments"; err.Error() != want {
			t.Fatalf("DecodeArgs(%s) err = %q, want %q", args, err.Error(), want)
		}
		if v != (nestedTarget{}) {
			t.Fatalf("DecodeArgs(%s) left a partly decoded target", args)
		}
	}

	// Control: the same members once each still decode.
	var ok decodeTarget
	if err := DecodeArgs(json.RawMessage(`{"service":"health","months":1}`), &ok); err != nil {
		t.Fatalf("DecodeArgs(valid arguments) = %v, want nil", err)
	}
	if want := (decodeTarget{Service: "health", Months: 1}); ok != want {
		t.Fatalf("DecodeArgs(valid arguments) = %+v, want %+v", ok, want)
	}
}

// TestDecodeArgsNestedKeys checks that DecodeArgs applies the same strict
// member rules inside nested structs and their slices: wrong case, unknown
// members and null members are refused before any typed decode.
func TestDecodeArgsNestedKeys(t *testing.T) {
	type inner struct {
		Mode string `json:"mode"`
	}
	type outer struct {
		Inner inner   `json:"inner"`
		Items []inner `json:"items"`
	}
	badCases := []string{
		`{"inner":{"mode":"FETCH","Mode":"SAVE"}}`,
		`{"inner":{"MODE":"SAVE"}}`,
		`{"inner":{"mode":"FETCH","extra":true}}`,
		`{"inner":{"mode":null}}`,
		`{"items":[{"mode":"FETCH"},{"Mode":"SAVE"}]}`,
		`{"items":[null]}`,
	}
	for _, args := range badCases {
		var v outer
		err := DecodeArgs(json.RawMessage(args), &v)
		if err == nil {
			t.Fatalf("DecodeArgs(%s) = nil, want bad_request", args)
		}
		if code := tara.CodeOf(err); code != tara.CodeBadRequest {
			t.Fatalf("DecodeArgs(%s) code = %q, want %q", args, code, tara.CodeBadRequest)
		}
		if want := "bad_request: invalid arguments"; err.Error() != want {
			t.Fatalf("DecodeArgs(%s) err = %q, want %q", args, err.Error(), want)
		}
		if v.Inner.Mode != "" || len(v.Items) != 0 {
			t.Fatalf("DecodeArgs(%s) left partly decoded nested arguments", args)
		}
	}

	var ok outer
	if err := DecodeArgs(json.RawMessage(`{"inner":{"mode":"FETCH"},"items":[{"mode":"SAVE"}]}`), &ok); err != nil {
		t.Fatalf("DecodeArgs(valid nested arguments) = %v, want nil", err)
	}
	if ok.Inner.Mode != "FETCH" || len(ok.Items) != 1 || ok.Items[0].Mode != "SAVE" {
		t.Fatalf("DecodeArgs(valid nested arguments) decoded wrong values")
	}
}

func TestPreviewStateIsOpaqueBytes(t *testing.T) {
	field, ok := reflect.TypeOf(Preview{}).FieldByName("State")
	if !ok {
		t.Fatal("Preview has no State field")
	}
	if field.Type != reflect.TypeOf([]byte(nil)) {
		t.Fatalf("Preview.State has type %s, want []byte opaque state", field.Type)
	}
}
