package tara

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic practitioner fixture the care sink tests report. None of the
// values is a real doctor, clinic or platform.
const (
	careTestGP           = "G1"
	careTestGPName       = "Doctor One"
	careTestGPList       = "List One"
	careTestPracticeReg  = "12345678"
	careTestPracticeName = "Clinic One"
	careTestPlatformCode = "PC1"
	careTestPlatformName = "Platform One"
	careTestPlatformHost = "care.example"
	careOtherService     = "other"
)

// careTestService is the test plugin that is registered as the care source.
type careTestService struct {
	*testService
}

var _ CareSource = (*careTestService)(nil)

func (s *careTestService) ReadCare(context.Context, *Op) (CareData, error) {
	return CareData{}, nil
}

// otherTestService is a second portal that is not the registered care source.
type otherTestService struct {
	*testService
}

func (s *otherTestService) Name() string { return careOtherService }

// careTestData is the valid synthetic observation the tests report.
func careTestData() CareData {
	return CareData{
		GPCode:       careTestGP,
		GPName:       careTestGPName,
		GPList:       careTestGPList,
		PracticeReg:  careTestPracticeReg,
		PracticeName: careTestPracticeName,
		PlatformCode: careTestPlatformCode,
		PlatformName: careTestPlatformName,
		PlatformHost: careTestPlatformHost,
	}
}

// careEnv is one connected core whose care source is enabled, enrolled as the
// canonical owner and has the owner and one child in its actor cache.
type careEnv struct {
	c           *Core
	p           *fakeportal.Portal
	st          *store.Store
	ownerPerson int64
	childPerson int64
	now         int64
}

// adoptCareSession connects one service as the canonical synthetic owner.
func adoptCareSession(t *testing.T, c *Core, p *fakeportal.Portal, service string, loginPerson bool) {
	t.Helper()
	now := p.Clock.Now()
	expires := now.Add(24 * time.Hour)
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(registryOwnerCode),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  expires.Unix(),
	}}
	err := c.adoptSession(service, Actor{
		ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF",
	}, store.Session{
		Service:     service,
		UserAgent:   DefaultUserAgent,
		Cookies:     cookies,
		ExpiresAt:   expires.Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		LoginPerson: loginPerson,
	})
	if err != nil {
		t.Fatalf("adopting a test session for %q returned an error", service)
	}
}

// newCareEnv builds the connected care-source core with one enrolled owner and
// one cached child under canonical synthetic codes.
func newCareEnv(t *testing.T) *careEnv {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	p.SetTTL(48 * time.Hour)
	st := testStore(t)
	def := &careTestService{testService: newTestService(p)}
	c := newTestCore(t, st, p, def)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the care test service returned an error")
	}
	adoptCareSession(t, c, p, runService, true)
	now := p.Clock.Now().Unix()
	rows := []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
		{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now},
	}
	if err := st.ReplaceActors(runService, registryOwnerCode, rows); err != nil {
		t.Fatalf("seeding the care actor cache returned an error")
	}
	ownerPerson, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("resolving the owner person reference returned an error")
	}
	child, err := st.KnownIdentity(registryChildCode)
	if err != nil {
		t.Fatalf("resolving the child person reference returned an error")
	}
	p.ResetRequests()
	return &careEnv{
		c: c, p: p, st: st,
		ownerPerson: ownerPerson, childPerson: child.PersonID, now: now,
	}
}

// careHistoryPage reads the first care history page of one person.
func careHistoryPage(t *testing.T, st *store.Store, personID int64) store.CarePage {
	t.Helper()
	page, err := st.CareHistory(personID, runService, 0, 5)
	if err != nil {
		t.Fatalf("CareHistory returned an error")
	}
	return page
}

// careCurrent returns the current stored care record, failing the test when
// the person has none.
func careCurrent(t *testing.T, what string, page store.CarePage) store.CareRecord {
	t.Helper()
	if page.Current == nil {
		t.Fatalf("%s: care history has no current record", what)
	}
	return *page.Current
}

// checkCareRecord asserts every field of one stored care record without
// printing a whole struct or an identity code.
func checkCareRecord(t *testing.T, what string, got store.CareRecord, at int64, source string, personID int64, data CareData) {
	t.Helper()
	if got.Source != source {
		t.Errorf("%s: source is %q, want %q", what, got.Source, source)
	}
	if got.PersonID != personID {
		t.Errorf("%s: person reference does not match the observed person", what)
	}
	if got.GPCode != data.GPCode {
		t.Errorf("%s: GP code is %q, want %q", what, got.GPCode, data.GPCode)
	}
	if got.GPName != data.GPName {
		t.Errorf("%s: GP name is %q, want %q", what, got.GPName, data.GPName)
	}
	if got.GPList != data.GPList {
		t.Errorf("%s: GP list is %q, want %q", what, got.GPList, data.GPList)
	}
	if got.PracticeReg != data.PracticeReg {
		t.Errorf("%s: practice registration is %q, want %q", what, got.PracticeReg, data.PracticeReg)
	}
	if got.PracticeName != data.PracticeName {
		t.Errorf("%s: practice name is %q, want %q", what, got.PracticeName, data.PracticeName)
	}
	if got.PlatformCode != data.PlatformCode {
		t.Errorf("%s: platform code is %q, want %q", what, got.PlatformCode, data.PlatformCode)
	}
	if got.PlatformName != data.PlatformName {
		t.Errorf("%s: platform name is %q, want %q", what, got.PlatformName, data.PlatformName)
	}
	if got.PlatformHost != data.PlatformHost {
		t.Errorf("%s: platform host is %q, want %q", what, got.PlatformHost, data.PlatformHost)
	}
	if got.ValidFrom != at || got.LastCheckedAt != at || got.FirstSeen != at || got.LastSeen != at {
		t.Errorf("%s: care times are %d/%d/%d/%d, want all %d",
			what, got.ValidFrom, got.LastCheckedAt, got.FirstSeen, got.LastSeen, at)
	}
	if got.CheckSeq != 1 {
		t.Errorf("%s: check sequence is %d, want 1", what, got.CheckSeq)
	}
	if got.ValidTo != nil {
		t.Errorf("%s: valid_to is set, want an open assignment", what)
	}
	if got.ChangedAt != nil {
		t.Errorf("%s: changed_at is set, want no change notice on first discovery", what)
	}
	if got.StaleHint {
		t.Errorf("%s: stale hint is set, want none", what)
	}
}

// TestReportCareBindsSubject checks that a care observation reported during an
// operation of the child is stored under the child only, with the core's
// service, principal and verified subject rather than anything from the data.
func TestReportCareBindsSubject(t *testing.T) {
	env := newCareEnv(t)
	data := careTestData()
	_, subject, err := env.c.Run(context.Background(), runService, registryChildCode, RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			if rerr := ReportCare(op.Client, data); rerr != nil {
				return nil, rerr
			}
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("the care reporting operation returned an error: %v", err)
	}
	if subject.ID != registryChildCode {
		t.Fatal("the operation did not act as the child")
	}
	childPage := careHistoryPage(t, env.st, env.childPerson)
	record := careCurrent(t, "child", childPage)
	checkCareRecord(t, "child", record, env.now, runService, env.childPerson, data)

	ownerPage := careHistoryPage(t, env.st, env.ownerPerson)
	if ownerPage.Current != nil {
		t.Fatal("the child observation was stored under the owner")
	}
	if len(ownerPage.Previous) != 0 {
		t.Fatal("the child observation created owner history")
	}
}

// TestLateCareRejected races a disable against a callback that reports care
// after the service was disabled. The report is refused and nothing is stored.
func TestLateCareRejected(t *testing.T) {
	env := newCareEnv(t)
	ready := make(chan struct{})
	proceed := make(chan struct{})
	done := make(chan struct{})
	var reportErr error
	go func() {
		defer close(done)
		_, _, _ = env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				close(ready)
				<-proceed
				reportErr = ReportCare(op.Client, careTestData())
				return "ok", nil
			})
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("the care callback did not start within 2 s")
	}
	if err := env.c.Disable(runService, "admin"); err != nil {
		close(proceed)
		t.Fatalf("disabling the care test service returned an error")
	}
	close(proceed)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the care callback did not finish within 2 s")
	}
	if reportErr == nil {
		t.Fatal("a care report after disable was accepted")
	}
	if CodeOf(reportErr) != CodeNotConnected {
		t.Fatalf("a care report after disable gave code %q, want %q", CodeOf(reportErr), CodeNotConnected)
	}
	if reportErr.Error() != "not_connected: session changed" {
		t.Fatalf("a care report after disable gave %q, want the session-changed error", reportErr.Error())
	}
	if page := careHistoryPage(t, env.st, env.ownerPerson); page.Current != nil || len(page.Previous) != 0 {
		t.Fatal("a rejected late care report was stored")
	}
}

// TestCareSinkScopes checks that only the registered care source's operation
// client reports care, that closed and unauthenticated clients and unsettled
// subjects are refused, and that malformed observation data is rejected.
func TestCareSinkScopes(t *testing.T) {
	t.Run("other service", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.SetTTL(48 * time.Hour)
		st := testStore(t)
		careSvc := &careTestService{testService: newTestService(p)}
		otherSvc := &otherTestService{testService: newTestService(p)}
		c := newTestCore(t, st, p, careSvc, otherSvc)
		for _, name := range []string{runService, careOtherService} {
			if err := c.Enable(name, "admin"); err != nil {
				t.Fatalf("enabling the test service %q returned an error", name)
			}
		}
		adoptCareSession(t, c, p, runService, true)
		adoptCareSession(t, c, p, careOtherService, false)
		var got error
		_, _, err := c.Run(context.Background(), careOtherService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				got = ReportCare(op.Client, careTestData())
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the operation on the other service returned an error: %v", err)
		}
		if got == nil || got.Error() != "bad_request: care reporting is not enabled" {
			t.Fatalf("care report on a non-source service gave %v, want the not-enabled error", got)
		}
	})

	t.Run("closed client", func(t *testing.T) {
		env := newCareEnv(t)
		var captured Client
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				captured = op.Client
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the operation returned an error: %v", err)
		}
		got := ReportCare(captured, careTestData())
		if got == nil || got.Error() != "bad_request: operation is over" {
			t.Fatalf("care report on a closed client gave %v, want the operation-over error", got)
		}
	})

	t.Run("unauthenticated client", func(t *testing.T) {
		env := newCareEnv(t)
		s := testSvc(t, env.c)
		s.mu.Lock()
		sess, gen := s.sess, s.gen
		s.mu.Unlock()
		if sess == nil {
			t.Fatal("the care test service has no live session")
		}
		cl := &client{
			sess: sess, def: s.def, agent: true, closed: new(atomic.Bool),
			care: &careTarget{c: env.c, s: s, service: runService, gen: gen, sess: sess},
		}
		got := ReportCare(cl, careTestData())
		if got == nil || got.Error() != "bad_request: care report is not authenticated" {
			t.Fatalf("care report without a principal and subject gave %v, want the not-authenticated error", got)
		}
	})

	t.Run("unsettled subject", func(t *testing.T) {
		env := newCareEnv(t)
		s := testSvc(t, env.c)
		s.mu.Lock()
		if s.sess == nil {
			s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		s.sess.unsettledSince = env.p.Clock.Now()
		s.mu.Unlock()
		var got error
		_, _, _ = env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				got = ReportCare(op.Client, careTestData())
				return "ok", nil
			})
		if got == nil || got.Error() != "upstream_failure: identity is not settled" {
			t.Fatalf("care report with an unsettled subject gave %v, want the not-settled error", got)
		}
		if page := careHistoryPage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Fatal("care reported with an unsettled subject was stored")
		}
	})

	t.Run("independent of self report state", func(t *testing.T) {
		env := newCareEnv(t)
		var conflictErr, careErr error
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf(registryOwnerName), ""); rerr != nil {
					return nil, rerr
				}
				other := Actor{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF"}
				conflictErr = ReportSelf(op.Client, other, "")
				careErr = ReportCare(op.Client, careTestData())
				return "ok", nil
			})
		if conflictErr == nil {
			t.Fatal("a conflicting self report was accepted")
		}
		if careErr != nil {
			t.Fatalf("a care report after a self conflict returned %v, want acceptance", careErr)
		}
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("the confused self report left code %q, want %q", CodeOf(err), CodeUpstream)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after a self conflict", page)
		checkCareRecord(t, "owner after a self conflict", record, env.now, runService, env.ownerPerson, careTestData())
	})

	t.Run("duplicate report is deduplicated", func(t *testing.T) {
		env := newCareEnv(t)
		data := careTestData()
		var dupErr error
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportCare(op.Client, data); rerr != nil {
					return nil, rerr
				}
				dupErr = ReportCare(op.Client, data)
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the duplicate reporting operation returned an error: %v", err)
		}
		if dupErr != nil {
			t.Fatalf("an identical duplicate care report returned %v, want acceptance", dupErr)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after a duplicate report", page)
		checkCareRecord(t, "owner after a duplicate report", record, env.now, runService, env.ownerPerson, data)
		if len(page.Previous) != 0 {
			t.Fatal("a duplicate care report created history")
		}
	})

	t.Run("conflicting report is rejected", func(t *testing.T) {
		env := newCareEnv(t)
		first := careTestData()
		var conflictErr error
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportCare(op.Client, first); rerr != nil {
					return nil, rerr
				}
				other := first
				other.GPCode = "G2"
				conflictErr = ReportCare(op.Client, other)
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the conflicting reporting operation returned an error: %v", err)
		}
		if conflictErr == nil || conflictErr.Error() != "bad_request: conflicting care report" {
			t.Fatalf("a conflicting care report gave %v, want the conflict error", conflictErr)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after a conflicting report", page)
		checkCareRecord(t, "owner after a conflicting report", record, env.now, runService, env.ownerPerson, first)
		if len(page.Previous) != 0 {
			t.Fatal("a conflicting care report created history")
		}
	})

	t.Run("invalid data", func(t *testing.T) {
		cases := []struct {
			name    string
			mutate  func(*CareData)
			wantErr string
		}{
			{
				name:    "missing GP code",
				mutate:  func(d *CareData) { d.GPCode = "  " },
				wantErr: "bad_request: care report has no GP code",
			},
			{
				name:    "bad practice registration",
				mutate:  func(d *CareData) { d.PracticeReg = "1234567" },
				wantErr: "bad_request: care report has an invalid practice registration",
			},
			{
				name:    "bad platform host",
				mutate:  func(d *CareData) { d.PlatformHost = "user@care.example" },
				wantErr: "bad_request: care report has an invalid platform host",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newCareEnv(t)
				data := careTestData()
				tc.mutate(&data)
				var got error
				_, _, _ = env.c.Run(context.Background(), runService, "", RunHooks{},
					func(ctx context.Context, op *Op) (any, error) {
						got = ReportCare(op.Client, data)
						return "ok", nil
					})
				if got == nil || got.Error() != tc.wantErr {
					t.Fatalf("malformed care report gave %v, want %q", got, tc.wantErr)
				}
				if page := careHistoryPage(t, env.st, env.ownerPerson); page.Current != nil {
					t.Fatal("a malformed care report was stored")
				}
			})
		}
	})
}

// TestCareSurvivesLaterReadFailure checks that an accepted practitioner
// observation is committed at report time even when a later unrelated sibling
// read fails or the operation context expires.
func TestCareSurvivesLaterReadFailure(t *testing.T) {
	t.Run("later read failure", func(t *testing.T) {
		env := newCareEnv(t)
		data := careTestData()
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportCare(op.Client, data); rerr != nil {
					return nil, rerr
				}
				resp, derr := op.Client.Do(ctx, Request{Endpoint: "data"})
				if derr != nil {
					return nil, derr
				}
				if resp.Status != http.StatusBadRequest {
					return nil, Errf(CodeUpstream, "unexpected contact answer")
				}
				return nil, Errf(CodeUpstream, "contact details failed")
			})
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("the later read failure gave code %q, want %q", CodeOf(err), CodeUpstream)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after a later read failure", page)
		checkCareRecord(t, "owner after a later read failure", record, env.now, runService, env.ownerPerson, data)
	})

	t.Run("report timestamp is not shifted by a later sibling delay", func(t *testing.T) {
		env := newCareEnv(t)
		data := careTestData()
		_, _, err := env.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportCare(op.Client, data); rerr != nil {
					return nil, rerr
				}
				env.p.Clock.Advance(60 * time.Second)
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the reporting operation returned an error: %v", err)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after a sibling delay", page)
		checkCareRecord(t, "owner after a sibling delay", record, env.now, runService, env.ownerPerson, data)
	})

	t.Run("survives an expired operation context", func(t *testing.T) {
		env := newCareEnv(t)
		data := careTestData()
		env.c.shutdownGrace = time.Millisecond
		reported := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = env.c.Run(context.Background(), runService, "", RunHooks{},
				func(ctx context.Context, op *Op) (any, error) {
					if rerr := ReportCare(op.Client, data); rerr != nil {
						return nil, rerr
					}
					close(reported)
					<-ctx.Done()
					return nil, Errf(CodeTimeout, "sibling timed out")
				})
		}()
		select {
		case <-reported:
		case <-time.After(2 * time.Second):
			t.Fatal("the care callback did not report within 2 s")
		}
		env.c.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("the care operation did not finish within 2 s")
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after an expired operation context", page)
		checkCareRecord(t, "owner after an expired operation context", record, env.now, runService, env.ownerPerson, data)
	})
}
