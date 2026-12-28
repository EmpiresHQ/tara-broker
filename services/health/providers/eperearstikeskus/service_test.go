package eperearstikeskus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	testOwnerCode     = "60001019906"
	testOwnerName     = "Test Patient"
	testOwnerPersonID = int64(500001)
)

type selfSighting struct {
	actor tara.Actor
}

type scriptedClient struct {
	status   int
	body     []byte
	err      error
	requests []tara.Request
	reports  []selfSighting
}

func (c *scriptedClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	c.requests = append(c.requests, req)
	if c.err != nil {
		return nil, c.err
	}
	return &tara.Response{Status: c.status, Body: append([]byte(nil), c.body...)}, nil
}

func (c *scriptedClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.reports = append(c.reports, selfSighting{actor: actor})
	return nil
}

func readTestdata(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read testdata/%s: %v", name, err)
	}
	return data
}

func fixtureBody(t testing.TB, file, name string) json.RawMessage {
	t.Helper()
	var all map[string]json.RawMessage
	if err := json.Unmarshal(readTestdata(t, file), &all); err != nil {
		t.Fatalf("testdata/%s is not JSON", file)
	}
	raw, ok := all[name]
	if !ok {
		t.Fatalf("testdata/%s has no %s fixture", file, name)
	}
	var entry struct {
		HTTPStatus int             `json:"http_status"`
		Body       json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil || entry.HTTPStatus == 0 || len(entry.Body) == 0 {
		t.Fatalf("testdata/%s %s fixture is malformed", file, name)
	}
	return append(json.RawMessage(nil), entry.Body...)
}

func contextFixture(t testing.TB, name string) []byte {
	t.Helper()
	return []byte(fixtureBody(t, "context.json", name))
}

func contextFixtureTop(t testing.TB, name string) map[string]json.RawMessage {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(contextFixture(t, name), &top); err != nil || top == nil {
		t.Fatal("context fixture is not an object")
	}
	return top
}

func marshalJSON(t testing.TB, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal("could not build JSON")
	}
	return raw
}

func requireContextRequest(t *testing.T, c *scriptedClient) {
	t.Helper()
	if len(c.requests) != 1 {
		t.Fatalf("made %d request(s), want one context read", len(c.requests))
	}
	req := c.requests[0]
	if req.Endpoint != contextEndpoint {
		t.Errorf("endpoint = %q, want %q", req.Endpoint, contextEndpoint)
	}
	if req.Header.Get("Accept") != acceptJSON || req.Header.Get("Content-Type") != contentTypeJSON {
		t.Error("context request did not carry the JSON headers")
	}
	if req.Header.Get("Origin") != "" {
		t.Error("plugin set Origin itself, want the core to derive it")
	}
	if len(req.Query) != 0 || len(req.PathArgs) != 0 || len(req.Body) != 0 {
		t.Error("context request carried query, path arguments or a body")
	}
}

func requireContextStep(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a context error")
	}
	step, ok := err.(interface{ LoginStep() string })
	if !ok {
		t.Fatal("context error does not name its step")
	}
	if step.LoginStep() != "context" {
		t.Fatalf("context error step = %q, want context", step.LoginStep())
	}
}

func TestContextIdentity(t *testing.T) {
	owner := tara.Actor{ID: testOwnerCode, Name: testOwnerName, Kind: "person", Relation: "SELF"}
	selfBody := contextFixture(t, "self")

	t.Run("self complete login", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: selfBody}
		svc := newService("")
		actor, exp, err := svc.CompleteLogin(context.Background(), c)
		if err != nil {
			t.Fatalf("CompleteLogin returned an error: code %q", tara.CodeOf(err))
		}
		if !exp.IsZero() {
			t.Error("CompleteLogin claimed an expiry the portal did not report")
		}
		requireActor(t, actor, owner)
		requireContextRequest(t, c)
		if len(c.reports) != 1 {
			t.Fatalf("reported self %d time(s), want 1", len(c.reports))
		}
		requireActor(t, c.reports[0].actor, owner)
	})

	t.Run("self liveness and verify", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: selfBody}
		svc := newService("")
		if _, err := svc.Liveness(context.Background(), c); err != nil {
			t.Fatalf("Liveness returned an error: code %q", tara.CodeOf(err))
		}
		actor, err := svc.VerifySelf(context.Background(), c)
		if err != nil {
			t.Fatalf("VerifySelf returned an error: code %q", tara.CodeOf(err))
		}
		requireActor(t, actor, owner)
		if len(c.requests) != 2 {
			t.Fatalf("made %d request(s), want two context reads", len(c.requests))
		}
	})

	t.Run("anonymous null expires", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "anonymous")}
		svc := newService("")
		_, _, err := svc.CompleteLogin(context.Background(), c)
		if !errors.Is(err, tara.ErrExpired) {
			t.Fatalf("anonymous CompleteLogin error = %v, want ErrExpired", err)
		}
		requireContextStep(t, err)
	})

	t.Run("false also expires", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		top["isAuthorizedUser"] = json.RawMessage("false")
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		svc := newService("")
		if _, err := svc.Liveness(context.Background(), c); !errors.Is(err, tara.ErrExpired) {
			t.Fatalf("false Liveness error = %v, want ErrExpired", err)
		}
	})

	t.Run("representative refused", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "representative")}
		svc := newService("")
		_, _, err := svc.CompleteLogin(context.Background(), c)
		if !errors.Is(err, errNotSelf) {
			t.Fatalf("representative CompleteLogin error = %v, want fixed not-self error", err)
		}
		requireContextStep(t, err)
	})

	t.Run("terms missing refuses before data", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "terms_missing")}
		svc := newService("")
		_, _, err := svc.CompleteLogin(context.Background(), c)
		if !errors.Is(err, errTermsNotAccepted) {
			t.Fatalf("terms-missing CompleteLogin error = %v, want fixed terms error", err)
		}
		requireContextStep(t, err)
		requireContextRequest(t, c)
	})

	t.Run("terms null refuses", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		top["termsOutput"] = json.RawMessage("null")
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		svc := newService("")
		_, _, err := svc.CompleteLogin(context.Background(), c)
		if !errors.Is(err, errTermsNotAccepted) {
			t.Fatalf("null terms CompleteLogin error = %v, want fixed terms error", err)
		}
	})

	t.Run("mismatched principal code refused", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		var principal map[string]json.RawMessage
		if err := json.Unmarshal(top["principal"], &principal); err != nil {
			t.Fatal("principal fixture is malformed")
		}
		principal["personalCode"] = json.RawMessage(`"39001010000"`)
		top["principal"] = marshalJSON(t, principal)
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		svc := newService("")
		if _, _, err := svc.CompleteLogin(context.Background(), c); !errors.Is(err, errNotSelf) {
			t.Fatalf("mismatched principal error = %v, want fixed not-self error", err)
		}
	})

	t.Run("mismatched representer id refused", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		var rep map[string]json.RawMessage
		if err := json.Unmarshal(top["representerPerson"], &rep); err != nil {
			t.Fatal("representer fixture is malformed")
		}
		rep["id"] = json.RawMessage("500002")
		top["representerPerson"] = marshalJSON(t, rep)
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		svc := newService("")
		if _, _, err := svc.CompleteLogin(context.Background(), c); !errors.Is(err, errNotSelf) {
			t.Fatalf("mismatched representer error = %v, want fixed not-self error", err)
		}
	})

	t.Run("represented institution refused", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		top["representedInstitution"] = json.RawMessage(`{"id":1}`)
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		svc := newService("")
		if _, _, err := svc.CompleteLogin(context.Background(), c); !errors.Is(err, errNotSelf) {
			t.Fatalf("represented institution error = %v, want fixed not-self error", err)
		}
	})

	t.Run("status mapping", func(t *testing.T) {
		svc := newService("")
		for _, tc := range []struct {
			status int
			liven  bool
			want   error
		}{
			{http.StatusUnauthorized, true, tara.ErrExpired},
			{http.StatusUnauthorized, false, tara.ErrMaybeExpired},
			{http.StatusForbidden, true, tara.ErrMaybeExpired},
			{http.StatusForbidden, false, tara.ErrMaybeExpired},
		} {
			c := &scriptedClient{status: tc.status}
			if tc.liven {
				_, err := svc.Liveness(context.Background(), c)
				if !errors.Is(err, tc.want) {
					t.Errorf("Liveness status %d error = %v, want %v", tc.status, err, tc.want)
				}
			} else {
				_, _, err := svc.CompleteLogin(context.Background(), c)
				if !errors.Is(err, tc.want) {
					t.Errorf("CompleteLogin status %d error = %v, want %v", tc.status, err, tc.want)
				}
			}
		}
	})
}

func TestAnonymous200(t *testing.T) {
	svc := newService("")
	t.Run("null is not authenticated", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "anonymous")}
		_, err := svc.VerifySelf(context.Background(), c)
		if !errors.Is(err, tara.ErrExpired) {
			t.Fatalf("null flag error = %v, want ErrExpired", err)
		}
	})
	t.Run("false is not authenticated", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		top["isAuthorizedUser"] = json.RawMessage("false")
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		_, err := svc.VerifySelf(context.Background(), c)
		if !errors.Is(err, tara.ErrExpired) {
			t.Fatalf("false flag error = %v, want ErrExpired", err)
		}
	})
	t.Run("missing flag is malformed", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "malformed_missing_flag")}
		_, err := svc.VerifySelf(context.Background(), c)
		if err == nil || errors.Is(err, tara.ErrExpired) {
			t.Fatalf("missing flag error = %v, want malformed not expired", err)
		}
		if !errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("missing flag error = %v, want unreadable answer", err)
		}
		requireContextStep(t, err)
	})
	t.Run("wrong type is malformed", func(t *testing.T) {
		top := contextFixtureTop(t, "self")
		top["isAuthorizedUser"] = json.RawMessage(`"true"`)
		c := &scriptedClient{status: http.StatusOK, body: marshalJSON(t, top)}
		_, err := svc.VerifySelf(context.Background(), c)
		if !errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("wrong flag type error = %v, want unreadable answer", err)
		}
	})
	t.Run("errors carry no portal values", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: []byte(`{"isAuthorizedUser":true,"personalCode":"SECRET-PORTAL-MARKER"}`)}
		_, _, err := svc.CompleteLogin(context.Background(), c)
		if err == nil {
			t.Fatal("malformed context did not fail")
		}
		for _, marker := range []string{"SECRET-PORTAL-MARKER", testOwnerCode, "test-session", "test-jsession"} {
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("context error carried a portal value")
			}
		}
	})
}

func requireActor(t *testing.T, got, want tara.Actor) {
	t.Helper()
	if got.ID != want.ID {
		t.Error("actor id differs")
	}
	if got.Name != want.Name {
		t.Errorf("actor name = %q, want %q", got.Name, want.Name)
	}
	if got.Kind != want.Kind || got.Relation != want.Relation {
		t.Errorf("actor kind/relation = %q/%q, want %q/%q", got.Kind, got.Relation, want.Kind, want.Relation)
	}
}
