package taratest

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// Tester is the part of *testing.T the portal test helpers use.
type Tester interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// ToolNamed returns the tool the plugin offers under name.
func ToolNamed(t Tester, svc service.Provider, name string) service.Tool {
	t.Helper()
	for _, tool := range svc.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("the plugin offers no tool named %q", name)
	return service.Tool{}
}

// JSONText marshals v the way the wire sees it.
func JSONText(t Tester, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("a test value does not marshal to JSON (%T)", err)
		return ""
	}
	return string(encoded)
}

// DecodeJSON decodes one JSON value without rounding numbers, so that a test
// can tell 9007199254740993 from 9007199254740992.
func DecodeJSON(t Tester, text string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("a test value is not JSON")
		return nil
	}
	// One value and nothing after it.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("a test value is not exactly one JSON value")
		return nil
	}
	return value
}

// RequireJSON fails unless got decodes to the same value as want. Neither side
// is printed: a result may carry a personal code.
func RequireJSON(t Tester, what string, got any, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want the expected JSON", what)
		return
	}
	encoded := JSONText(t, got)
	if !reflect.DeepEqual(DecodeJSON(t, encoded), DecodeJSON(t, want)) {
		t.Errorf("%s does not match the expected JSON", what)
	}
}

// Testdata returns the contents of a file in the package's testdata
// directory. The name is never printed with the file's content.
func Testdata(t Tester, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read testdata/%s", name)
		return ""
	}
	return string(data)
}

// RequireActor compares two actors without printing the identity itself.
func RequireActor(t Tester, what string, got, want tara.Actor) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("%s: unexpected identity", what)
		return
	}
	if got.Name != want.Name {
		t.Errorf("%s: unexpected name", what)
	}
	if got.Kind != want.Kind {
		t.Errorf("%s: unexpected kind", what)
	}
	if got.Relation != want.Relation {
		t.Errorf("%s: unexpected relation", what)
	}
}

// RequireAccept fails unless req was sent with the Accept header want.
func RequireAccept(t Tester, what string, req tara.Request, want string) {
	t.Helper()
	if got := req.Header.Get("Accept"); got != want {
		t.Errorf("%s Accept = %q, want %q", what, got, want)
	}
}

// RequireNoQuery fails unless req was sent without query parameters.
func RequireNoQuery(t Tester, what string, req tara.Request) {
	t.Helper()
	if len(req.Query) != 0 {
		t.Errorf("%s sent %d query parameter(s), want none", what, len(req.Query))
	}
}
