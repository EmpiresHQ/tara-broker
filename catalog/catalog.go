// Package catalog is the list of portals the daemon runs: the generated
// constructors in providers_gen.go, put in display order. Nothing else may
// import a concrete portal package (docs/plan/contracts.md section 1); every
// consumer — the core, the dashboard, the router — goes through Providers.
package catalog

import (
	"sort"

	"github.com/EmpiresHQ/tara-broker/service"
)

// Providers returns one fresh provider per registered portal, in display
// order: positive manifest order first, ties broken by service name, and
// portals that declare no order (zero) last.
func Providers() []service.Provider {
	plugins := ordered(builtins())
	out := make([]service.Provider, len(plugins))
	for i, p := range plugins {
		out[i] = p
	}
	return out
}

// ordered returns the plugins in display order: the positive order each one
// declares in its manifest first, ascending, ties broken by service name, and
// the plugins that declare no order (zero) last, among themselves by name
// (docs/plan/contracts.md section 6). The input slice is not modified, so the
// generated file's import-path order stays intact for whoever handed it over.
func ordered(plugins []service.Plugin) []service.Plugin {
	out := make([]service.Plugin, len(plugins))
	copy(out, plugins)
	sort.SliceStable(out, func(i, j int) bool {
		return before(out[i], out[j])
	})
	return out
}

// before reports whether plugin a sorts ahead of plugin b.
func before(a, b service.Plugin) bool {
	ma, mb := a.Manifest(), b.Manifest()
	if (ma.Order == 0) != (mb.Order == 0) {
		return mb.Order == 0 // an ordered plugin comes before an unordered one
	}
	if ma.Order != mb.Order {
		return ma.Order < mb.Order
	}
	return a.Name() < b.Name()
}
