package service

import (
	"encoding/json"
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
