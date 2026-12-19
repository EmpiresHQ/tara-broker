package eesti

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// reportedSelf is one staged self report a fake reporter received.
type reportedSelf struct {
	actor tara.Actor
	phone string
}

// reportClient is a fake client that records every self report the plugin
// stages, so that the tests assert the parser's exact evidence.
type reportClient struct {
	*taratest.FakeClient
	mu      sync.Mutex
	reports []reportedSelf
}

// ReportSelf records one staged report.
func (c *reportClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, reportedSelf{actor: actor, phone: phoneHint})
	return nil
}

// takeReports returns and clears the reports recorded so far.
func (c *reportClient) takeReports() []reportedSelf {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]reportedSelf(nil), c.reports...)
	c.reports = nil
	return out
}

// requireReportedActor asserts exactly one report of want with no phone hint.
// The identity itself is never printed.
func requireReportedSelf(t *testing.T, what string, reports []reportedSelf, want tara.Actor) {
	t.Helper()
	if len(reports) != 1 {
		t.Fatalf("%s reported %d self observation(s), want 1", what, len(reports))
	}
	if reports[0].actor.ID != want.ID {
		t.Errorf("%s reported a different identity", what)
		return
	}
	if reports[0].actor.Name != want.Name {
		t.Errorf("%s reported a different name", what)
	}
	if reports[0].actor.Kind != want.Kind {
		t.Errorf("%s reported a different kind", what)
	}
	if reports[0].actor.Relation != want.Relation {
		t.Errorf("%s reported a different relation", what)
	}
	if reports[0].phone != "" {
		t.Errorf("%s reported a phone hint, want none", what)
	}
}

// requireNoSelfReport asserts that no self observation was staged.
func requireNoSelfReport(t *testing.T, what string, reports []reportedSelf) {
	t.Helper()
	if len(reports) != 0 {
		t.Errorf("%s reported %d self observation(s), want none", what, len(reports))
	}
}

func TestEestiRegistryUserinfo(t *testing.T) {
	owner := tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	}

	t.Run("liveness reports the normalized owner", func(t *testing.T) {
		fc := newTestClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))

		expiresAt, err := newTestService().Liveness(context.Background(), rc)
		if err != nil {
			t.Fatalf("Liveness() error code %q, want nil", tara.CodeOf(err))
		}
		if !expiresAt.Equal(wantLoginExpiry) {
			t.Errorf("Liveness() expiry = %s, want %s",
				expiresAt.UTC().Format("15:04:05"), wantLoginExpiry.Format("15:04:05"))
		}
		requireReportedSelf(t, "Liveness", rc.takeReports(), owner)
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("Liveness() made %d request(s), want one userinfo request", len(reqs))
		}
	})

	t.Run("refresh reports the same normalized owner", func(t *testing.T) {
		fc := newTestClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("extend", 200, "")
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))

		expiresAt, err := newTestService().Refresh(context.Background(), rc)
		if err != nil {
			t.Fatalf("Refresh() error code %q, want nil", tara.CodeOf(err))
		}
		if !expiresAt.Equal(wantLoginExpiry) {
			t.Errorf("Refresh() expiry = %s, want %s",
				expiresAt.UTC().Format("15:04:05"), wantLoginExpiry.Format("15:04:05"))
		}
		requireReportedSelf(t, "Refresh", rc.takeReports(), owner)
		reqs := fc.Requests()
		if len(reqs) != 2 || reqs[0].Endpoint != "extend" || reqs[1].Endpoint != "userinfo" {
			t.Errorf("Refresh() made %d request(s), want extend then userinfo", len(reqs))
		}
	})

	t.Run("verified person tool reports the same owner", func(t *testing.T) {
		fc := taratest.NewFakeClient(newTestService(), true)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		op := taratest.NewOp(fc, owner, owner)
		op.Client = rc

		got, err := newTestService().handleWhoami(context.Background(), op, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("whoami error code %q, want nil", tara.CodeOf(err))
		}
		res, ok := got.(whoamiResult)
		if !ok {
			t.Fatalf("whoami returned a result of an unexpected type")
		}
		if res.PersonalCode != testSubjectCode || res.Name != testSubjectName {
			t.Errorf("whoami projection changed: got code/name fields that do not match the owner")
		}
		requireReportedSelf(t, "whoami", rc.takeReports(), owner)
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("whoami made %d request(s), want one userinfo request", len(reqs))
		}
	})

	t.Run("company identity is ignored", func(t *testing.T) {
		fc := newTestClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.company.json"))

		expiresAt, err := newTestService().Liveness(context.Background(), rc)
		if err != nil {
			t.Fatalf("Liveness() on a company session error code %q, want nil", tara.CodeOf(err))
		}
		if !expiresAt.Equal(wantLoginExpiry) {
			t.Errorf("Liveness() on a company session returned an unexpected expiry")
		}
		requireNoSelfReport(t, "Liveness on company session", rc.takeReports())
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("Liveness() on a company session made %d request(s), want one userinfo request", len(reqs))
		}

		tfc := taratest.NewFakeClient(newTestService(), true)
		trc := &reportClient{FakeClient: tfc}
		tfc.On("userinfo", 200, taratest.Testdata(t, "userinfo.company.json"))
		op := taratest.NewOp(tfc, owner, owner)
		op.Client = trc
		if _, err := newTestService().handleWhoami(context.Background(), op, json.RawMessage(`{}`)); err == nil {
			t.Fatalf("whoami accepted a company session")
		} else if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("whoami on a company session error code = %q, want %q",
				tara.CodeOf(err), tara.CodeBadRequest)
		}
		requireNoSelfReport(t, "whoami on company session", trc.takeReports())
		if reqs := tfc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("whoami on a company session made %d request(s), want one userinfo request", len(reqs))
		}
	})

	t.Run("malformed userinfo reports nothing", func(t *testing.T) {
		fc := newTestClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, `{"personalCode":"EE123","fullName":"X",`+
			`"loginExpireDate":1893456000000,"govsso":{"expiration":1893456300},`+
			`"representedParty":{"type":"CITIZEN"}}`)

		if _, err := newTestService().Liveness(context.Background(), rc); tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("Liveness() on malformed userinfo error code = %q, want %q",
				tara.CodeOf(err), tara.CodeUpstream)
		}
		requireNoSelfReport(t, "Liveness on malformed userinfo", rc.takeReports())
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("Liveness() on malformed userinfo made %d request(s), want one userinfo request", len(reqs))
		}
	})
}
