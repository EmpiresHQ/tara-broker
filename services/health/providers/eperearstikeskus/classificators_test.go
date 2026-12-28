package eperearstikeskus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestClassificatorsPerSession(t *testing.T) {
	clientA := &scriptedClient{status: http.StatusOK, body: fixtureBody(t, "fetch.json", "classificators_session_a")}
	clientB := &scriptedClient{status: http.StatusOK, body: fixtureBody(t, "fetch.json", "classificators_session_b")}

	tablesA, err := fetchCodeTables(context.Background(), clientA)
	if err != nil {
		t.Fatalf("session A code tables returned an error: %v", err)
	}
	tablesB, err := fetchCodeTables(context.Background(), clientB)
	if err != nil {
		t.Fatalf("session B code tables returned an error: %v", err)
	}
	for name, c := range map[string]*scriptedClient{"A": clientA, "B": clientB} {
		if len(c.requests) != 1 {
			t.Fatalf("session %s made %d request(s), want 1", name, len(c.requests))
		}
		req := c.requests[0]
		if req.Endpoint != classificatorsEndpoint {
			t.Errorf("session %s endpoint = %q, want %q", name, req.Endpoint, classificatorsEndpoint)
		}
		if string(req.Body) != `["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]` {
			t.Errorf("session %s classificator body = %s", name, req.Body)
		}
		if req.Header.Get("Accept") != acceptJSON || req.Header.Get("Content-Type") != contentTypeJSON {
			t.Errorf("session %s classificator request lacks JSON headers", name)
		}
		if req.Header.Get("Origin") != "" || len(req.PathArgs) != 0 || len(req.Query) != 0 {
			t.Errorf("session %s classificator request carried extra request data", name)
		}
	}

	wantA := map[string]int64{
		"MESSAGE_TYPE/QUESTION":         101,
		"MESSAGE_DIRECTION/HCP_PATIENT": 111,
		"MESSAGE_DIRECTION/PATIENT_HCP": 110,
		"MESSAGE_STATUS/IN_PROGRESS":    117,
		"MESSAGE_STATUS/COMPLETED":      118,
	}
	wantB := map[string]int64{
		"MESSAGE_TYPE/QUESTION":         301,
		"MESSAGE_DIRECTION/HCP_PATIENT": 311,
		"MESSAGE_DIRECTION/PATIENT_HCP": 310,
		"MESSAGE_STATUS/IN_PROGRESS":    317,
		"MESSAGE_STATUS/COMPLETED":      318,
	}
	for key, want := range wantA {
		system, code, _ := strings.Cut(key, "/")
		got, err := tablesA.lookup(system, code)
		if err != nil || got != want {
			t.Errorf("session A %s = %d/%v, want %d", key, got, err, want)
		}
	}
	for key, want := range wantB {
		system, code, _ := strings.Cut(key, "/")
		got, err := tablesB.lookup(system, code)
		if err != nil || got != want {
			t.Errorf("session B %s = %d/%v, want %d", key, got, err, want)
		}
	}
	if idA, _ := tablesA.lookup("MESSAGE_TYPE", "QUESTION"); idA == 301 {
		t.Fatal("session A table did not stay immutable per operation")
	}
	if _, err := tablesA.lookup("MESSAGE_TYPE", "MISSING"); !errors.Is(err, errUnknownClassificator) {
		t.Fatal("unknown code did not return the fixed lookup error")
	}
	if _, err := tablesA.lookup("MISSING", "QUESTION"); !errors.Is(err, errUnknownClassificator) {
		t.Fatal("unknown system did not return the fixed lookup error")
	}
}

func TestClassificatorsRejectDuplicatesAndMalformed(t *testing.T) {
	base := func(t *testing.T) []any {
		t.Helper()
		var groups []any
		if err := json.Unmarshal(fixtureBody(t, "fetch.json", "classificators_session_a"), &groups); err != nil {
			t.Fatal("classificator fixture is not a JSON array")
		}
		return groups
	}

	t.Run("duplicate code in one system", func(t *testing.T) {
		groups := base(t)
		codes := groups[0].(map[string]any)["classificatorCodes"].([]any)
		copyCode := map[string]any{"id": 999, "code": "QUESTION", "name": "Synthetic duplicate"}
		groups[0].(map[string]any)["classificatorCodes"] = append(codes, copyCode)
		if _, err := parseCodeTables(marshalJSON(t, groups)); !errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("duplicate code error = %v, want malformed", err)
		}
	})

	t.Run("duplicate id in one system", func(t *testing.T) {
		groups := base(t)
		codes := groups[0].(map[string]any)["classificatorCodes"].([]any)
		copyID := map[string]any{"id": 101, "code": "OTHER", "name": "Synthetic duplicate"}
		groups[0].(map[string]any)["classificatorCodes"] = append(codes, copyID)
		if _, err := parseCodeTables(marshalJSON(t, groups)); !errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("duplicate id error = %v, want malformed", err)
		}
	})

	t.Run("same id in another system is allowed", func(t *testing.T) {
		groups := base(t)
		codes := groups[1].(map[string]any)["classificatorCodes"].([]any)
		codes[0].(map[string]any)["id"] = 101
		if _, err := parseCodeTables(marshalJSON(t, groups)); err != nil {
			t.Fatalf("id reused across systems was refused: %v", err)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"malformed json", `{"` + malformedMarker + `":`},
		{"not an array", `{"systemCode":"MESSAGE_TYPE"}`},
		{"missing system", `[{"systemCode":"MESSAGE_TYPE","classificatorCodes":[]}]`},
		{"unknown system", `[{"systemCode":"MESSAGE_TYPE","classificatorCodes":[]},{"systemCode":"MESSAGE_DIRECTION","classificatorCodes":[]},{"systemCode":"OTHER","classificatorCodes":[]}]`},
		{"duplicate system", `[{"systemCode":"MESSAGE_TYPE","classificatorCodes":[]},{"systemCode":"MESSAGE_TYPE","classificatorCodes":[]},{"systemCode":"MESSAGE_STATUS","classificatorCodes":[]}]`},
		{"bad id", `[{"systemCode":"MESSAGE_TYPE","classificatorCodes":[{"id":"101","code":"QUESTION"}]},{"systemCode":"MESSAGE_DIRECTION","classificatorCodes":[]},{"systemCode":"MESSAGE_STATUS","classificatorCodes":[]}]`},
		{"empty code", `[{"systemCode":"MESSAGE_TYPE","classificatorCodes":[{"id":101,"code":""}]},{"systemCode":"MESSAGE_DIRECTION","classificatorCodes":[]},{"systemCode":"MESSAGE_STATUS","classificatorCodes":[]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCodeTables([]byte(tc.body))
			if err == nil || !errors.Is(err, errUnreadableAnswer) {
				t.Fatalf("parse error = %v, want malformed", err)
			}
			if strings.Contains(err.Error(), malformedMarker) || strings.Contains(err.Error(), "Synthetic") {
				t.Fatal("classificator error carried portal text")
			}
		})
	}

	t.Run("status mapping", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusForbidden, body: []byte("forbidden")}
		if _, err := fetchCodeTables(context.Background(), c); !errors.Is(err, tara.ErrMaybeExpired) {
			t.Fatalf("403 error = %v, want ErrMaybeExpired", err)
		}
	})
}

func TestClassificatorsBodyValidator(t *testing.T) {
	good := []byte(`["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]`)
	if err := validateClassificatorsBody(good); err != nil {
		t.Fatalf("canonical body refused: %v", err)
	}
	for _, bad := range []string{
		`["MESSAGE_TYPE"]`,
		`["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS","EXTRA"]`,
		`["MESSAGE_STATUS","MESSAGE_DIRECTION","MESSAGE_TYPE"]`,
		`{"systemCode":"MESSAGE_TYPE"}`,
	} {
		if err := validateClassificatorsBody([]byte(bad)); err == nil {
			t.Errorf("classificator body %s was accepted", bad)
		}
	}
}
