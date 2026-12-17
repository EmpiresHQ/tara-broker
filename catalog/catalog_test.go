package catalog

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
)

// fakePlugin is a catalog entry with only the two things display ordering
// reads: its service name and its manifest order. The embedded interface
// stands in for everything else; ordering never calls it.
type fakePlugin struct {
	service.Plugin
	name  string
	order int
}

func (f fakePlugin) Name() string { return f.name }

func (f fakePlugin) Manifest() service.Manifest { return service.Manifest{Order: f.order} }

// TestCatalogParity compares the generated constructors with what Providers
// hands out. Everything is derived from builtins() so the test stays true as
// the catalog grows: every constructor ID appears in Providers exactly once,
// nothing else appears, each Providers call builds fresh instances, and
// service.Compile accepts the whole list with exactly one policy per
// constructor.
func TestCatalogParity(t *testing.T) {
	gen := builtins()
	if len(gen) == 0 {
		t.Fatal("builtins returned no constructors")
	}
	constructor := make(map[string]bool, len(gen))
	for _, p := range gen {
		if constructor[p.Name()] {
			t.Errorf("constructor %s appears twice in builtins, want each exactly once", p.Name())
		}
		constructor[p.Name()] = true
	}

	providers := Providers()
	if len(providers) != len(gen) {
		t.Fatalf("Providers returned %d services, builtins has %d", len(providers), len(gen))
	}

	// Each constructor's provider ID appears in Providers exactly once, and
	// Providers carries no ID that no constructor declares.
	count := make(map[string]int, len(providers))
	for _, p := range providers {
		count[p.Name()]++
	}
	for id := range constructor {
		if count[id] != 1 {
			t.Errorf("constructor %s appears %d times in Providers, want exactly 1", id, count[id])
		}
	}
	for id, n := range count {
		if !constructor[id] {
			t.Errorf("Providers has unexpected service %s (%d time(s))", id, n)
		}
	}

	// Every call runs over fresh builtins, not a stored slice.
	again := Providers()
	for i := range providers {
		if providers[i] == again[i] {
			t.Errorf("Providers[%d] (%s) is the same value on two calls, want a fresh builtins each time",
				i, providers[i].Name())
		}
	}

	// service.Compile accepts the catalog as a whole: one policy per portal.
	policies, err := service.Compile(Providers())
	if err != nil {
		t.Fatalf("service.Compile: %v", err)
	}
	if len(policies) != len(gen) {
		t.Errorf("service.Compile returned %d policies, want %d (one per constructor)",
			len(policies), len(gen))
	}
	for id := range constructor {
		if _, ok := policies[id]; !ok {
			t.Errorf("service.Compile returned no policy for constructor %s", id)
		}
	}
}

// TestLegacyOrder checks the display order against the baseline the daemon
// ran before the catalog existed — health before fines before eesti, as a
// subsequence whatever else the catalog later registers — and the ordering
// rule itself: positive order first, ties broken by name, zero order last.
func TestLegacyOrder(t *testing.T) {
	got := nameList(Providers())
	if !hasSubsequence(got, []string{"health", "fines", "eesti"}) {
		t.Errorf("Providers order = %v, want health, fines and eesti in that order", got)
	}

	// Ties, including zero: order wins over name, equal order falls back to
	// name, and any zero sorts after every positive order.
	base := []service.Plugin{
		fakePlugin{name: "zeta", order: 0},
		fakePlugin{name: "alpha", order: 40},
		fakePlugin{name: "mid", order: 7},
		fakePlugin{name: "beta", order: 40},
		fakePlugin{name: "high", order: 7},
		fakePlugin{name: "a-zero", order: 0},
	}
	want := []string{"high", "mid", "alpha", "beta", "a-zero", "zeta"}
	if names := nameList(ordered(base)); !equalNames(names, want) {
		t.Errorf("ordered order = %v, want %v", names, want)
	}
}

func nameList[T interface{ Name() string }](items []T) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Name()
	}
	return out
}

func equalNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// hasSubsequence reports whether want appears inside have in order, with the
// other entries allowed anywhere around it.
func hasSubsequence(have, want []string) bool {
	i := 0
	for _, h := range have {
		if i < len(want) && h == want[i] {
			i++
		}
	}
	return i == len(want)
}

// TestCatalogPlatformClaims checks the compiled catalog as a whole: every
// built-in portal (including one the owner may have disabled in the store)
// compiles, and no host alias, optional platform code or practice registration
// is declared twice across the catalog.
func TestCatalogPlatformClaims(t *testing.T) {
	policies, err := service.Compile(Providers())
	if err != nil {
		t.Fatalf("service.Compile of the catalog returned an error: %v", err)
	}
	hosts := make(map[string]string, len(policies))
	codes := make(map[string]string, len(policies))
	regs := make(map[string]string, len(policies))
	for name, pol := range policies {
		for _, host := range pol.Platforms.Hosts {
			if prev, dup := hosts[host]; dup {
				t.Errorf("host %q declared by both %s and %s", host, prev, name)
			}
			hosts[host] = name
		}
		for _, code := range pol.Platforms.Codes {
			if prev, dup := codes[code]; dup {
				t.Errorf("platform code %q declared by both %s and %s", code, prev, name)
			}
			codes[code] = name
		}
		for _, reg := range pol.Platforms.PracticeRegCodes {
			if prev, dup := regs[reg]; dup {
				t.Errorf("practice registration %q declared by both %s and %s", reg, prev, name)
			}
			regs[reg] = name
		}
	}
}
