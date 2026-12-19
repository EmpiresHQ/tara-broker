package taratest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// fakeT records what a portal test helper reported, so the helpers' refusal
// paths can be tested without failing the real test.
type fakeT struct {
	helpers []string
	errors  []string
	fatals  []string
}

func (f *fakeT) Helper() { f.helpers = append(f.helpers, "helper") }

func (f *fakeT) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}

func (f *fakeT) Fatalf(format string, args ...any) {
	f.fatals = append(f.fatals, fmt.Sprintf(format, args...))
}

// stubProvider is the smallest service.Provider the tool lookup can search.
type stubProvider struct{}

func (stubProvider) Name() string               { return "stub" }
func (stubProvider) Title() string              { return "Stub" }
func (stubProvider) Origin() string             { return "https://stub.example" }
func (stubProvider) Endpoints() []tara.Endpoint { return nil }
func (stubProvider) Tools() []service.Tool      { return nil }
func (stubProvider) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (stubProvider) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

type providerWithTools struct {
	stubProvider
	tools []service.Tool
}

func (p providerWithTools) Tools() []service.Tool { return p.tools }

func TestToolNamed(t *testing.T) {
	svc := providerWithTools{tools: []service.Tool{{Name: "alpha"}, {Name: "beta"}}}
	ft := &fakeT{}
	got := ToolNamed(ft, svc, "beta")
	if got.Name != "beta" {
		t.Fatalf("ToolNamed(beta) = %q, want %q", got.Name, "beta")
	}
	if len(ft.errors) != 0 || len(ft.fatals) != 0 {
		t.Fatalf("ToolNamed(beta) reported %d error(s) and %d fatal(s), want none",
			len(ft.errors), len(ft.fatals))
	}

	missing := &fakeT{}
	got = ToolNamed(missing, svc, "gamma")
	if got.Name != "" {
		t.Errorf("ToolNamed(gamma) = %q, want the zero tool", got.Name)
	}
	if len(missing.fatals) != 1 {
		t.Fatalf("ToolNamed(gamma) recorded %d fatal(s), want 1", len(missing.fatals))
	}
	if !strings.Contains(missing.fatals[0], "gamma") {
		t.Errorf("ToolNamed(gamma) failure does not name the missing tool")
	}
}

func TestJSONText(t *testing.T) {
	ft := &fakeT{}
	got := JSONText(ft, struct {
		Number int `json:"number"`
	}{Number: 7})
	if got != `{"number":7}` {
		t.Errorf("JSONText = %q, want %q", got, `{"number":7}`)
	}
	if len(ft.fatals) != 0 {
		t.Errorf("JSONText recorded %d fatal(s), want none", len(ft.fatals))
	}

	bad := &fakeT{}
	if got := JSONText(bad, make(chan int)); got != "" {
		t.Errorf("JSONText(unmarshalable) = %q, want empty string", got)
	}
	if len(bad.fatals) != 1 {
		t.Fatalf("JSONText(unmarshalable) recorded %d fatal(s), want 1", len(bad.fatals))
	}
}

func TestDecodeJSON(t *testing.T) {
	ft := &fakeT{}
	got := DecodeJSON(ft, `{"number":9007199254740993}`)
	object, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("DecodeJSON returned %T, want an object", got)
	}
	number, ok := object["number"].(json.Number)
	if !ok {
		t.Fatalf("DecodeJSON number type = %T, want json.Number", object["number"])
	}
	if number.String() != "9007199254740993" {
		t.Errorf("DecodeJSON number = %q, want %q", number.String(), "9007199254740993")
	}
	if len(ft.fatals) != 0 {
		t.Errorf("DecodeJSON recorded %d fatal(s), want none", len(ft.fatals))
	}

	for _, text := range []string{"not json", `{"a":1}{"b":2}`} {
		bad := &fakeT{}
		if got := DecodeJSON(bad, text); got != nil {
			t.Errorf("DecodeJSON(%q) = %v, want nil", text, got)
		}
		if len(bad.fatals) != 1 {
			t.Errorf("DecodeJSON(%q) recorded %d fatal(s), want 1", text, len(bad.fatals))
		}
	}
}

func TestRequireJSON(t *testing.T) {
	ok := &fakeT{}
	RequireJSON(ok, "answer", map[string]string{"code": "x"}, `{"code":"x"}`)
	if len(ok.errors) != 0 || len(ok.fatals) != 0 {
		t.Errorf("RequireJSON(equal) reported %d error(s) and %d fatal(s), want none",
			len(ok.errors), len(ok.fatals))
	}

	diff := &fakeT{}
	RequireJSON(diff, "answer", map[string]string{"code": "x"}, `{"code":"y"}`)
	if len(diff.errors) != 1 {
		t.Fatalf("RequireJSON(different) recorded %d error(s), want 1", len(diff.errors))
	}
	if strings.Contains(diff.errors[0], "MARKER-SECRET") {
		t.Errorf("RequireJSON printed a value on mismatch")
	}
	if strings.Contains(diff.errors[0], `"x"`) || strings.Contains(diff.errors[0], `"y"`) {
		t.Errorf("RequireJSON printed the compared JSON on mismatch")
	}

	nilGot := &fakeT{}
	RequireJSON(nilGot, "answer", nil, `{"code":"x"}`)
	if len(nilGot.fatals) != 1 {
		t.Fatalf("RequireJSON(nil) recorded %d fatal(s), want 1", len(nilGot.fatals))
	}
	if strings.Contains(nilGot.fatals[0], `"code"`) {
		t.Errorf("RequireJSON(nil) printed the expected JSON")
	}
}

func TestRequireActor(t *testing.T) {
	want := tara.Actor{ID: "MARKER-ID-1", Name: "MARKER-NAME", Kind: "person", Relation: "SELF"}
	ok := &fakeT{}
	RequireActor(ok, "actor", want, want)
	if len(ok.errors) != 0 {
		t.Errorf("RequireActor(equal) recorded %d error(s), want none", len(ok.errors))
	}

	cases := []struct {
		name string
		got  tara.Actor
	}{
		{name: "id", got: tara.Actor{ID: "MARKER-ID-2", Name: want.Name, Kind: want.Kind, Relation: want.Relation}},
		{name: "name", got: tara.Actor{ID: want.ID, Name: "OTHER-NAME", Kind: want.Kind, Relation: want.Relation}},
		{name: "kind", got: tara.Actor{ID: want.ID, Name: want.Name, Kind: "company", Relation: want.Relation}},
		{name: "relation", got: tara.Actor{ID: want.ID, Name: want.Name, Kind: want.Kind, Relation: "CHILD"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := &fakeT{}
			RequireActor(ft, "actor", tc.got, want)
			if len(ft.errors) != 1 {
				t.Fatalf("RequireActor(different %s) recorded %d error(s), want 1",
					tc.name, len(ft.errors))
			}
			for _, marker := range []string{"MARKER-ID", "MARKER-NAME", "OTHER-NAME"} {
				if strings.Contains(ft.errors[0], marker) {
					t.Errorf("RequireActor printed the actor identity on mismatch")
				}
			}
		})
	}
}

func TestRequireAccept(t *testing.T) {
	req := tara.Request{Header: map[string][]string{"Accept": {"application/json"}}}
	ok := &fakeT{}
	RequireAccept(ok, "call", req, "application/json")
	if len(ok.errors) != 0 {
		t.Errorf("RequireAccept(match) recorded %d error(s), want none", len(ok.errors))
	}
	bad := &fakeT{}
	RequireAccept(bad, "call", req, "text/plain")
	if len(bad.errors) != 1 {
		t.Fatalf("RequireAccept(mismatch) recorded %d error(s), want 1", len(bad.errors))
	}
	if !strings.Contains(bad.errors[0], "text/plain") {
		t.Errorf("RequireAccept(mismatch) does not name the wanted header")
	}
}

func TestRequireNoQuery(t *testing.T) {
	ok := &fakeT{}
	RequireNoQuery(ok, "call", tara.Request{})
	if len(ok.errors) != 0 {
		t.Errorf("RequireNoQuery(no query) recorded %d error(s), want none", len(ok.errors))
	}
	bad := &fakeT{}
	RequireNoQuery(bad, "call", tara.Request{Query: url.Values{"a": {"1"}}})
	if len(bad.errors) != 1 {
		t.Fatalf("RequireNoQuery(with query) recorded %d error(s), want 1", len(bad.errors))
	}
	if !strings.Contains(bad.errors[0], "1") {
		t.Errorf("RequireNoQuery(with query) does not report the parameter count")
	}
}

func TestTestdata(t *testing.T) {
	ft := &fakeT{}
	got := Testdata(ft, "../doc.go")
	want, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatalf("cannot read doc.go: %v", err)
	}
	if got != string(want) {
		t.Errorf("Testdata(../doc.go) differs from doc.go")
	}
	if len(ft.fatals) != 0 {
		t.Errorf("Testdata(existing) recorded %d fatal(s), want none", len(ft.fatals))
	}

	missing := &fakeT{}
	if got := Testdata(missing, "does-not-exist.json"); got != "" {
		t.Errorf("Testdata(missing) = %q, want empty string", got)
	}
	if len(missing.fatals) != 1 {
		t.Fatalf("Testdata(missing) recorded %d fatal(s), want 1", len(missing.fatals))
	}
	if !strings.Contains(missing.fatals[0], "does-not-exist.json") {
		t.Errorf("Testdata(missing) does not name the missing fixture")
	}
}
