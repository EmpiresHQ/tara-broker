package tara

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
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
		Binding:     "govsso",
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
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the care callback did not start within the real-time wait limit")
	}
	if err := env.c.Disable(runService, "admin"); err != nil {
		close(proceed)
		t.Fatalf("disabling the care test service returned an error")
	}
	close(proceed)
	select {
	case <-done:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the care callback did not finish within the real-time wait limit")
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
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the care callback did not report within the real-time wait limit")
		}
		env.c.Close()
		select {
		case <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the care operation did not finish within the real-time wait limit")
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		record := careCurrent(t, "owner after an expired operation context", page)
		checkCareRecord(t, "owner after an expired operation context", record, env.now, runService, env.ownerPerson, data)
	})
}

// The synthetic target portals of the practice evidence tests.
const (
	practiceTargetService = "target"
	practiceOtherService  = "other"
	practiceLocalOne      = "L1"
	practiceLocalTwo      = "L2"
	practiceLocalGP       = "LG1"
)

// newPracticeEnv builds the connected care source with one registered route
// for the owner and two target portals: only target owns the route's platform
// claim.
func newPracticeEnv(t *testing.T) *careEnv {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	p.SetTTL(48 * time.Hour)
	st := testStore(t)
	source := &careTestService{testService: newTestService(p)}
	target := namedService{testService: newTestService(p), name: practiceTargetService}
	other := namedService{testService: newTestService(p), name: practiceOtherService}
	opts := testCoreOptions(st, p, source, target, other)
	targetPolicy := goodPolicy()
	targetPolicy.Platforms = PlatformClaims{Hosts: []string{careTestPlatformHost}}
	otherPolicy := goodPolicy()
	otherPolicy.Platforms = PlatformClaims{Hosts: []string{"other.example"}}
	opts.Policies = map[string]Policy{
		runService:            goodPolicy(),
		practiceTargetService: targetPolicy,
		practiceOtherService:  otherPolicy,
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	for _, name := range []string{runService, practiceTargetService, practiceOtherService} {
		if err := c.Enable(name, "admin"); err != nil {
			t.Fatalf("enabling %q returned an error", name)
		}
	}
	adoptCareSession(t, c, p, runService, true)
	adoptCareSession(t, c, p, practiceTargetService, false)
	adoptCareSession(t, c, p, practiceOtherService, false)
	now := p.Clock.Now().Unix()
	if err := st.ReplaceActors(runService, registryOwnerCode, []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
		{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now},
	}); err != nil {
		t.Fatalf("seeding the care actor cache returned an error: %v", err)
	}
	data := careTestData()
	if err := st.RecordCare(runService, registryOwnerCode, registryOwnerCode, store.CareRecord{
		GPCode:       data.GPCode,
		GPName:       data.GPName,
		GPList:       data.GPList,
		PracticeReg:  data.PracticeReg,
		PracticeName: data.PracticeName,
		PlatformCode: data.PlatformCode,
		PlatformName: data.PlatformName,
		PlatformHost: data.PlatformHost,
	}, now); err != nil {
		t.Fatalf("seeding the care route returned an error: %v", err)
	}
	ownerPerson, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("resolving the owner person reference returned an error: %v", err)
	}
	child, err := st.KnownIdentity(registryChildCode)
	if err != nil {
		t.Fatalf("resolving the child person reference returned an error: %v", err)
	}
	p.ResetRequests()
	return &careEnv{
		c: c, p: p, st: st,
		ownerPerson: ownerPerson, childPerson: child.PersonID, now: now,
	}
}

// expectSameCare compares every field of two care records without printing a
// struct or an identity code.
func expectSameCare(t *testing.T, what string, got, want store.CareRecord) {
	t.Helper()
	if got.AssignmentID != want.AssignmentID || got.RouteID != want.RouteID ||
		got.PersonID != want.PersonID || got.CheckSeq != want.CheckSeq {
		t.Errorf("%s: ids or sequence changed from %d/%d/%d/%d to %d/%d/%d/%d", what,
			want.AssignmentID, want.RouteID, want.PersonID, want.CheckSeq,
			got.AssignmentID, got.RouteID, got.PersonID, got.CheckSeq)
	}
	if got.Source != want.Source || got.GPCode != want.GPCode || got.GPName != want.GPName ||
		got.GPList != want.GPList {
		t.Errorf("%s: GP fields changed", what)
	}
	if got.PracticeReg != want.PracticeReg || got.PracticeName != want.PracticeName {
		t.Errorf("%s: practice fields changed", what)
	}
	if got.PlatformCode != want.PlatformCode || got.PlatformName != want.PlatformName ||
		got.PlatformHost != want.PlatformHost {
		t.Errorf("%s: platform fields changed", what)
	}
	if got.ValidFrom != want.ValidFrom || got.LastCheckedAt != want.LastCheckedAt ||
		got.FirstSeen != want.FirstSeen || got.LastSeen != want.LastSeen {
		t.Errorf("%s: care times changed", what)
	}
	if (got.ValidTo == nil) != (want.ValidTo == nil) ||
		(got.ValidTo != nil && *got.ValidTo != *want.ValidTo) {
		t.Errorf("%s: valid_to changed", what)
	}
	if (got.ChangedAt == nil) != (want.ChangedAt == nil) ||
		(got.ChangedAt != nil && *got.ChangedAt != *want.ChangedAt) {
		t.Errorf("%s: changed_at changed", what)
	}
	if got.StaleHint != want.StaleHint {
		t.Errorf("%s: stale hint is %v, want %v", what, got.StaleHint, want.StaleHint)
	}
}

// runPracticeReport runs one target operation that reports the given practice
// evidence and returns the report error.
func runPracticeReport(t *testing.T, env *careEnv, service string, evidence PracticeEvidence) error {
	t.Helper()
	var reportErr error
	_, _, err := env.c.Run(context.Background(), service, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			reportErr = ReportPractice(op.Client, evidence)
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("the practice operation on %q returned an error: %v", service, err)
	}
	return reportErr
}

// TestPracticeEvidenceCore checks the matched target binding and the store
// crosswalk through a real core: a positive same-namespace observation binds
// the local keys, an explicit former membership of the linked clinic sets only
// the hint flag, and an unmatched target or unmeasured namespace changes
// nothing.
func TestPracticeEvidenceCore(t *testing.T) {
	t.Run("matched target links and former evidence hints", func(t *testing.T) {
		env := newPracticeEnv(t)
		before := careCurrent(t, "seeded route", careHistoryPage(t, env.st, env.ownerPerson))
		if before.StaleHint {
			t.Fatal("the seeded route already has a stale hint")
		}
		member := PracticeEvidence{
			PracticeReg: careTestPracticeReg, GPCode: careTestGP,
			LocalPractice: practiceLocalOne, LocalGP: practiceLocalGP, Membership: "member",
		}
		if err := runPracticeReport(t, env, practiceTargetService, member); err != nil {
			t.Fatalf("the matched target report returned %v, want acceptance", err)
		}
		linked := careCurrent(t, "after positive crosswalk", careHistoryPage(t, env.st, env.ownerPerson))
		expectSameCare(t, "after positive crosswalk", linked, before)

		// Another portal whose claims do not match the route is refused.
		if err := runPracticeReport(t, env, practiceOtherService, member); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatalf("practice report on another target gave %v, want the not-enabled error", err)
		}
		still := careCurrent(t, "after another target", careHistoryPage(t, env.st, env.ownerPerson))
		expectSameCare(t, "after another target", still, before)

		former := PracticeEvidence{
			LocalPractice: practiceLocalOne, LocalGP: practiceLocalGP, Membership: "former",
		}
		if err := runPracticeReport(t, env, practiceTargetService, former); err != nil {
			t.Fatalf("the former membership report returned %v, want acceptance", err)
		}
		after := careCurrent(t, "after former evidence", careHistoryPage(t, env.st, env.ownerPerson))
		want := before
		want.StaleHint = true
		expectSameCare(t, "after former evidence", after, want)
		if page := careHistoryPage(t, env.st, env.ownerPerson); len(page.Previous) != 0 {
			t.Error("former practice evidence created care history")
		}
	})

	t.Run("unmeasured namespace cannot link or hint", func(t *testing.T) {
		env := newPracticeEnv(t)
		before := careCurrent(t, "seeded route", careHistoryPage(t, env.st, env.ownerPerson))
		member := PracticeEvidence{LocalPractice: practiceLocalOne, LocalGP: practiceLocalGP, Membership: "member"}
		if err := runPracticeReport(t, env, practiceTargetService, member); err != nil {
			t.Fatalf("the local-only report returned %v, want acceptance", err)
		}
		still := careCurrent(t, "after local-only report", careHistoryPage(t, env.st, env.ownerPerson))
		expectSameCare(t, "after local-only report", still, before)

		former := PracticeEvidence{LocalPractice: practiceLocalOne, Membership: "former"}
		if err := runPracticeReport(t, env, practiceTargetService, former); err != nil {
			t.Fatalf("the unlinked former report returned %v, want acceptance", err)
		}
		after := careCurrent(t, "after unlinked former", careHistoryPage(t, env.st, env.ownerPerson))
		expectSameCare(t, "after unlinked former", after, before)

		// Positive control: the same local key becomes linkable only once a
		// matching national practice registration is reported.
		measured := PracticeEvidence{
			PracticeReg: careTestPracticeReg, GPCode: careTestGP,
			LocalPractice: practiceLocalOne, Membership: "member",
		}
		if err := runPracticeReport(t, env, practiceTargetService, measured); err != nil {
			t.Fatalf("the measured report returned %v, want acceptance", err)
		}
		if err := runPracticeReport(t, env, practiceTargetService, former); err != nil {
			t.Fatalf("the linked former report returned %v, want acceptance", err)
		}
		linked := careCurrent(t, "after measured link", careHistoryPage(t, env.st, env.ownerPerson))
		if !linked.StaleHint {
			t.Fatal("former evidence of the measured link did not set the hint")
		}
	})

	t.Run("proven different current practice sets only the hint", func(t *testing.T) {
		env := newPracticeEnv(t)
		before := careCurrent(t, "seeded route", careHistoryPage(t, env.st, env.ownerPerson))
		other := PracticeEvidence{
			PracticeReg: "87654321", GPCode: careTestGP,
			LocalPractice: practiceLocalTwo, LocalGP: practiceLocalGP, Membership: "member",
		}
		if err := runPracticeReport(t, env, practiceTargetService, other); err != nil {
			t.Fatalf("the different-practice report returned %v, want acceptance", err)
		}
		after := careCurrent(t, "after different practice", careHistoryPage(t, env.st, env.ownerPerson))
		want := before
		want.StaleHint = true
		expectSameCare(t, "after different practice", after, want)
	})

	t.Run("child route is bound to the verified child", func(t *testing.T) {
		env := newPracticeEnv(t)
		if err := env.st.RecordCare(runService, registryOwnerCode, registryChildCode,
			careRecordFromTestData(careTestData()), env.now); err != nil {
			t.Fatalf("seeding the child care route returned an error: %v", err)
		}
		// The target portal has no child actor cache: the owner operation must
		// not bind the child's route for the owner's own evidence either way.
		before := careCurrent(t, "seeded child route", careHistoryPage(t, env.st, env.childPerson))
		member := PracticeEvidence{
			PracticeReg: careTestPracticeReg, GPCode: careTestGP,
			LocalPractice: practiceLocalOne, LocalGP: practiceLocalGP, Membership: "member",
		}
		if err := runPracticeReport(t, env, practiceTargetService, member); err != nil {
			t.Fatalf("the owner target report returned %v, want acceptance", err)
		}
		former := PracticeEvidence{LocalPractice: practiceLocalOne, Membership: "former"}
		if err := runPracticeReport(t, env, practiceTargetService, former); err != nil {
			t.Fatalf("the owner former report returned %v, want acceptance", err)
		}
		childAfter := careCurrent(t, "child route after owner evidence", careHistoryPage(t, env.st, env.childPerson))
		expectSameCare(t, "child route after owner evidence", childAfter, before)
		ownerAfter := careCurrent(t, "owner route after owner evidence", careHistoryPage(t, env.st, env.ownerPerson))
		if !ownerAfter.StaleHint {
			t.Fatal("the owner evidence did not set the owner's hint")
		}
	})
}

// careRecordFromTestData turns the synthetic care fixture into a store row.
func careRecordFromTestData(data CareData) store.CareRecord {
	return store.CareRecord{
		GPCode:       data.GPCode,
		GPName:       data.GPName,
		GPList:       data.GPList,
		PracticeReg:  data.PracticeReg,
		PracticeName: data.PracticeName,
		PlatformCode: data.PlatformCode,
		PlatformName: data.PlatformName,
		PlatformHost: data.PlatformHost,
	}
}

// TestUnknownProviderNoHint checks that practice evidence is refused for a
// portal that is not the matched target, for a stale generation or subject,
// for an unsettled subject, for a closed client and for malformed evidence,
// and that nothing sets a hint in those cases.
func TestUnknownProviderNoHint(t *testing.T) {
	member := PracticeEvidence{
		PracticeReg: careTestPracticeReg, GPCode: careTestGP,
		LocalPractice: practiceLocalOne, LocalGP: practiceLocalGP, Membership: "member",
	}

	t.Run("another target portal", func(t *testing.T) {
		env := newPracticeEnv(t)
		before := careCurrent(t, "seeded route", careHistoryPage(t, env.st, env.ownerPerson))
		err := runPracticeReport(t, env, practiceOtherService, member)
		if err == nil || err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatalf("practice report on an unmatched target gave %v, want the not-enabled error", err)
		}
		after := careCurrent(t, "after unmatched report", careHistoryPage(t, env.st, env.ownerPerson))
		expectSameCare(t, "after unmatched report", after, before)
	})

	t.Run("stale generation", func(t *testing.T) {
		env := newPracticeEnv(t)
		ready := make(chan struct{})
		proceed := make(chan struct{})
		done := make(chan struct{})
		var reportErr error
		go func() {
			defer close(done)
			_, _, _ = env.c.Run(context.Background(), practiceTargetService, "", RunHooks{},
				func(ctx context.Context, op *Op) (any, error) {
					close(ready)
					<-proceed
					reportErr = ReportPractice(op.Client, member)
					return "ok", nil
				})
		}()
		select {
		case <-ready:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the practice callback did not start within the real-time wait limit")
		}
		if err := env.c.Disable(practiceTargetService, "admin"); err != nil {
			close(proceed)
			t.Fatalf("disabling the target returned an error: %v", err)
		}
		close(proceed)
		select {
		case <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the practice callback did not finish within the real-time wait limit")
		}
		if reportErr == nil || reportErr.Error() != "not_connected: session changed" {
			t.Fatalf("practice report on a stale generation gave %v, want the session-changed error", reportErr)
		}
		page := careHistoryPage(t, env.st, env.ownerPerson)
		if current := careCurrent(t, "after stale report", page); current.StaleHint {
			t.Fatal("a stale practice report set a hint")
		}
	})

	t.Run("unsettled subject", func(t *testing.T) {
		env := newPracticeEnv(t)
		s := env.c.svcs[practiceTargetService]
		if s == nil {
			t.Fatal("the core holds no state for the target service")
		}
		s.mu.Lock()
		if s.sess == nil {
			s.mu.Unlock()
			t.Fatal("the target service has no live session")
		}
		s.sess.unsettledSince = env.p.Clock.Now()
		s.mu.Unlock()
		err := runPracticeReport(t, env, practiceTargetService, member)
		if err == nil || err.Error() != "upstream_failure: identity is not settled" {
			t.Fatalf("practice report with an unsettled subject gave %v, want the not-settled error", err)
		}
		if current := careCurrent(t, "after unsettled report", careHistoryPage(t, env.st, env.ownerPerson)); current.StaleHint {
			t.Fatal("an unsettled practice report set a hint")
		}
	})

	t.Run("closed client", func(t *testing.T) {
		env := newPracticeEnv(t)
		var captured Client
		_, _, err := env.c.Run(context.Background(), practiceTargetService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				captured = op.Client
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the target operation returned an error: %v", err)
		}
		got := ReportPractice(captured, member)
		if got == nil || got.Error() != "bad_request: operation is over" {
			t.Fatalf("practice report on a closed client gave %v, want the operation-over error", got)
		}
		if current := careCurrent(t, "after closed report", careHistoryPage(t, env.st, env.ownerPerson)); current.StaleHint {
			t.Fatal("a closed-client practice report set a hint")
		}
	})

	t.Run("invalid evidence", func(t *testing.T) {
		cases := []struct {
			name    string
			ev      PracticeEvidence
			wantErr string
		}{
			{
				name:    "bad membership",
				ev:      PracticeEvidence{LocalPractice: practiceLocalOne, Membership: "left"},
				wantErr: "bad_request: practice report has an invalid membership",
			},
			{
				name:    "bad practice registration",
				ev:      PracticeEvidence{PracticeReg: "1234", LocalPractice: practiceLocalOne, Membership: "member"},
				wantErr: "bad_request: practice report has an invalid practice registration",
			},
			{
				name:    "member without local practice",
				ev:      PracticeEvidence{PracticeReg: careTestPracticeReg, Membership: "member"},
				wantErr: "bad_request: practice report has no local practice",
			},
			{
				name:    "former without local practice",
				ev:      PracticeEvidence{PracticeReg: careTestPracticeReg, Membership: "former"},
				wantErr: "bad_request: practice report has no local practice",
			},
			{
				name:    "control in local practice",
				ev:      PracticeEvidence{LocalPractice: "L1\n2", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid local practice",
			},
			{
				name:    "control in GP code",
				ev:      PracticeEvidence{GPCode: "G1\n2", LocalPractice: practiceLocalOne, Membership: "member"},
				wantErr: "bad_request: practice report has an invalid GP code",
			},
			{
				name:    "control in local GP",
				ev:      PracticeEvidence{LocalPractice: practiceLocalOne, LocalGP: "LG\n1", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid local GP",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newPracticeEnv(t)
				got := runPracticeReport(t, env, practiceTargetService, tc.ev)
				if got == nil || got.Error() != tc.wantErr {
					t.Fatalf("malformed practice evidence gave %v, want %q", got, tc.wantErr)
				}
				if current := careCurrent(t, "after malformed report", careHistoryPage(t, env.st, env.ownerPerson)); current.StaleHint {
					t.Fatal("malformed practice evidence set a hint")
				}
			})
		}
	})
}

// refusalWorkerPlugin is the synthetic care source of the practitioner
// refusal tests, enrolled under the Health service name the refusal table
// belongs to.
type refusalWorkerPlugin struct {
	*careWorkerPlugin
}

func (s *refusalWorkerPlugin) Name() string { return "health" }

// refusalWorkerEnv is a connected care-source core whose service is enrolled
// as health, with the owner and one child and a store file the test can read
// after closing it.
type refusalWorkerEnv struct {
	c           *Core
	p           *fakeportal.Portal
	st          *store.Store
	dir         string
	def         *refusalWorkerPlugin
	s           *svc
	now         time.Time
	ownerPerson int64
	childPerson int64
	gen         uint64
}

func newRefusalWorkerEnv(t *testing.T) *refusalWorkerEnv {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	p.SetTTL(48 * time.Hour)

	dir := filepath.Join(t.TempDir(), "state")
	st := storetest.Open(t, dir)
	t.Cleanup(func() { st.Close() })

	def := &refusalWorkerPlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
	opts := testCoreOptions(st, p, def)
	if policies := testLoginPoliciesFor(def); policies != nil {
		opts.Policies = policies
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	if err := c.Enable("health", "admin"); err != nil {
		t.Fatalf("enabling the refusal test service returned an error")
	}
	adoptCareSession(t, c, p, "health", true)

	now := p.Clock.Now()
	rows := []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
		{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now.Unix()},
	}
	if err := st.ReplaceActors("health", registryOwnerCode, rows); err != nil {
		t.Fatalf("seeding the refusal actor cache returned an error")
	}
	ownerPerson, err := st.LoginPerson("health", registryOwnerCode)
	if err != nil {
		t.Fatalf("resolving the owner person reference returned an error")
	}
	child, err := st.KnownIdentity(registryChildCode)
	if err != nil {
		t.Fatalf("resolving the child person reference returned an error")
	}
	s := c.svcs["health"]
	if s == nil {
		t.Fatalf("the core holds no state for the refusal test service")
	}
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	p.ResetRequests()
	return &refusalWorkerEnv{
		c: c, p: p, st: st, dir: dir, def: def, s: s,
		now: now, ownerPerson: ownerPerson, childPerson: child.PersonID, gen: gen,
	}
}

// refusalRecord is one stored row of the refusal table without identity text.
type refusalRecord struct {
	Owner, Person, At int64
}

// refusalRowsForTest closes the core and store and reads every stored
// practitioner refusal row directly from the database file.
func refusalRowsForTest(t *testing.T, c *Core, st *store.Store, dir string) []refusalRecord {
	t.Helper()
	c.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the store file returned an error")
	}
	defer db.Close()
	rows, err := db.Query(`SELECT owner_id, person_id, refused_at FROM practitioner_refusals
		ORDER BY owner_id, person_id`)
	if err != nil {
		t.Fatalf("reading practitioner refusals failed")
	}
	defer rows.Close()
	var out []refusalRecord
	for rows.Next() {
		var r refusalRecord
		if err := rows.Scan(&r.Owner, &r.Person, &r.At); err != nil {
			t.Fatalf("scanning a practitioner refusal failed")
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading practitioner refusals failed")
	}
	return out
}

// TestNoFallbackOnExpiry checks that no practitioner refusal is recorded when
// the background check cannot reach a confirmed live denial, when the session
// is dead or its check fails, when the switch fails, when the data is
// malformed, and when a callback races a disable, shutdown or closed client.
func TestNoFallbackOnExpiry(t *testing.T) {
	t.Run("callback race after disable", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		ready := make(chan struct{})
		proceed := make(chan struct{})
		done := make(chan struct{})
		var reportErr error
		go func() {
			defer close(done)
			_, _, _ = env.c.Run(context.Background(), "health", "", RunHooks{},
				func(ctx context.Context, op *Op) (any, error) {
					close(ready)
					<-proceed
					reportErr = ReportPractitionerRefusal(op.Client)
					return "ok", nil
				})
		}()
		waitCareSignal(t, ready, "the refusal callback start")
		if err := env.c.Disable("health", "admin"); err != nil {
			close(proceed)
			t.Fatalf("Disable returned an error")
		}
		close(proceed)
		waitCareSignal(t, done, "the refusal callback finish")
		wantCareError(t, reportErr, "not_connected: session changed", CodeNotConnected)
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("a late refusal stored %d row(s), want 0", len(rows))
		}
	})

	t.Run("closed client", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		var captured Client
		_, _, err := env.c.Run(context.Background(), "health", "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				captured = op.Client
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the operation returned code %q, want none", CodeOf(err))
		}
		got := ReportPractitionerRefusal(captured)
		wantCareError(t, got, "bad_request: operation is over", CodeBadRequest)
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("a closed-client refusal stored %d row(s), want 0", len(rows))
		}
	})

	t.Run("unsettled subject", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		env.s.mu.Lock()
		if env.s.sess == nil {
			env.s.mu.Unlock()
			t.Fatal("the refusal test service has no live session")
		}
		env.s.sess.unsettledSince = env.now
		env.s.mu.Unlock()
		var got error
		_, _, _ = env.c.Run(context.Background(), "health", "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				got = ReportPractitionerRefusal(op.Client)
				return "ok", nil
			})
		wantCareError(t, got, "upstream_failure: identity is not settled", CodeUpstream)
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("an unsettled refusal stored %d row(s), want 0", len(rows))
		}
	})

	t.Run("worker switch failure", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		env.p.FailNext("PUT", "/api/auth/current-user", http.StatusNotFound, "")
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
		wantCareError(t, err, "actor_refused: the portal does not allow acting as this identity", CodeActorRefused)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := countCarePath(env.p.Requests(), "/api/settings/practitioner"); got != 0 {
			t.Fatalf("a practitioner GET was sent after a failed switch, want 0")
		}
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("a failed switch stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("worker dead session", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		env.p.FailNext("GET", "/api/settings/practitioner", http.StatusForbidden, "")
		env.p.FailNext("GET", "/sso/token-info", http.StatusUnauthorized, "")
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			resp, err := op.Client.Do(ctx, Request{
				Endpoint: "practitioner",
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if err != nil {
				return CareData{}, err
			}
			if resp.Status == http.StatusForbidden {
				return CareData{}, ErrMaybeExpired
			}
			return careTestData(), nil
		})
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "not_connected: session expired", CodeNotConnected)
		if stateOf(env.s) != StateNotConnected {
			t.Error("a dead session stayed connected")
		}
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("a dead session stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("worker failed check", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		env.p.FailNext("GET", "/api/settings/practitioner", http.StatusForbidden, "")
		env.p.FailNext("GET", "/sso/token-info", http.StatusInternalServerError, "")
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			resp, err := op.Client.Do(ctx, Request{
				Endpoint: "practitioner",
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if err != nil {
				return CareData{}, err
			}
			if resp.Status == http.StatusForbidden {
				return CareData{}, ErrMaybeExpired
			}
			return careTestData(), nil
		})
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "upstream_failure: could not check the session", CodeUpstream)
		if stateOf(env.s) != StateConnected {
			t.Error("a failed check ended a live session")
		}
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("a failed session check stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("worker malformed data", func(t *testing.T) {
		env := newRefusalWorkerEnv(t)
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			return CareData{}, nil
		})
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		if err == nil {
			t.Fatal("a malformed care answer was accepted")
		}
		if rows := refusalRowsForTest(t, env.c, env.st, env.dir); len(rows) != 0 {
			t.Fatalf("malformed data stored %d refusal row(s), want 0", len(rows))
		}
	})
}
