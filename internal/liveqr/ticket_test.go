package liveqr

import (
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestViewerScope proves that a viewer credential is bound to its own entry
// and attempt source, and that the browser origin is a strict direct origin.
func TestViewerScope(t *testing.T) {
	t.Run("swapped credentials", func(t *testing.T) {
		w := newOwnerWorld(t)
		view := w.broker.Login(testService)
		view.DeviceLink = "https://synthetic.invalid/device"
		view.QRPNG = "c3ludGhldGljLXBuZw"
		view.ControlCode = "0042"
		w.broker.SetLogin(testService, view)
		first := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
		second := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
		if first.ID == second.ID {
			t.Fatal("two viewers shared an id")
		}
		if first.Secret == second.Secret {
			t.Fatal("two viewers shared a secret")
		}
		_, err := w.m.View(first.ID, second.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a secret from another viewer")
		_, err = w.m.View(second.ID, first.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a secret from another viewer")
		_, err = w.m.View(first.ID, first.ID)
		requireErrIs(t, err, errViewerInvalid, "View accepted the public id as the secret")
		gotFirst, err := w.m.View(first.ID, first.Secret)
		if err != nil {
			t.Fatal("a bad secret destroyed the valid viewer")
		}
		gotSecond, err := w.m.View(second.ID, second.Secret)
		if err != nil {
			t.Fatal("a bad secret destroyed the valid viewer")
		}
		if gotFirst.State != "pending" || gotFirst.Surface != string(testOffer.Surface) {
			t.Fatal("the viewer did not receive the live attempt state and surface")
		}
		if gotFirst.DeviceLink != "https://synthetic.invalid/device" ||
			gotFirst.QRPNG != "c3ludGhldGljLXBuZw" || gotFirst.ControlCode != "0042" {
			t.Fatal("the viewer did not receive the exact live prompt fields")
		}
		if gotFirst.Nonce == "" || gotSecond.Nonce == "" {
			t.Fatal("a viewer has no per-view nonce")
		}
		if gotFirst.Nonce == gotSecond.Nonce {
			t.Fatal("two viewers shared a nonce")
		}
	})

	t.Run("stale frame cleared", func(t *testing.T) {
		w := newOwnerWorld(t)
		view := w.broker.Login(testService)
		view.DeviceLink = "https://synthetic.invalid/frame"
		view.QRPNG = "c3ludGhldGljLWZyYW1l"
		view.ControlCode = "0042"
		view.FrameUntil = testStart.Add(time.Minute)
		w.broker.SetLogin(testService, view)
		hooked := &hookBroker{FakeBroker: w.broker}
		m, err := New(w.clock, hooked, w.st, testBase)
		if err != nil || m == nil {
			t.Fatal("New did not build a manager")
		}
		defer m.Close()
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueOwner(t, m, testService, w.attemptID)))
		before, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the live viewer before the frame expired")
		}
		if before.DeviceLink == "" || before.QRPNG == "" || before.ControlCode == "" {
			t.Fatal("the live viewer did not receive the frame before it expired")
		}
		hooked.onLogin = func() {
			hooked.onLogin = nil
			w.clock.Advance(time.Minute)
		}
		after, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the viewer when only its frame expired")
		}
		if after.DeviceLink != "" || after.QRPNG != "" || after.ControlCode != "" {
			t.Fatal("View returned a frame whose FrameUntil had been reached")
		}
		if after.State != "pending" || after.Surface != string(testOffer.Surface) || after.Nonce == "" {
			t.Fatal("clearing the expired frame dropped the attempt state or nonce")
		}
	})

	t.Run("owner tickets on agent attempts", func(t *testing.T) {
		w := newAgentWorld(t)
		if u, err := w.m.IssueOwner(testService, w.attemptID); !errors.Is(err, errTicketInvalid) || u != "" {
			t.Fatal("IssueOwner issued a ticket for an agent attempt")
		}

		ownerID, err := w.broker.BeginLogin(testService, tara.LoginOptions{Method: authn.MethodSmartIDQR})
		if err != nil || ownerID == "" {
			t.Fatal("the owner replacement attempt did not start")
		}
		ownerViewer := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, ownerID)))
		ownerSpare := ticketOf(t, mustIssueOwner(t, w.m, testService, ownerID))
		if u, err := w.m.IssueAgent(testService, ownerID, w.starter.ID); !errors.Is(err, errTicketInvalid) || u != "" {
			t.Fatal("IssueAgent issued a ticket for an owner attempt")
		}

		if !w.broker.CancelAttempt(testService, ownerID) {
			t.Fatal("CancelAttempt did not cancel the owner attempt")
		}
		agentID, err := w.broker.BeginLogin(testService, tara.LoginOptions{
			Method: authn.MethodSmartIDQR, Source: tara.Agent,
			TokenID: w.starter.ID, ExpectedPrincipal: testCode,
		})
		if err != nil || agentID == "" {
			t.Fatal("the agent replacement attempt did not start")
		}
		view := w.broker.Login(testService)
		view.PinnedPersonID = w.personID
		w.broker.SetLogin(testService, view)
		if u, err := w.m.IssueOwner(testService, agentID); !errors.Is(err, errTicketInvalid) || u != "" {
			t.Fatal("IssueOwner issued a ticket for the active agent attempt")
		}
		_, err = w.m.View(ownerViewer.ID, ownerViewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted an owner viewer on an agent attempt")
		_, err = w.m.Redeem(ownerSpare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted an owner ticket on an agent attempt")
	})

	t.Run("base is a direct origin", func(t *testing.T) {
		w := newOwnerWorld(t)
		m6, err := New(w.clock, w.broker, w.st, "https://[::1]:8788")
		if err != nil || m6 == nil {
			t.Fatal("New rejected a bracketed IPv6 origin with a port")
		}
		defer m6.Close()
		issued := mustIssueOwner(t, m6, testService, w.attemptID)
		parsed, err := url.Parse(issued)
		if err != nil || parsed.Host != "[::1]:8788" {
			t.Fatal("an IPv6 origin did not keep its brackets and port in the issued URL")
		}
		for _, bad := range []string{
			"",
			"broker.test:8788",
			"ftp://broker.test:8788",
			"https://broker.test",
			"https://broker.test:99999",
			"https://user@broker.test:8788",
			"https://broker.test:8788/path",
			"https://broker.test:8788?x=1",
			"https://broker.test:8788#fragment",
		} {
			m, err := New(w.clock, w.broker, w.st, bad)
			if !errors.Is(err, errBaseInvalid) || m != nil {
				t.Fatalf("New accepted an invalid base origin")
			}
		}
	})
}

// TestViewerBounds proves the per-attempt and total bounds reject overflow
// without evicting any still valid ticket or viewer.
func TestViewerBounds(t *testing.T) {
	t.Run("per attempt", func(t *testing.T) {
		w := newOwnerWorld(t)
		tickets := make([]string, 0, 16)
		first := mustIssueOwner(t, w.m, testService, w.attemptID)
		tickets = append(tickets, first)
		viewer := mustRedeem(t, w.m, ticketOf(t, first))
		for i := 1; i < 16; i++ {
			tickets = append(tickets, mustIssueOwner(t, w.m, testService, w.attemptID))
		}
		if u, err := w.m.IssueOwner(testService, w.attemptID); !errors.Is(err, errLimit) || u != "" {
			t.Fatal("IssueOwner accepted more than sixteen ticket and viewer entries for one attempt")
		}
		if _, err := w.m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("overflow evicted a valid viewer")
		}
		secondViewer := mustRedeem(t, w.m, ticketOf(t, tickets[15]))
		if u, err := w.m.IssueOwner(testService, w.attemptID); !errors.Is(err, errLimit) || u != "" {
			t.Fatal("a redeemed ticket stopped counting toward the per-attempt bound")
		}
		if _, err := w.m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("overflow evicted the first viewer")
		}
		if _, err := w.m.View(secondViewer.ID, secondViewer.Secret); err != nil {
			t.Fatal("overflow evicted the second viewer")
		}
	})

	t.Run("total", func(t *testing.T) {
		const totalServices = 65
		clock := fakeportal.NewFakeClock(testStart)
		st := openTestStore(t)
		defs := make([]taratest.FakeService, totalServices)
		names := make([]string, totalServices)
		for i := range defs {
			name := fmt.Sprintf("svc%02d", i)
			names[i] = name
			defs[i] = taratest.FakeService{Name: name, Title: "Test", Clock: clock}
		}
		broker := taratest.NewFakeBroker(defs...)
		deadline := testStart.Add(10 * time.Minute)
		for _, name := range names {
			broker.SetStatus(tara.Status{
				Service: name, Title: "Test", State: tara.StateLoggingIn,
				Offers: []authn.Offer{testOffer},
			})
			broker.SetLogin(name, tara.LoginView{
				AttemptID: "attempt-" + name,
				Binding:   testOffer.Binding, Provider: testOffer.Provider,
				Method: testOffer.Method, State: "pending",
				Surface: testOffer.Surface, Need: testOffer.Input,
				Revision: 1, Deadline: deadline, Source: tara.Owner,
			})
		}
		m := newTestManager(t, clock, broker, st)
		var svc0Ticket, svc1Ticket string
		for i := 0; i < 64; i++ {
			for j := 0; j < 16; j++ {
				u, err := m.IssueOwner(names[i], "attempt-"+names[i])
				if err != nil || u == "" {
					t.Fatalf("IssueOwner failed while filling the total bound at entry %d", i*16+j)
				}
				if i == 0 && j == 0 {
					svc0Ticket = u
				}
				if i == 1 && j == 0 {
					svc1Ticket = u
				}
			}
		}
		viewer := mustRedeem(t, m, ticketOf(t, svc0Ticket))
		if u, err := m.IssueOwner(names[64], "attempt-"+names[64]); !errors.Is(err, errLimit) || u != "" {
			t.Fatal("IssueOwner accepted a 1025th ticket or viewer entry")
		}
		if _, err := m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("total overflow evicted a valid viewer")
		}
		secondViewer := mustRedeem(t, m, ticketOf(t, svc1Ticket))
		if _, err := m.View(secondViewer.ID, secondViewer.Secret); err != nil {
			t.Fatal("total overflow evicted a valid ticket")
		}
	})
}
