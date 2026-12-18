package tara

import (
	"errors"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestLegacySingleBinding checks a stored session from before v6, whose
// binding and authentication columns are null, on a portal that declares one
// login binding: recovery infers that single route and uses created_at minus
// LoginTimeout as the conservative authentication anchor, and a later write
// preserves both the column values and the anchor.
func TestLegacySingleBinding(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateConnected })

	s.mu.Lock()
	sess := s.sess
	if sess == nil {
		s.mu.Unlock()
		t.Fatal("the recovered service has no live session")
	}
	binding, authAt, gen := sess.binding, sess.authAt, s.gen
	s.mu.Unlock()

	if binding != "govsso" {
		t.Fatalf("legacy session binding = %q, want the single declared route %q", binding, "govsso")
	}
	wantAnchor := time.Unix(now.Unix(), 0).Add(-LoginTimeout)
	if !authAt.Equal(wantAnchor) {
		t.Fatalf("legacy session authentication anchor = %v, want created_at minus LoginTimeout %v", authAt, wantAnchor)
	}

	// A later write must not move the inferred anchor or rewrite the legacy
	// binding and auth_at columns in the store.
	s.mu.Lock()
	sess.expiresAt = sess.expiresAt.Add(time.Minute)
	s.expiryDirty = true
	s.mu.Unlock()
	if !c.persist(s, sess, gen) {
		t.Fatal("persisting the recovered session reported the state unsaved")
	}
	s.mu.Lock()
	gotBinding, gotAuthAt := sess.binding, sess.authAt
	s.mu.Unlock()
	if gotBinding != "govsso" {
		t.Fatalf("the inferred binding changed to %q after a write", gotBinding)
	}
	if !gotAuthAt.Equal(wantAnchor) {
		t.Fatalf("the conservative anchor moved to %v after a write", gotAuthAt)
	}
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error")
	}
	if row.Binding != "" || row.AuthAt != 0 {
		t.Fatal("a legacy session row's binding or auth_at column was rewritten")
	}
	if row.CreatedAt != now.Unix() {
		t.Fatalf("the stored creation time changed to %d, want %d", row.CreatedAt, now.Unix())
	}
}

// seedBoundSession stores a principal and a live fake-portal session whose
// binding column is the given value; an empty binding stores NULL, as a
// pre-v6 row does.
func seedBoundSession(t *testing.T, st *store.Store, p *fakeportal.Portal, service, binding string) {
	t.Helper()
	p.AddPerson(testPrincipalID, runPrincipalName)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("seeding the enabled flag returned an error")
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
		Service:   service,
		UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    p.NewSession(testPrincipalID),
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(2 * time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     binding,
	})
	if err != nil {
		t.Fatalf("storing the bound session returned an error")
	}
}

// TestWrongBindingDropped checks that recovery refuses a stored session whose
// binding was removed from the portal policy and a legacy row that cannot be
// inferred because the policy declares more than one historic route. A row
// naming a declared route is still accepted.
func TestWrongBindingDropped(t *testing.T) {
	cases := []struct {
		name    string
		service string
		binding string
		policy  Policy
	}{
		{
			name:    "removed route",
			service: runService,
			binding: "smt",
			policy:  testLoginPolicy(policyBinding("govsso")),
		},
		{
			name:    "ambiguous legacy route",
			service: runService,
			binding: "",
			policy:  testLoginPolicy(policyBinding("govsso"), policyBinding("smt")),
		},
		{
			name:    "sole replacement route",
			service: runService,
			binding: "",
			policy:  testLoginPolicy(policyBinding("native")),
		},
		{
			name:    "health historic govsso route replaced by smit",
			service: "health",
			binding: "",
			policy:  testLoginPolicy(policyBinding("smit")),
		},
		{
			name:    "unknown service has no historic route",
			service: "unknown-portal",
			binding: "",
			policy:  testLoginPolicy(policyBinding("govsso")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			st := testStore(t)
			seedBoundSession(t, st, p, tc.service, tc.binding)
			var def Service = newTestService(p)
			if tc.service != runService {
				def = namedService{testService: newTestService(p), name: tc.service}
			}
			opts := testCoreOptions(st, p, def)
			opts.Policies = map[string]Policy{def.Name(): tc.policy}
			c, err := New(opts)
			if err != nil {
				t.Fatalf("New returned an error: %v", err)
			}
			t.Cleanup(c.Close)
			if err := c.Start(); err != nil {
				t.Fatalf("Start returned an error: %v", err)
			}

			if _, err := st.LoadSession(tc.service); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a wrongly bound session row survived Start (LoadSession error: %v)", err)
			}
			status, err := c.Status(tc.service)
			if err != nil {
				t.Fatalf("Status returned an error: %v", err)
			}
			if status.State != StateNotConnected {
				t.Fatalf("service state after dropping the row = %q, want %q", status.State, StateNotConnected)
			}
			if status.Reason != "unreadable" {
				t.Fatalf("service reason after dropping the row = %q, want %q", status.Reason, "unreadable")
			}
		})
	}

	t.Run("declared route survives", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		seedBoundSession(t, st, p, runService, "smt")
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{
			def.Name(): testLoginPolicy(policyBinding("govsso"), policyBinding("smt")),
		}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if _, err := st.LoadSession(runService); err != nil {
			t.Fatalf("a session naming a declared route was not kept: %v", err)
		}
	})
}
