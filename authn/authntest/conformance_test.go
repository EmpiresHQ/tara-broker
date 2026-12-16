package authntest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// scriptableProvider is the suite's own test fixture: a well-formed provider
// whose Run behavior each test tunes. The default refuses every offer with a
// fixed error and honors cancellation, which is what a correct provider owes.
type scriptableProvider struct {
	id     string
	offers []authn.Offer
	onRun  func(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error)
	ran    int
}

func (p *scriptableProvider) ID() string { return p.id }

func (p *scriptableProvider) Offers() []authn.Offer {
	if p.offers != nil {
		return p.offers
	}
	return []authn.Offer{fixtureQROffer()}
}

func (p *scriptableProvider) Run(ctx context.Context, rt authn.Runtime, o authn.Offer, s authn.Start) (authn.Proof, error) {
	p.ran++
	if p.onRun != nil {
		return p.onRun(ctx, rt, o, s)
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	return authn.Proof{}, errNotHandled
}

var errNotHandled = errors.New("fixture: the offer is not handled")

// goodFixture is a well-formed provider: ID "fixture", one stable QR offer.
func goodFixture() *scriptableProvider {
	return &scriptableProvider{id: "fixture"}
}

func fixtureQROffer() authn.Offer {
	return authn.Offer{
		Binding:  "fixture",
		Provider: "fixture",
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}
}

// rowsThatMustRun are the generic rows of the suite; a row that never runs
// proves nothing, so check reports the rows it ran alongside its failures.
var rowsThatMustRun = []string{
	"declarations",
	"offers",
	"cases",
	"refuses foreign offer",
	"refuses unknown method",
	"refuses cancelled context",
}

func hasRow(failures []string, row string) bool {
	for _, f := range failures {
		if strings.HasPrefix(f, row+":") {
			return true
		}
	}
	return false
}

func TestCheckPassesGoodProvider(t *testing.T) {
	p := goodFixture()
	failures, rows := check(p, nil)
	for _, f := range failures {
		t.Errorf("check() failed a row: %s", f)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failures for a correct provider, want 0", len(failures))
	}
	for _, want := range rowsThatMustRun {
		found := false
		for _, r := range rows {
			if r == want {
				found = true
			}
		}
		if !found {
			t.Errorf("check() ran no row named %q, so it proved nothing", want)
		}
	}
}

func TestCheckRejectsBadDeclarations(t *testing.T) {
	if f, _ := check(nil, nil); !hasRow(f, "declarations") {
		t.Error("a nil provider passed the declarations row")
	}
	if f, _ := check(&scriptableProvider{id: ""}, nil); !hasRow(f, "declarations") {
		t.Error("an empty provider ID passed the declarations row")
	}
	if f, _ := check(&scriptableProvider{id: "fixture", offers: []authn.Offer{}}, nil); !hasRow(f, "offers") {
		t.Error("an empty offer list passed the offers row")
	}

	other := fixtureQROffer()
	other.Provider = "someone-else"
	if f, _ := check(&scriptableProvider{id: "fixture", offers: []authn.Offer{other}}, nil); !hasRow(f, "offers") {
		t.Error("an offer of another provider passed the offers row")
	}
	blank := fixtureQROffer()
	blank.Binding = ""
	if f, _ := check(&scriptableProvider{id: "fixture", offers: []authn.Offer{blank}}, nil); !hasRow(f, "offers") {
		t.Error("an offer without a binding passed the offers row")
	}
	unstable := &unstableOffersProvider{}
	if f, _ := check(unstable, nil); !hasRow(f, "offers") {
		t.Error("a provider whose offers change between calls passed the offers row")
	}
}

// unstableOffersProvider hands back a different list on each call, modeling a
// provider that is not pure data.
type unstableOffersProvider struct{ n int }

func (unstableOffersProvider) ID() string { return "unstable" }
func (p *unstableOffersProvider) Offers() []authn.Offer {
	p.n++
	if p.n == 1 {
		return []authn.Offer{fixtureQROffer()}
	}
	second := fixtureQROffer()
	second.Surface = authn.SurfaceQRPNG
	return []authn.Offer{second}
}
func (p *unstableOffersProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, errNotHandled
}

func TestCheckDetectsIOOnForeignRuns(t *testing.T) {
	// A provider that runs an alien offer's protocol instead of refusing it
	// touches the runtime: the suite must see that, without echoing what
	// the touched payload held.
	p := &scriptableProvider{id: "fixture", onRun: func(ctx context.Context, rt authn.Runtime, o authn.Offer, s authn.Start) (authn.Proof, error) {
		_, _ = rt.Request(ctx, authn.Request{URL: "https://example.invalid/x?token=" + marker})
		_ = rt.Show(authn.Prompt{Surface: authn.SurfaceQRLink, DeviceLink: "https://example.invalid/" + marker})
		return authn.Proof{}, nil
	}}
	f, _ := check(p, nil)
	for _, row := range []string{"refuses foreign offer", "refuses unknown method"} {
		if !hasRow(f, row) {
			t.Errorf("a provider doing I/O on %s passed the row", row)
		}
	}
	for _, msg := range f {
		if strings.Contains(msg, marker) {
			t.Errorf("a suite failure echoes the scripted payload: %s", msg)
		}
	}
}

func TestCheckDetectsTouchedRuntimeBeforeRefusal(t *testing.T) {
	// A provider that pokes the runtime before refusing — even an Inputs
	// call the scripted world would happily answer, or a Show of a prompt
	// the recorder would refuse — must fail the refusal rows: a refusal is
	// only clean when nothing was attempted first.
	p := &scriptableProvider{id: "fixture", onRun: func(ctx context.Context, rt authn.Runtime, o authn.Offer, s authn.Start) (authn.Proof, error) {
		_, _ = rt.Inputs(ctx)
		if err := ctx.Err(); err != nil {
			return authn.Proof{}, err
		}
		return authn.Proof{}, errNotHandled
	}}
	f, _ := check(p, nil)
	for _, row := range []string{"refuses foreign offer", "refuses unknown method", "refuses cancelled context"} {
		if !hasRow(f, row) {
			t.Errorf("a provider calling Inputs before refusing passed the %q row", row)
		}
	}

	// A malformed call that the scripted runtime rejects before delegating
	// is still an attempted operation.
	malformed := &scriptableProvider{id: "fixture", onRun: func(ctx context.Context, rt authn.Runtime, o authn.Offer, s authn.Start) (authn.Proof, error) {
		_, _ = rt.Request(ctx, authn.Request{}) // no route, no URL
		if err := ctx.Err(); err != nil {
			return authn.Proof{}, err
		}
		return authn.Proof{}, errNotHandled
	}}
	if f, _ := check(malformed, nil); !hasRow(f, "refuses foreign offer") {
		t.Error("a provider attempting a malformed request before refusing passed the row")
	}

	// Even Now counts: an alien run must not read the clock at all.
	sneaky := &scriptableProvider{id: "fixture", onRun: func(ctx context.Context, rt authn.Runtime, o authn.Offer, s authn.Start) (authn.Proof, error) {
		_ = rt.Now()
		if err := ctx.Err(); err != nil {
			return authn.Proof{}, err
		}
		return authn.Proof{}, errNotHandled
	}}
	if f, _ := check(sneaky, nil); !hasRow(f, "refuses unknown method") {
		t.Error("a provider reading the clock before refusing passed the row")
	}
}

func TestCheckDetectsIgnoredCancellation(t *testing.T) {
	p := &scriptableProvider{id: "fixture", onRun: func(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
		// It answers a cancelled attempt with a proof: that is a session
		// nobody authenticated, and the suite must refuse it.
		return authn.Proof{Kind: authn.SessionInJar}, nil
	}}
	if f, _ := check(p, nil); !hasRow(f, "refuses cancelled context") {
		t.Error("a provider that answers a cancelled attempt with a proof passed the row")
	}
}

func TestCheckValidatesCases(t *testing.T) {
	p := goodFixture()
	good := Case{Name: "runs", Offer: fixtureQROffer(), Run: func(*testing.T, authn.Provider) {}}
	if f, _ := check(p, []Case{good}); hasRow(f, "cases") {
		t.Errorf("a well-formed case failed the cases row: %v", f)
	}
	if f, _ := check(p, []Case{{Name: "a", Offer: fixtureQROffer()}, {Name: "a", Offer: fixtureQROffer()}}); !hasRow(f, "cases") {
		t.Error("duplicate case names passed the cases row")
	}
	if f, _ := check(p, []Case{{Offer: fixtureQROffer()}}); !hasRow(f, "cases") {
		t.Error("a nameless case passed the cases row")
	}
	if f, _ := check(p, []Case{{Name: "body", Offer: fixtureQROffer()}}); !hasRow(f, "cases") {
		t.Error("a case without Run passed the cases row")
	}
}

func TestCheckProviderRunsCasesAsSubtests(t *testing.T) {
	seen := []string{}
	p := goodFixture()
	cases := []Case{
		{Name: "first", Offer: fixtureQROffer(), Run: func(t *testing.T, prov authn.Provider) {
			if prov != authn.Provider(p) {
				t.Error("the case received a different provider")
			}
			seen = append(seen, "first")
		}},
		{Name: "second", Offer: fixtureQROffer(), Run: func(t *testing.T, prov authn.Provider) {
			seen = append(seen, "second")
		}},
	}
	CheckProvider(t, p, cases)
	if len(seen) != 2 || seen[0] != "first" || seen[1] != "second" {
		t.Errorf("the cases ran as %v, want both in order", seen)
	}
}
