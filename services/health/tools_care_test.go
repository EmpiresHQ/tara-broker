package health

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// wantCareQuery asserts that got is exactly the service.CareQuery value with
// the wanted cursor and page size.
func wantCareQuery(t *testing.T, what string, got any, before int64, limit int) {
	t.Helper()
	query, ok := got.(service.CareQuery)
	if !ok {
		t.Fatalf("%s returned %T, want service.CareQuery", what, got)
	}
	if query.Before != before || query.Limit != limit {
		t.Fatalf("%s returned before %d limit %d, want before %d limit %d",
			what, query.Before, query.Limit, before, limit)
	}
}

// requireBadCareQuery asserts that a query was refused with the fixed
// bad_request error and no result.
func requireBadCareQuery(t *testing.T, what string, got any, err error) {
	t.Helper()
	if got != nil {
		t.Errorf("%s returned a result, want none", what)
	}
	if err == nil {
		t.Fatalf("%s returned no error, want bad_request", what)
	}
	if code := tara.CodeOf(err); code != tara.CodeBadRequest {
		t.Fatalf("%s code = %q, want %q", what, code, tara.CodeBadRequest)
	}
	if want := "bad_request: invalid arguments"; err.Error() != want {
		t.Fatalf("%s error = %q, want %q", what, err.Error(), want)
	}
}

func TestCareQueryBounds(t *testing.T) {
	tool := careTeamTool()
	if tool.Handler == nil {
		t.Fatal("care_team has no handler")
	}

	accepted := []struct {
		name   string
		args   string
		before int64
		limit  int
	}{
		{"empty arguments", "", 0, 5},
		{"empty object", `{}`, 0, 5},
		{"null", `null`, 0, 5},
		{"cursor and limit", `{"before":42,"limit":1}`, 42, 1},
		{"cursor only", `{"before":7}`, 7, 5},
		{"limit only", `{"limit":20}`, 0, 20},
	}
	for _, c := range accepted {
		result, err := tool.Handler(context.Background(), nil, json.RawMessage(c.args))
		if err != nil {
			t.Fatalf("%s returned an error with code %q, want nil", c.name, tara.CodeOf(err))
		}
		wantCareQuery(t, c.name, result, c.before, c.limit)
	}

	rejected := []struct {
		name string
		args string
	}{
		{"unsupported actor", `{"actor":"SUBJ-7c1e9a44"}`},
		{"unsupported as", `{"as":"SUBJ-7c1e9a44"}`},
		{"freshness flag", `{"fresh":true}`},
		{"refresh flag", `{"refresh":true}`},
		{"negative cursor", `{"before":-1}`},
		{"explicit zero cursor", `{"before":0}`},
		{"explicit zero cursor with limit", `{"before":0,"limit":3}`},
		{"cursor wrong type", `{"before":"5"}`},
		{"negative limit", `{"limit":-1}`},
		{"explicit zero limit", `{"limit":0}`},
		{"explicit zero limit with cursor", `{"before":7,"limit":0}`},
		{"limit over maximum", `{"limit":21}`},
		{"limit wrong type", `{"limit":"5"}`},
		{"non-object", `[]`},
		{"trailing data", `{"limit":3} x`},
	}
	for _, c := range rejected {
		result, err := tool.Handler(context.Background(), nil, json.RawMessage(c.args))
		requireBadCareQuery(t, c.name, result, err)
	}
}

func TestStoredReadNoHTTP(t *testing.T) {
	tool := careTeamTool()
	if tool.Name != "care_team" {
		t.Errorf("tool name = %q, want %q", tool.Name, "care_team")
	}
	if tool.StoredRead != "care_team" {
		t.Errorf("StoredRead = %q, want %q", tool.StoredRead, "care_team")
	}
	if tool.Write {
		t.Error("care_team declares Write = true, want false")
	}
	if tool.Effect != "" {
		t.Errorf("care_team Effect = %q, want empty", tool.Effect)
	}
	if tool.Handler == nil {
		t.Fatal("care_team has no handler")
	}

	args := json.RawMessage(`{"before":9,"limit":3}`)
	result, err := tool.Handler(context.Background(), nil, args)
	if err != nil {
		t.Fatalf("nil operation returned code %q, want nil", tara.CodeOf(err))
	}
	wantCareQuery(t, "nil operation", result, 9, 3)

	fc := taratest.NewFakeClient(newTestService(), true)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	liveResult, err := tool.Handler(context.Background(), op, args)
	if err != nil {
		t.Fatalf("operation with a client returned code %q, want nil", tara.CodeOf(err))
	}
	wantCareQuery(t, "operation with a client", liveResult, 9, 3)
	if requests := fc.Requests(); len(requests) != 0 {
		t.Errorf("care_team made %d request(s), want none", len(requests))
	}
	if refused := fc.Refused(); len(refused) != 0 {
		t.Errorf("care_team attempted %d request(s), want none", len(refused))
	}
}
