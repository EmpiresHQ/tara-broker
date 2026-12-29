package tara

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic extra people of the care scheduler tests. None of these codes
// is a real personal code, and no failure message prints one.
const (
	scheduleChild1Code = "51203011235"
	scheduleChild2Code = "51203011236"
	scheduleExtraCode  = "51203011237"
)

// careSchedulePlugin is the synthetic care source of the scheduler tests: the
// care worker plugin with a settable actor-list hook, so that a test can make
// discovery fail or report an actor the fake portal does not list.
type careSchedulePlugin struct {
	*careWorkerPlugin
	mu       sync.Mutex
	listHook func(context.Context, Client) ([]Actor, error)
}

func (s *careSchedulePlugin) ListActors(ctx context.Context, c Client) ([]Actor, error) {
	s.mu.Lock()
	hook := s.listHook
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, c)
	}
	return s.testService.ListActors(ctx, c)
}

func (s *careSchedulePlugin) setListHook(fn func(context.Context, Client) ([]Actor, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listHook = fn
}

// careSubjectCapture records the verified subject of every care read without
// ever printing an identity.
type careSubjectCapture struct {
	mu  sync.Mutex
	ids []string
}

func (c *careSubjectCapture) record(id string) {
	c.mu.Lock()
	c.ids = append(c.ids, id)
	c.mu.Unlock()
}

func (c *careSubjectCapture) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ids...)
}

func (c *careSubjectCapture) reset() {
	c.mu.Lock()
	c.ids = nil
	c.mu.Unlock()
}

// wantEachCareOnce asserts that got holds exactly the wanted subjects, each
// once, without echoing any identity in a failure message.
func wantEachCareOnce(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s covered %d read(s), want %d", what, len(got), len(want))
	}
	counts := make(map[string]int, len(got))
	for _, id := range got {
		counts[id]++
	}
	for _, id := range want {
		if counts[id] != 1 {
			t.Fatalf("%s did not cover every expected person exactly once", what)
		}
	}
	if len(counts) != len(want) {
		t.Fatalf("%s covered %d distinct people, want %d", what, len(counts), len(want))
	}
}

// careGETCount counts the practitioner GETs the fake portal received.
func careGETCount(p *fakeportal.Portal) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/api/settings/practitioner" {
			n++
		}
	}
	return n
}

// careGETSubjects returns the verified subject header of every practitioner
// GET the fake portal received.
func careGETSubjects(p *fakeportal.Portal) []string {
	var ids []string
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/api/settings/practitioner" {
			ids = append(ids, rec.Header.Get("x-upp-personal-code"))
		}
	}
	return ids
}

// waitCareAudits waits until exactly want background care audit rows exist.
func waitCareAudits(t *testing.T, st *store.Store, want int) {
	t.Helper()
	fakeportal.Eventually(t, func() bool { return len(careAuditRows(t, st)) >= want })
	if got := len(careAuditRows(t, st)); got != want {
		t.Fatalf("the care passes wrote %d audit rows, want %d", got, want)
	}
}

// knownSchedulePersonID returns the registry reference of one seeded person.
func knownSchedulePersonID(t *testing.T, st *store.Store, code string) int64 {
	t.Helper()
	id, err := st.KnownIdentity(code)
	if err != nil {
		t.Fatalf("the registry holds no reference for an expected person")
	}
	return id.PersonID
}

// startCareSchedulerFor starts a core on an existing store with the given
// synthetic service, closing it when the test ends.
func startCareSchedulerFor(t *testing.T, st *store.Store, p *fakeportal.Portal, def Service) *Core {
	t.Helper()
	opts := testCoreOptions(st, p, def)
	if policies := testLoginPoliciesFor(def); policies != nil {
		// The care scheduler synthetic sessions outlive the 12 h GovSSO cap;
		// this fixture uses the same bindings without a lifetime cap.
		for name, policy := range policies {
			for i := range policy.Login.Bindings {
				policy.Login.Bindings[i].MaxAge = 0
			}
			policies[name] = policy
		}
		opts.Policies = policies
	}
	c, err := New(opts)
	if err != nil || c == nil {
		t.Fatalf("New returned an error or no core")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	return c
}

// newCareScheduler builds and enables a core with the given synthetic service
// on a fresh store and returns it.
func newCareScheduler(t *testing.T, p *fakeportal.Portal, def Service) (*Core, *store.Store) {
	t.Helper()
	st := testStore(t)
	c := startCareSchedulerFor(t, st, p, def)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the care test service returned an error")
	}
	return c, st
}

// addScheduleFamily adds the principal and the three synthetic children the
// family scenarios use to the fake portal.
func addScheduleFamily(p *fakeportal.Portal) {
	p.AddPerson(registryOwnerCode, registryOwnerName)
	for _, child := range []struct{ code, name string }{
		{registryChildCode, registryChildName},
		{scheduleChild1Code, "Child Two"},
		{scheduleChild2Code, "Child Three"},
	} {
		p.AddPerson(child.code, child.name)
		p.AddChild(registryOwnerCode, child.code)
	}
}

// TestConnectCarePass checks that a real transition to connected arms one
// background pass after discovery: the principal and three eligible children
// are each checked once, an actor the portal already refused is excluded, a
// failed discovery checks only the proven principal, and an ordinary service
// schedules nothing.
func TestConnectCarePass(t *testing.T) {
	t.Run("principal and three children once each", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		addScheduleFamily(p)
		p.AddPerson(scheduleExtraCode, "Extra Person")

		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		def.setListHook(func(ctx context.Context, c Client) ([]Actor, error) {
			list, err := def.testService.ListActors(ctx, c)
			if err != nil {
				return nil, err
			}
			return append(list, Actor{
				ID: scheduleExtraCode, Name: "Extra Person", Kind: "person", Relation: "CHILD1",
			}), nil
		})

		c, st := newCareScheduler(t, p, def)
		now := p.Clock.Now().Unix()
		rows := []store.ActorRow{
			{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
			{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now},
			{ID: scheduleChild1Code, Name: "Child Two", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now},
			{ID: scheduleChild2Code, Name: "Child Three", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now},
			{ID: scheduleExtraCode, Name: "Extra Person", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: now},
		}
		if err := st.ReplaceActors(runService, registryOwnerCode, rows); err != nil {
			t.Fatalf("seeding the care actor cache returned an error")
		}

		capture := &careSubjectCapture{}
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			return careWorkerGET(ctx, op, careTestData())
		})

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 4)

		expectedCodes := []string{registryOwnerCode, registryChildCode, scheduleChild1Code, scheduleChild2Code}
		wantEachCareOnce(t, "the connect care pass", capture.snapshot(), expectedCodes)
		wantEachCareOnce(t, "the connect practitioner GETs", careGETSubjects(p), expectedCodes)
		if got := careGETCount(p); got != 4 {
			t.Fatalf("the connect pass made %d practitioner GETs, want 4", got)
		}

		at := p.Clock.Now().Unix()
		for _, code := range expectedCodes {
			person := knownSchedulePersonID(t, st, code)
			page := careHistoryPage(t, st, person)
			wantCareData(t, page, at, person, careTestData())
		}
		extraPerson := knownSchedulePersonID(t, st, scheduleExtraCode)
		wantNoCare(t, st, extraPerson)
		if got := careSwitchable(t, st, scheduleExtraCode); got != SwitchNo {
			t.Fatalf("the refused actor's switch state is %q, want %q", got, SwitchNo)
		}

		fakeportal.Never(t, func() bool {
			return def.readCount() != 4 || len(careAuditRows(t, st)) != 4 || careGETCount(p) != 4
		})
	})

	t.Run("discovery failure checks only the principal", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)

		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		def.setListHook(func(context.Context, Client) ([]Actor, error) {
			return nil, Errf(CodeUpstream, "discovery failed")
		})

		c, st := newCareScheduler(t, p, def)
		now := p.Clock.Now().Unix()
		rows := []store.ActorRow{
			{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
			{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now},
		}
		if err := st.ReplaceActors(runService, registryOwnerCode, rows); err != nil {
			t.Fatalf("seeding the care actor cache returned an error")
		}

		capture := &careSubjectCapture{}
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			return careWorkerGET(ctx, op, careTestData())
		})

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 1)

		wantEachCareOnce(t, "the failed-discovery care pass", capture.snapshot(), []string{registryOwnerCode})
		wantEachCareOnce(t, "the failed-discovery practitioner GETs", careGETSubjects(p), []string{registryOwnerCode})
		fakeportal.Never(t, func() bool {
			return def.readCount() != 1 || len(careAuditRows(t, st)) != 1 || careGETCount(p) != 1
		})

		ownerPerson := knownSchedulePersonID(t, st, registryOwnerCode)
		wantCareData(t, careHistoryPage(t, st, ownerPerson), p.Clock.Now().Unix(), ownerPerson, careTestData())
		childPerson := knownSchedulePersonID(t, st, registryChildCode)
		wantNoCare(t, st, childPerson)
	})

	t.Run("ordinary service schedules nothing", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		c, st := newCareScheduler(t, p, newTestService(p))

		completeLogin(t, c, p, registryOwnerCode)
		fakeportal.Eventually(t, func() bool {
			actors, err := c.Actors(runService)
			return err == nil && len(actors) == 1
		})

		s := testSvc(t, c)
		s.mu.Lock()
		due := s.careDue
		s.mu.Unlock()
		if !due.IsZero() {
			t.Fatal("an ordinary service was given a care schedule")
		}
		p.ResetRequests()
		p.Clock.Advance(30 * time.Hour)
		fakeportal.Never(t, func() bool { return len(p.Requests()) != 0 })
		if rows := careAuditRows(t, st); len(rows) != 0 {
			t.Fatalf("an ordinary service wrote %d care audit rows, want none", len(rows))
		}
	})

	t.Run("foreground work runs between care actors", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			data, err := careWorkerGET(ctx, op, careTestData())
			if err != nil {
				return CareData{}, err
			}
			blocked := false
			once.Do(func() {
				blocked = true
				close(started)
			})
			if blocked {
				select {
				case <-release:
				case <-ctx.Done():
					return CareData{}, ctx.Err()
				}
			}
			return data, nil
		})
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareSignal(t, started, "the first care read start")

		readsInJob := -1
		jobDone := make(chan error, 1)
		go func() {
			_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
				func(context.Context, *Op) (any, error) {
					readsInJob = def.readCount()
					return "ok", nil
				})
			jobDone <- err
		}()
		s := testSvc(t, c)
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.pending) == 1
		})
		close(release)
		select {
		case err := <-jobDone:
			if err != nil {
				t.Fatalf("the foreground operation returned code %q", CodeOf(err))
			}
		case <-time.After(careWaitTimeout):
			t.Fatal("the foreground operation did not finish in time")
		}
		waitCareAudits(t, st, 2)
		if readsInJob != 1 {
			t.Fatalf("the foreground operation ran after %d care read(s), want 1", readsInJob)
		}
		if got := def.readCount(); got != 2 {
			t.Fatalf("the connect pass read the care source %d time(s), want 2", got)
		}
	})

	t.Run("foreground delay under a day keeps the active pass", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

		capture := &careSubjectCapture{}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			data, err := careWorkerGET(ctx, op, careTestData())
			if err != nil {
				return CareData{}, err
			}
			first := false
			once.Do(func() {
				first = true
				close(started)
			})
			if first {
				select {
				case <-release:
				case <-ctx.Done():
					return CareData{}, ctx.Err()
				}
			}
			return data, nil
		})
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareSignal(t, started, "the first care read start")
		s := testSvc(t, c)
		tokenBefore := countCarePath(p.Requests(), "/sso/token-info")

		jobDone := make(chan error, 1)
		go func() {
			_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
				func(context.Context, *Op) (any, error) {
					p.Clock.Advance(time.Minute)
					p.Clock.Advance(time.Minute)
					p.Clock.Advance(time.Minute)
					return "ok", nil
				})
			jobDone <- err
		}()
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.pending) == 1
		})
		close(release)
		select {
		case err := <-jobDone:
			if err != nil {
				t.Fatalf("the foreground operation returned code %q", CodeOf(err))
			}
		case <-time.After(careWaitTimeout):
			t.Fatal("the foreground operation did not finish in time")
		}
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return !s.careActive && len(careAuditRows(t, st)) >= 2
		})
		fakeportal.Never(t, func() bool {
			return len(careAuditRows(t, st)) != 2 || careGETCount(p) != 2
		})
		wantEachCareOnce(t, "the foreground-delayed pass", capture.snapshot(),
			[]string{registryOwnerCode, registryChildCode})
		if got := countCarePath(p.Requests(), "/sso/token-info"); got != tokenBefore {
			t.Fatalf("a foreground delay under a day made %d extra session checks, want none", got-tokenBefore)
		}
	})

	t.Run("refresh does not start another pass", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)
		p.ResetRequests()

		s := testSvc(t, c)
		now := p.Clock.Now()
		s.mu.Lock()
		if s.sess == nil {
			s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		s.sess.expiresAt = now.Add(RefreshMargin + 10*time.Minute)
		s.sess.nextRefreshAt = now.Add(time.Minute)
		s.mu.Unlock()
		s.signal()

		// The worker must have armed its timer before the clock moves, or the
		// timer starts from the later time and the refresh never comes.
		fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(now.Add(time.Minute)) })
		p.Clock.Advance(2 * time.Minute)
		fakeportal.Eventually(t, func() bool {
			for _, rec := range p.Requests() {
				if rec.Path == "/sso/refresh" {
					return true
				}
			}
			return false
		})
		fakeportal.Never(t, func() bool {
			return careGETCount(p) != 0 || len(careAuditRows(t, st)) != 2
		})
		if got := stateOf(s); got != StateConnected {
			t.Fatalf("the refreshed service is in state %q, want %q", got, StateConnected)
		}
	})

	t.Run("newly discovered actor joins the next pass once", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		capture := &careSubjectCapture{}
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			return careWorkerGET(ctx, op, careTestData())
		})
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)
		capture.reset()

		p.AddPerson(scheduleChild1Code, "Child Two")
		p.AddChild(registryOwnerCode, scheduleChild1Code)
		if err := c.Rediscover(context.Background(), runService); err != nil {
			t.Fatalf("Rediscover returned code %q", CodeOf(err))
		}
		fakeportal.Never(t, func() bool {
			return def.readCount() != 2 || len(careAuditRows(t, st)) != 2
		})

		p.Clock.Advance(24 * time.Hour)
		waitCareAudits(t, st, 5)
		wantEachCareOnce(t, "the daily pass", capture.snapshot(),
			[]string{registryOwnerCode, registryChildCode, scheduleChild1Code})
		fakeportal.Never(t, func() bool {
			return def.readCount() != 5 || len(careAuditRows(t, st)) != 5
		})
	})
}

// TestDailyJumpDoesNotCatchUp checks that a clock jump over several days
// coalesces recovery and the due care work into one pass, and that the next
// pass is anchored one day after the pass that actually ran.
func TestDailyJumpDoesNotCatchUp(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(10 * 24 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)

	def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
	c, st := newCareScheduler(t, p, def)

	completeLogin(t, c, p, registryOwnerCode)
	waitCareAudits(t, st, 2)
	if got := careGETCount(p); got != 2 {
		t.Fatalf("the connect pass made %d practitioner GETs, want 2", got)
	}
	ownerPerson := knownSchedulePersonID(t, st, registryOwnerCode)
	childPerson := knownSchedulePersonID(t, st, registryChildCode)

	// Jump several days in one step: the daily due time passed long ago.
	p.Clock.Advance(4*24*time.Hour + 3*time.Hour)
	jumpNow := p.Clock.Now()
	waitCareAudits(t, st, 4)
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 4 || careGETCount(p) != 4
	})

	for _, person := range []int64{ownerPerson, childPerson} {
		record := careCurrent(t, "after the jump", careHistoryPage(t, st, person))
		if record.LastCheckedAt != jumpNow.Unix() {
			t.Fatalf("the post-jump check time is %d, want the jump time %d", record.LastCheckedAt, jumpNow.Unix())
		}
	}
	if got := len(careAuditRows(t, st)); got != 4 {
		t.Fatalf("the jump produced %d care audit rows, want 4 after one coalesced pass", got)
	}

	// The next background pass is anchored one day after the prior pass.
	p.Clock.Advance(23*time.Hour + 59*time.Minute + 55*time.Second)
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 4 || careGETCount(p) != 4
	})
	due := jumpNow.Add(24 * time.Hour)
	p.Clock.AdvanceUntil(t, time.Second, func() bool {
		return len(careAuditRows(t, st)) >= 6
	})
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 6 || careGETCount(p) != 6
	})
	after := careCurrent(t, "after the anchored day", careHistoryPage(t, st, ownerPerson))
	if after.LastCheckedAt < due.Unix() || after.LastCheckedAt > p.Clock.Now().Unix() {
		t.Fatal("the next-day check time is not anchored one day after the prior pass")
	}
}

// TestCareOfflineNoTraffic checks that expiry, disable, shutdown and restart
// never leave a care timer running: an expired, disabled, closed or disabled
// restarted service makes no care traffic and writes no care audit rows, while
// a recovered session gets exactly one new pass.
func TestCareOfflineNoTraffic(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(2 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)

		s := testSvc(t, c)
		s.mu.Lock()
		if s.sess == nil {
			s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		expiry := p.Clock.Now().Add(10 * time.Minute)
		s.sess.expiresAt = expiry
		s.sess.nextRefreshAt = p.Clock.Now().Add(72 * time.Hour)
		s.mu.Unlock()
		s.signal()
		p.ResetRequests()

		fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(expiry) })
		p.Clock.Advance(10*time.Minute + time.Second)
		fakeportal.Eventually(t, func() bool { return stateOf(s) == StateNotConnected })
		if got := len(p.Requests()); got != 0 {
			t.Fatalf("the expiry sent %d request(s), want none", got)
		}
		p.Clock.Advance(30 * time.Hour)
		fakeportal.Never(t, func() bool {
			return len(p.Requests()) != 0 || len(careAuditRows(t, st)) != 2
		})
	})

	t.Run("disabled", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)
		if err := c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable returned an error")
		}
		p.ResetRequests()
		if got := stateOf(testSvc(t, c)); got != StateDisabled {
			t.Fatalf("the disabled service is in state %q, want %q", got, StateDisabled)
		}
		p.Clock.Advance(30 * time.Hour)
		fakeportal.Never(t, func() bool {
			return len(p.Requests()) != 0 || len(careAuditRows(t, st)) != 2
		})
	})

	t.Run("shutdown", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)

		started := make(chan struct{})
		var once sync.Once
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			if _, err := careWorkerGET(ctx, op, careTestData()); err != nil {
				return CareData{}, err
			}
			once.Do(func() { close(started) })
			<-ctx.Done()
			return CareData{}, ctx.Err()
		})
		c.shutdownGrace = 20 * time.Millisecond

		p.Clock.Advance(24 * time.Hour)
		waitCareSignal(t, started, "the daily care read start")
		c.Close()

		if got := def.readCount(); got != 3 {
			t.Fatalf("after shutdown the care source was read %d time(s), want 3", got)
		}
		if got := len(careAuditRows(t, st)); got != 2 {
			t.Fatalf("the cancelled care pass wrote %d care audit rows, want 2", got)
		}
		p.ResetRequests()
		p.Clock.Advance(48 * time.Hour)
		fakeportal.Never(t, func() bool {
			return len(p.Requests()) != 0 || len(careAuditRows(t, st)) != 2
		})
	})

	t.Run("restart", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		capture := &careSubjectCapture{}
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			return careWorkerGET(ctx, op, careTestData())
		})
		expected := []string{registryOwnerCode, registryChildCode}

		c, st := newCareScheduler(t, p, def)
		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)
		wantEachCareOnce(t, "the connect care pass", capture.snapshot(), expected)
		c.Close()

		capture.reset()
		p.ResetRequests()
		restarted := startCareSchedulerFor(t, st, p, def)
		waitCareAudits(t, st, 4)
		fakeportal.Never(t, func() bool {
			return len(careAuditRows(t, st)) != 4 || careGETCount(p) != 2
		})
		wantEachCareOnce(t, "the recovered care pass", capture.snapshot(), expected)
		wantEachCareOnce(t, "the recovered practitioner GETs", careGETSubjects(p), expected)
		ownerPerson := knownSchedulePersonID(t, st, registryOwnerCode)
		record := careCurrent(t, "after restart", careHistoryPage(t, st, ownerPerson))
		if record.CheckSeq != 2 {
			t.Fatalf("the recovered pass left check sequence %d, want 2", record.CheckSeq)
		}
		restarted.Close()

		if err := st.SetServiceEnabled(runService, false, nil); err != nil {
			t.Fatalf("disabling the stored service returned an error")
		}
		p.ResetRequests()
		third := startCareSchedulerFor(t, st, p, def)
		if got := stateOf(testSvc(t, third)); got != StateDisabled {
			t.Fatalf("the disabled restart is in state %q, want %q", got, StateDisabled)
		}
		p.Clock.Advance(30 * time.Hour)
		fakeportal.Never(t, func() bool {
			return len(p.Requests()) != 0 || len(careAuditRows(t, st)) != 4
		})
	})
}

// TestCareDoesNotKeepAlive checks that the daily care pass never extends the
// session's original expiry, never refreshes it and never starts a login, and
// that an expired session gets no care traffic or login at all.
func TestCareDoesNotKeepAlive(t *testing.T) {
	t.Run("daily pass keeps the original expiry", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(72 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)

		statusBefore, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		rowBefore, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error")
		}
		p.ResetRequests()

		p.Clock.Advance(24 * time.Hour)
		waitCareAudits(t, st, 4)
		if got := careGETCount(p); got != 2 {
			t.Fatalf("the daily pass made %d practitioner GET(s), want 2", got)
		}

		statusAfter, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if !statusAfter.ExpiresAt.Equal(statusBefore.ExpiresAt) {
			t.Fatal("the daily care pass changed the session's original expiry")
		}
		rowAfter, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error")
		}
		if rowAfter.ExpiresAt != rowBefore.ExpiresAt || rowAfter.RefreshedAt != rowBefore.RefreshedAt {
			t.Fatal("the daily care pass changed the stored expiry or refresh time")
		}
		for _, rec := range p.Requests() {
			if rec.Path == "/sso/refresh" || rec.Path == "/sso/login" || strings.HasPrefix(rec.Path, "/auth/") {
				t.Fatalf("the daily care pass made a session or login request to %s", rec.Path)
			}
		}
	})

	t.Run("expired session gets no care or login", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(12 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareAudits(t, st, 2)

		s := testSvc(t, c)
		s.mu.Lock()
		if s.sess == nil {
			s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		expiry := p.Clock.Now().Add(10 * time.Minute)
		s.sess.expiresAt = expiry
		s.sess.nextRefreshAt = p.Clock.Now().Add(72 * time.Hour)
		s.mu.Unlock()
		s.signal()
		p.ResetRequests()

		fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(expiry) })
		p.Clock.Advance(10*time.Minute + time.Second)
		fakeportal.Eventually(t, func() bool { return stateOf(s) == StateNotConnected })
		p.Clock.Advance(30 * time.Hour)
		fakeportal.Never(t, func() bool {
			return len(p.Requests()) != 0 || len(careAuditRows(t, st)) != 2
		})
	})
}

// TestCareRediscoveryReconcilesActivePass checks that an actor discovery that
// finishes while a background care pass is active reconciles the pending
// roster: a failure restricts the pass to the proven principal, and a success
// adds a newly eligible actor once without repeating those already attempted.
func TestCareRediscoveryReconcilesActivePass(t *testing.T) {
	t.Run("failed rediscovery restricts the pass to the principal", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			data, err := careWorkerGET(ctx, op, careTestData())
			if err != nil {
				return CareData{}, err
			}
			first := false
			once.Do(func() {
				first = true
				close(started)
			})
			if first {
				select {
				case <-release:
				case <-ctx.Done():
					return CareData{}, ctx.Err()
				}
			}
			return data, nil
		})
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareSignal(t, started, "the first care read start")
		def.setListHook(func(context.Context, Client) ([]Actor, error) {
			return nil, Errf(CodeUpstream, "discovery failed")
		})
		errc := make(chan error, 1)
		go func() { errc <- c.Rediscover(context.Background(), runService) }()
		s := testSvc(t, c)
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.needDiscover
		})
		close(release)
		select {
		case err := <-errc:
			if err == nil {
				t.Fatal("the failing Rediscover returned no error")
			}
		case <-time.After(careWaitTimeout):
			t.Fatal("Rediscover did not finish in time")
		}
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return !s.careActive
		})

		if got := def.readCount(); got != 1 {
			t.Fatalf("the failed-discovery pass read the care source %d time(s), want 1", got)
		}
		if got := len(careAuditRows(t, st)); got != 1 {
			t.Fatalf("the failed-discovery pass wrote %d care audit rows, want 1", got)
		}
		if got := careGETCount(p); got != 1 {
			t.Fatalf("the failed-discovery pass made %d practitioner GET(s), want 1", got)
		}
		childPerson := knownSchedulePersonID(t, st, registryChildCode)
		wantNoCare(t, st, childPerson)
	})

	t.Run("successful rediscovery adds a newly eligible actor once", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

		capture := &careSubjectCapture{}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			capture.record(op.Subject.ID)
			data, err := careWorkerGET(ctx, op, careTestData())
			if err != nil {
				return CareData{}, err
			}
			first := false
			once.Do(func() {
				first = true
				close(started)
			})
			if first {
				select {
				case <-release:
				case <-ctx.Done():
					return CareData{}, ctx.Err()
				}
			}
			return data, nil
		})
		c, st := newCareScheduler(t, p, def)

		completeLogin(t, c, p, registryOwnerCode)
		waitCareSignal(t, started, "the first care read start")
		p.AddPerson(scheduleChild1Code, "Child Two")
		p.AddChild(registryOwnerCode, scheduleChild1Code)
		errc := make(chan error, 1)
		go func() { errc <- c.Rediscover(context.Background(), runService) }()
		s := testSvc(t, c)
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.needDiscover
		})
		close(release)
		select {
		case err := <-errc:
			if err != nil {
				t.Fatalf("Rediscover returned code %q", CodeOf(err))
			}
		case <-time.After(careWaitTimeout):
			t.Fatal("Rediscover did not finish in time")
		}
		fakeportal.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return !s.careActive
		})

		wantEachCareOnce(t, "the reconciled active pass", capture.snapshot(),
			[]string{registryOwnerCode, registryChildCode, scheduleChild1Code})
		if got := def.readCount(); got != 3 {
			t.Fatalf("the reconciled pass read the care source %d time(s), want 3", got)
		}
		if got := len(careAuditRows(t, st)); got != 3 {
			t.Fatalf("the reconciled pass wrote %d care audit rows, want 3", got)
		}
		if got := careGETCount(p); got != 3 {
			t.Fatalf("the reconciled pass made %d practitioner GET(s), want 3", got)
		}
	})
}

// TestCareMidPassJumpCoalesces checks that a multi-day clock jump during an
// active pass coalesces recovery and the overdue daily work into one fresh
// pass anchored at the new time, with no duplicate reads for the same actor
// and no immediate catch-up pass.
func TestCareMidPassJumpCoalesces(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(10 * 24 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
		data, err := careWorkerGET(ctx, op, careTestData())
		if err != nil {
			return CareData{}, err
		}
		first := false
		once.Do(func() {
			first = true
			close(started)
		})
		if first {
			select {
			case <-release:
			case <-ctx.Done():
				return CareData{}, ctx.Err()
			}
		}
		return data, nil
	})
	c, st := newCareScheduler(t, p, def)

	completeLogin(t, c, p, registryOwnerCode)
	waitCareSignal(t, started, "the first care read start")
	s := testSvc(t, c)

	p.Clock.Advance(4*24*time.Hour + 3*time.Hour)
	jumpNow := p.Clock.Now()
	close(release)

	fakeportal.Eventually(t, func() bool {
		s.mu.Lock()
		active := s.careActive
		s.mu.Unlock()
		return !active && len(careAuditRows(t, st)) >= 3
	})
	if got := len(careAuditRows(t, st)); got != 3 {
		t.Fatalf("the coalesced pass wrote %d care audit rows, want 3", got)
	}
	if got := careGETCount(p); got != 3 {
		t.Fatalf("the coalesced pass made %d practitioner GET(s), want 3", got)
	}
	subjects := careGETSubjects(p)
	counts := map[string]int{}
	for _, id := range subjects {
		counts[id]++
	}
	if counts[registryChildCode] != 1 {
		t.Fatal("the child was checked more than once after the mid-pass clock jump")
	}
	childPerson := knownSchedulePersonID(t, st, registryChildCode)
	childRec := careCurrent(t, "child after the coalesced pass", careHistoryPage(t, st, childPerson))
	if childRec.LastCheckedAt != jumpNow.Unix() || childRec.CheckSeq != 1 {
		t.Fatal("the coalesced pass did not record the child once at the jump time")
	}

	// The next pass is anchored one day after the coalesced run.
	p.Clock.Advance(23 * time.Hour)
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 3 || careGETCount(p) != 3
	})
	p.Clock.Advance(time.Hour)
	fakeportal.Eventually(t, func() bool { return len(careAuditRows(t, st)) >= 5 })
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 5 || careGETCount(p) != 5
	})
}

// TestCareFinalActorJumpCoalesces checks that a multi-day clock jump during
// the final actor's read routes through the same recovery and coalesced fresh
// pass as an earlier actor's jump, performs a liveness check and anchors the
// next pass to the coalesced run.
func TestCareFinalActorJumpCoalesces(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(10 * 24 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	def := &careSchedulePlugin{careWorkerPlugin: &careWorkerPlugin{testService: newTestService(p)}}

	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
		data, err := careWorkerGET(ctx, op, careTestData())
		if err != nil {
			return CareData{}, err
		}
		mu.Lock()
		calls++
		block := calls == 2
		mu.Unlock()
		if block {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return CareData{}, ctx.Err()
			}
		}
		return data, nil
	})
	c, st := newCareScheduler(t, p, def)

	completeLogin(t, c, p, registryOwnerCode)
	waitCareSignal(t, started, "the final care read start")
	tokenBefore := countCarePath(p.Requests(), "/sso/token-info")

	p.Clock.Advance(4*24*time.Hour + 3*time.Hour)
	jumpNow := p.Clock.Now()
	close(release)

	fakeportal.Eventually(t, func() bool { return len(careAuditRows(t, st)) >= 4 })
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 4 || careGETCount(p) != 4
	})
	if got := countCarePath(p.Requests(), "/sso/token-info"); got <= tokenBefore {
		t.Fatal("the final-actor clock jump made no liveness check")
	}
	subjects := careGETSubjects(p)
	counts := map[string]int{}
	for _, id := range subjects {
		counts[id]++
	}
	if counts[registryOwnerCode] != 2 || counts[registryChildCode] != 2 {
		t.Fatal("the coalesced pass did not check every eligible actor exactly once")
	}

	// The next pass is anchored one day after the coalesced run.
	p.Clock.Advance(23*time.Hour + 59*time.Minute + 55*time.Second)
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 4 || careGETCount(p) != 4
	})
	due := jumpNow.Add(24 * time.Hour)
	p.Clock.AdvanceUntil(t, time.Second, func() bool {
		return len(careAuditRows(t, st)) >= 6
	})
	fakeportal.Never(t, func() bool {
		return len(careAuditRows(t, st)) != 6 || careGETCount(p) != 6
	})
	ownerPerson := knownSchedulePersonID(t, st, registryOwnerCode)
	after := careCurrent(t, "after the final-actor coalesced pass", careHistoryPage(t, st, ownerPerson))
	if after.LastCheckedAt < due.Unix() || after.LastCheckedAt > p.Clock.Now().Unix() {
		t.Fatal("the next-day check time is not anchored one day after the coalesced run")
	}
}
