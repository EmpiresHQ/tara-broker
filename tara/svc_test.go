package tara

import (
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestNewCopiesPolicyIntoSvc is E18-T8: every service of a core built with a
// policy map holds its own copy of that service's policy. The exact declared
// values are checked, and a later change to the map the caller passed cannot
// move what the core runs on.
func TestNewCopiesPolicyIntoSvc(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := newTestService(p)

	policies := map[string]Policy{def.Name(): {
		Login: LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
		Session: SessionPolicy{
			Mode:   Renew,
			Margin: RefreshMargin,
			MaxAge: 12 * time.Hour,
		},
		Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
	}}
	// The slices behind the entry, kept to change after New.
	stored := policies[def.Name()]

	opts := testCoreOptions(st, p, def)
	opts.Policies = policies
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	defer c.Close()

	s := testSvc(t, c)
	if s.policy == nil {
		t.Fatalf("New stored no policy for the service, want the map entry copied in")
	}
	if s.policy.Session.Mode != Renew {
		t.Errorf("svc policy Session.Mode = %d, want %d", s.policy.Session.Mode, Renew)
	}
	if s.policy.Session.Margin != RefreshMargin {
		t.Errorf("svc policy Session.Margin = %v, want %v", s.policy.Session.Margin, RefreshMargin)
	}
	if s.policy.Session.MaxAge != 12*time.Hour {
		t.Errorf("svc policy Session.MaxAge = %v, want %v", s.policy.Session.MaxAge, 12*time.Hour)
	}
	if got := len(s.policy.Login.Bindings); got != 1 {
		t.Fatalf("svc policy has %d bindings, want 1", got)
	}
	if key := s.policy.Login.Bindings[0].Key; key != "govsso" {
		t.Errorf("svc policy binding key = %q, want %q", key, "govsso")
	}
	if got := len(s.policy.Cookies); got != 1 {
		t.Fatalf("svc policy has %d cookie rules, want 1", got)
	}
	if c0 := s.policy.Cookies[0]; c0.Name != "__Host-SESSION" || c0.Path != "/" || !c0.Required {
		t.Errorf("svc policy cookie rule = {Name:%q Path:%q Required:%v}, want __Host-SESSION at / required",
			c0.Name, c0.Path, c0.Required)
	}

	// The caller's own copy of the map is not the core's: replacing the entry
	// after New must not change what the core holds.
	policies[def.Name()] = Policy{Session: SessionPolicy{Mode: Passive}}
	if c.svcs[def.Name()].policy.Session.Mode != Renew {
		t.Errorf("changing the caller's policy map after New moved the core's policy")
	}
	// And neither does a change inside the slices the entry held: the core
	// copied them, it did not borrow them.
	stored.Cookies[0].Name = "STOLEN"
	stored.Login.Bindings[0].Allowed[0] = authn.MethodMobileID
	if got := s.policy.Cookies[0].Name; got != "__Host-SESSION" {
		t.Errorf("the core's cookie rule changed to %q, want the declared one", got)
	}
	if got := s.policy.Login.Bindings[0].Allowed[0]; got != authn.MethodSmartIDQR {
		t.Errorf("the core's binding changed to allow %q, want the declared method", got)
	}
}

// TestNewNilPoliciesLeaveTheBareFixture checks the retained test-only case: no
// policy map at all leaves every service on the zero policy, which is no
// binding (login disabled) and no maintenance mode (the legacy defaults).
func TestNewNilPoliciesLeaveTheBareFixture(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := newTestService(p)

	c, err := New(testCoreOptions(st, p, def))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	defer c.Close()

	s := testSvc(t, c)
	if s.policy != nil {
		t.Fatalf("a core built without a policy map holds %+v, want none", *s.policy)
	}
}
