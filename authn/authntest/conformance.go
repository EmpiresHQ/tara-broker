package authntest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Case is one provider-specific row of the suite: the offer it exercises,
// the Start that offer gets, and the scripted body that runs against the
// provider. CheckProvider runs each case as a subtest of its own name.
type Case struct {
	Name  string
	Offer authn.Offer
	Start authn.Start
	Run   func(*testing.T, authn.Provider)
}

// CheckProvider runs the shared conformance suite over p and then every
// case. The suite is pure data and scripted runtimes: a provider must
// refuse an offer that is not its own, a method it does not run, and a
// cancelled context — each before any operation, with a fixed error and no
// proof. A suite failure names what it found and never repeats provider
// material.
func CheckProvider(t *testing.T, p authn.Provider, cases []Case) {
	t.Helper()
	failures, _ := check(p, cases)
	for _, f := range failures {
		t.Error(f)
	}
	for _, c := range cases {
		c := c
		if c.Name == "" || c.Run == nil {
			continue // reported by the cases row
		}
		t.Run(c.Name, func(t *testing.T) {
			c.Run(t, p)
		})
	}
}

// check is the suite's test seam: *testing.T cannot be faked. It returns
// every failure it found (prefixed by its row) and the rows it ran, so a
// test can tell a row that passed from a row that never ran.
func check(p authn.Provider, cases []Case) (failures, rows []string) {
	fail := func(row, msg string) { failures = append(failures, row+": "+msg) }

	if p == nil {
		rows = append(rows, "declarations")
		fail("declarations", "the suite was handed no provider")
		return failures, rows
	}

	rows = append(rows, "declarations")
	id := p.ID()
	if id == "" {
		fail("declarations", "the provider has no ID")
	}
	if again := p.ID(); again != id {
		fail("declarations", "the provider ID is not stable between calls")
	}

	rows = append(rows, "offers")
	offers := p.Offers()
	if len(offers) == 0 {
		fail("offers", "the provider lists no offers")
	}
	if second := p.Offers(); !reflect.DeepEqual(offers, second) {
		fail("offers", "the offer list is not stable between calls")
	}
	for _, o := range offers {
		if o.Binding == "" {
			fail("offers", "an offer without a binding")
		}
		if o.Provider == "" {
			fail("offers", "an offer without a provider")
		} else if id != "" && o.Provider != id {
			fail("offers", "an offer names a provider other than this one")
		}
	}

	rows = append(rows, "cases")
	seen := make(map[string]bool, len(cases))
	for _, c := range cases {
		if c.Name == "" {
			fail("cases", "a case without a name")
			continue
		}
		if seen[c.Name] {
			fail("cases", "two cases share a name")
		}
		seen[c.Name] = true
		if c.Run == nil {
			fail("cases", "case "+c.Name+" has no Run")
		}
	}

	// The three refusal rows need an offer to work from.
	for _, o := range offers {
		foreign := o
		foreign.Provider = o.Provider + "-not-this-one"
		rows = append(rows, "refuses foreign offer")
		if msg := refusesQuietly(p, foreign, probeStart()); msg != "" {
			fail("refuses foreign offer", msg)
		}

		alien := o
		alien.Method = authn.Method("not-a-method")
		rows = append(rows, "refuses unknown method")
		if msg := refusesQuietly(p, alien, probeStart()); msg != "" {
			fail("refuses unknown method", msg)
		}
	}
	for _, o := range offers {
		rows = append(rows, "refuses cancelled context")
		if msg := refusesCancellation(p, o); msg != "" {
			fail("refuses cancelled context", msg)
		}
	}
	return failures, rows
}

// probe is one fully scripted refusing runtime that counts every attempted
// operation before anything else happens — Inputs, the clock, a prompt the
// recorder would reject and a malformed request included — so a provider
// cannot touch the attempt world and still call its answer a refusal. Each
// operation then runs against the scripted Runtime, which answers nothing.
type probe struct {
	rt  *Runtime
	ops int
}

func newProbe() *probe {
	pr := &probe{}
	pr.rt = &Runtime{At: probeEpoch}
	pr.rt.OnRequest = func(authn.Request) (authn.Reply, error) {
		return authn.Reply{}, errProbe
	}
	pr.rt.OnJSON = func(string, any, any) error { return errProbe }
	pr.rt.OnBrowser = func(authn.BrowserLaunch) (authn.BrowserResult, error) {
		return authn.BrowserResult{}, errProbe
	}
	pr.rt.OnCard = func(string) (authn.WebEIDToken, error) { return authn.WebEIDToken{}, errProbe }
	return pr
}

func (pr *probe) Now() time.Time {
	pr.ops++
	return pr.rt.Now()
}

func (pr *probe) Wait(ctx context.Context, d time.Duration) error {
	pr.ops++
	return pr.rt.Wait(ctx, d)
}

func (pr *probe) JSON(ctx context.Context, key string, in, out any) error {
	pr.ops++
	return pr.rt.JSON(ctx, key, in, out)
}

func (pr *probe) Inputs(ctx context.Context) (authn.Input, error) {
	pr.ops++
	return pr.rt.Inputs(ctx)
}

func (pr *probe) Show(p authn.Prompt) error {
	pr.ops++
	return pr.rt.Show(p)
}

func (pr *probe) Browser(ctx context.Context, l authn.BrowserLaunch) (authn.BrowserResult, error) {
	pr.ops++
	return pr.rt.Browser(ctx, l)
}

func (pr *probe) Request(ctx context.Context, q authn.Request) (authn.Reply, error) {
	pr.ops++
	return pr.rt.Request(ctx, q)
}

func (pr *probe) CardProof(ctx context.Context, nonce string) (authn.WebEIDToken, error) {
	pr.ops++
	return pr.rt.CardProof(ctx, nonce)
}

var _ authn.Runtime = (*probe)(nil)

// touched reports whether the attempt attempted anything at all.
func (pr *probe) touched() bool { return pr.ops != 0 }

var (
	errProbe   = errors.New("authntest: the suite refuses every operation")
	probeEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

// probeStart is the Start every refusal row hands the provider: complete
// enough that a provider which ignored the offer identity would try its
// protocol with it.
func probeStart() authn.Start {
	return authn.Start{
		Redirect:     "https://portal.example/start",
		SessionToken: "probe-session-token",
		State:        "probe-state",
	}
}

// refusesQuietly runs one offer that must not be this provider's and
// reports what it found, in fixed words only. An empty answer is a pass.
func refusesQuietly(p authn.Provider, o authn.Offer, start authn.Start) string {
	pr := newProbe()
	proof, err := p.Run(context.Background(), pr, o, start)
	switch {
	case err == nil:
		return "Run returned no error for an offer it does not run"
	case proof != (authn.Proof{}):
		return "Run returned a proof together with an error"
	case pr.touched():
		return "Run touched the runtime before refusing"
	}
	return ""
}

// refusesCancellation checks that a cancelled attempt reports the
// cancellation itself, yields no proof and touches nothing.
func refusesCancellation(p authn.Provider, o authn.Offer) string {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pr := newProbe()
	proof, err := p.Run(ctx, pr, o, probeStart())
	switch {
	case !errors.Is(err, context.Canceled):
		return "a cancelled attempt did not report the cancellation"
	case proof != (authn.Proof{}):
		return "a cancelled attempt returned a proof"
	case pr.touched():
		return "a cancelled attempt touched the runtime"
	}
	return ""
}
