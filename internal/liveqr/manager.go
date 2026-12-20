// Package liveqr issues and checks short-lived browser viewer credentials for
// one login attempt.
package liveqr

import (
	"crypto/subtle"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	loginPending   = "pending"
	loginVerifying = "verifying"
)

// Manager owns the live one-time viewer credentials of the running daemon.
type Manager struct {
	mu     sync.Mutex
	clock  tara.Clock
	broker tara.Broker
	db     *store.Store
	base   string

	closed      bool
	tickets     map[[32]byte]*ticketEntry
	views       map[string]*viewerEntry
	controllers map[string]*controllerEntry
}

// Viewer is the one-time result of redeeming a ticket.
type Viewer struct {
	ID, Secret string
	Until      time.Time
}

// View is what one authorized viewer may display for its attempt.
type View struct {
	State, Surface, DeviceLink, QRPNG, ControlCode, Nonce string
}

// New builds one manager over the broker, store and canonical dashboard base
// origin.
func New(clock tara.Clock, broker tara.Broker, db *store.Store, base string) (*Manager, error) {
	if broker == nil {
		return nil, errNotConfigured
	}
	canonical, err := validateBase(base)
	if err != nil {
		return nil, err
	}
	if clock == nil {
		clock = tara.RealClock{}
	}
	return &Manager{
		clock: clock, broker: broker, db: db, base: canonical,
		tickets:     make(map[[32]byte]*ticketEntry),
		views:       make(map[string]*viewerEntry),
		controllers: make(map[string]*controllerEntry),
	}, nil
}

// Base returns the canonical direct origin this manager issues viewer URLs
// for. It is the configured live base origin, never an inbound Host header.
func (m *Manager) Base() string {
	if m == nil {
		return ""
	}
	return m.base
}

// IssueOwner issues one ticket for an owner-started live attempt.
func (m *Manager) IssueOwner(service, attemptID string) (string, error) {
	return m.issue(service, attemptID, tara.Owner, 0)
}

// IssueAgent issues one ticket for an agent-started live attempt, authorized
// for both the starter and the issuing token.
func (m *Manager) IssueAgent(service, attemptID string, tokenID int64) (string, error) {
	if tokenID <= 0 {
		return "", errTicketInvalid
	}
	return m.issue(service, attemptID, tara.Agent, tokenID)
}

func (m *Manager) issue(service, attemptID string, source tara.LoginSource, tokenID int64) (string, error) {
	if service == "" || attemptID == "" {
		return "", errTicketInvalid
	}
	now := m.clock.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errClosed
	}
	m.mu.Unlock()

	b, ok := m.issueBinding(service, attemptID, source, tokenID, now)
	if !ok {
		return "", errTicketInvalid
	}

	scanned := false
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return "", errClosed
		}
		now = m.clock.Now()
		m.purgeExpiredLocked(now)
		if !now.Before(b.deadline) {
			m.mu.Unlock()
			return "", errTicketInvalid
		}
		fullTotal := len(m.tickets)+len(m.views) >= maxEntries
		fullAttempt := m.countAttemptLocked(b.service, b.attemptID) >= maxPerAttempt
		if !fullTotal && !fullAttempt {
			url, err := m.insertTicketLocked(b)
			m.mu.Unlock()
			return url, err
		}
		if scanned {
			m.mu.Unlock()
			return "", errLimit
		}
		candidates := m.capacityCandidatesLocked(b.service, b.attemptID, fullTotal)
		scanned = true
		m.mu.Unlock()

		removed := false
		for _, c := range candidates {
			if _, ok := m.authorizeEntry(&c.binding, now); ok {
				continue
			}
			if m.removeCandidate(c) {
				removed = true
			}
		}
		if !removed && scanned {
			// Recheck the bounds once in case another access reclaimed an entry.
			m.mu.Lock()
			if m.closed {
				m.mu.Unlock()
				return "", errClosed
			}
			now = m.clock.Now()
			m.purgeExpiredLocked(now)
			if len(m.tickets)+len(m.views) >= maxEntries ||
				m.countAttemptLocked(b.service, b.attemptID) >= maxPerAttempt {
				m.mu.Unlock()
				return "", errLimit
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) insertTicketLocked(b binding) (string, error) {
	for {
		raw, err := randomText(ticketBytes)
		if err != nil {
			return "", err
		}
		d := digestOf(raw)
		if _, exists := m.tickets[d]; exists {
			continue
		}
		m.tickets[d] = &ticketEntry{binding: b}
		return m.base + "/live/" + raw, nil
	}
}

type reclaimCandidate struct {
	ticketKey [32]byte
	ticket    *ticketEntry
	viewID    string
	view      *viewerEntry
	binding   binding
}

func (m *Manager) capacityCandidatesLocked(service, attemptID string, all bool) []reclaimCandidate {
	match := func(b *binding) bool {
		if all {
			return true
		}
		return b.service == service && b.attemptID == attemptID
	}
	var out []reclaimCandidate
	for d, e := range m.tickets {
		if match(&e.binding) {
			out = append(out, reclaimCandidate{ticketKey: d, ticket: e, binding: e.binding})
		}
	}
	for id, e := range m.views {
		if match(&e.binding) {
			out = append(out, reclaimCandidate{viewID: id, view: e, binding: e.binding})
		}
	}
	return out
}

func (m *Manager) removeCandidate(c reclaimCandidate) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ticket != nil {
		if m.tickets[c.ticketKey] == c.ticket {
			delete(m.tickets, c.ticketKey)
			return true
		}
		return false
	}
	if c.view != nil && m.views[c.viewID] == c.view {
		delete(m.views, c.viewID)
		return true
	}
	return false
}

func (m *Manager) issueBinding(service, attemptID string, source tara.LoginSource, tokenID int64, now time.Time) (binding, bool) {
	status, err := m.broker.Status(service)
	if err != nil || status.State != tara.StateLoggingIn {
		return binding{}, false
	}
	view := m.broker.Login(service)
	if !activeView(view, attemptID, now) {
		return binding{}, false
	}
	offer, ok := findOffer(status.Offers, view)
	if !ok {
		return binding{}, false
	}

	b := binding{
		service: service, attemptID: attemptID, source: source,
		offer: offer, attemptDeadline: view.Deadline,
	}
	switch source {
	case tara.Owner:
		if view.Source != tara.Owner {
			return binding{}, false
		}
		b.starterID = view.StarterID
		b.personID = view.PinnedPersonID
	case tara.Agent:
		if tokenID <= 0 || view.Source != tara.Agent ||
			view.StarterID <= 0 || view.PinnedPersonID <= 0 ||
			status.Principal == nil || status.Principal.ID == "" {
			return binding{}, false
		}
		b.starterID = view.StarterID
		b.issuerID = tokenID
		b.personID = view.PinnedPersonID
		b.principal = status.Principal.ID
		if !m.agentAuthorized(&b, b.principal) {
			return binding{}, false
		}
	default:
		return binding{}, false
	}
	if offer.StoredPush && !m.pinPushContact(&b, view.PushRevision) {
		return binding{}, false
	}

	until := now.Add(ticketTTL)
	if view.Deadline.Before(until) {
		until = view.Deadline
	}
	if !now.Before(until) {
		return binding{}, false
	}
	b.deadline = until
	return b, true
}

func (m *Manager) agentAuthorized(b *binding, principal string) bool {
	if m.db == nil || principal == "" || b.starterID <= 0 || b.issuerID <= 0 || b.personID <= 0 {
		return false
	}
	personID, err := m.db.LoginPerson(b.service, principal)
	if err != nil || personID != b.personID {
		return false
	}
	ok, err := m.db.CanLogin(b.starterID, b.service, principal)
	if err != nil || !ok {
		return false
	}
	if b.issuerID != b.starterID {
		ok, err := m.db.CanLogin(b.issuerID, b.service, principal)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func (m *Manager) currentPushContact() (store.OwnerContact, bool) {
	if m.db == nil {
		return store.OwnerContact{}, false
	}
	c, err := m.db.OwnerContact()
	if err != nil || c.Revision <= 0 || c.IDCode == "" ||
		(c.Mode != "auto" && c.Mode != "selected") {
		return store.OwnerContact{}, false
	}
	return c, true
}

func (m *Manager) pushContactMatches(b *binding, c store.OwnerContact) bool {
	if b.personID <= 0 {
		return true
	}
	if c.PersonID > 0 && c.PersonID != b.personID {
		return false
	}
	if m.db == nil {
		return false
	}
	identity, err := m.db.KnownIdentity(c.IDCode)
	if err != nil || identity.PersonID != b.personID {
		return false
	}
	return true
}

func (m *Manager) pinPushContact(b *binding, attemptRevision int64) bool {
	if attemptRevision <= 0 {
		return false
	}
	c, ok := m.currentPushContact()
	if !ok || c.Revision != attemptRevision || !m.pushContactMatches(b, c) {
		return false
	}
	b.contactCode = c.IDCode
	b.contactRevision = attemptRevision
	return true
}

func (m *Manager) pushContactCurrent(b *binding) bool {
	if b.contactCode == "" || b.contactRevision <= 0 {
		return false
	}
	c, ok := m.currentPushContact()
	if !ok || c.IDCode != b.contactCode || c.Revision != b.contactRevision {
		return false
	}
	return m.pushContactMatches(b, c)
}

// Redeem consumes a ticket once and returns independent viewer credentials.
func (m *Manager) Redeem(ticket string) (Viewer, error) {
	if ticket == "" {
		return Viewer{}, errTicketInvalid
	}
	d := digestOf(ticket)
	now := m.clock.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Viewer{}, errClosed
	}
	m.purgeExpiredLocked(now)
	ent, ok := m.tickets[d]
	if !ok {
		m.mu.Unlock()
		return Viewer{}, errTicketInvalid
	}
	m.mu.Unlock()

	if _, ok := m.authorizeEntry(&ent.binding, now); !ok {
		m.dropTicket(d, ent)
		return Viewer{}, errTicketInvalid
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Viewer{}, errClosed
	}
	now = m.clock.Now()
	if !now.Before(ent.deadline) {
		if m.tickets[d] == ent {
			delete(m.tickets, d)
		}
		return Viewer{}, errTicketInvalid
	}
	if m.tickets[d] != ent {
		return Viewer{}, errTicketInvalid
	}
	id, err := m.newViewIDLocked()
	if err != nil {
		return Viewer{}, err
	}
	secret, err := randomText(viewerSecretSize)
	if err != nil {
		return Viewer{}, err
	}
	nonce, err := randomText(nonceBytes)
	if err != nil {
		return Viewer{}, err
	}
	delete(m.tickets, d)
	m.views[id] = &viewerEntry{
		binding: ent.binding, nonce: nonce, secretDigest: digestOf(secret),
	}
	return Viewer{ID: id, Secret: secret, Until: ent.deadline}, nil
}

// View returns the fresh safe view of the live attempt for valid viewer
// credentials of that attempt.
func (m *Manager) View(id, secret string) (View, error) {
	if id == "" || secret == "" {
		return View{}, errViewerInvalid
	}
	now := m.clock.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return View{}, errClosed
	}
	m.purgeExpiredLocked(now)
	ent, ok := m.views[id]
	if !ok {
		m.mu.Unlock()
		return View{}, errViewerInvalid
	}
	want := digestOf(secret)
	if subtle.ConstantTimeCompare(ent.secretDigest[:], want[:]) != 1 {
		m.mu.Unlock()
		return View{}, errViewerInvalid
	}
	m.mu.Unlock()

	live, ok := m.authorizeEntry(&ent.binding, now)
	if !ok {
		m.dropViewer(id, ent)
		return View{}, errViewerInvalid
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return View{}, errClosed
	}
	now = m.clock.Now()
	if !now.Before(ent.deadline) {
		if m.views[id] == ent {
			delete(m.views, id)
		}
		m.mu.Unlock()
		return View{}, errViewerInvalid
	}
	if m.views[id] != ent {
		m.mu.Unlock()
		return View{}, errViewerInvalid
	}
	m.mu.Unlock()

	if !live.FrameUntil.IsZero() && !now.Before(live.FrameUntil) {
		live.DeviceLink = ""
		live.QRPNG = ""
		live.ControlCode = ""
	}
	return View{
		State:       live.State,
		Surface:     string(live.Surface),
		DeviceLink:  live.DeviceLink,
		QRPNG:       live.QRPNG,
		ControlCode: live.ControlCode,
		Nonce:       ent.nonce,
	}, nil
}

func (m *Manager) authorizeEntry(b *binding, now time.Time) (tara.LoginView, bool) {
	if !now.Before(b.deadline) || !now.Before(b.attemptDeadline) {
		return tara.LoginView{}, false
	}
	status, err := m.broker.Status(b.service)
	if err != nil || status.State != tara.StateLoggingIn {
		return tara.LoginView{}, false
	}
	if !offerPresent(status.Offers, b.offer) {
		return tara.LoginView{}, false
	}
	// Take the login snapshot before checking the store authorization, so a
	// credential revoked while the snapshot is read cannot receive it.
	view := m.broker.Login(b.service)
	if !activeView(view, b.attemptID, now) {
		return tara.LoginView{}, false
	}
	if view.Source != b.source || !offerMatchesView(b.offer, view) {
		return tara.LoginView{}, false
	}
	if view.StarterID != b.starterID || view.PinnedPersonID != b.personID {
		return tara.LoginView{}, false
	}
	if !view.Deadline.Equal(b.attemptDeadline) {
		return tara.LoginView{}, false
	}
	if b.offer.StoredPush && (view.PushRevision <= 0 || view.PushRevision != b.contactRevision) {
		return tara.LoginView{}, false
	}
	switch b.source {
	case tara.Owner:
	case tara.Agent:
		if status.Principal == nil || status.Principal.ID == "" || status.Principal.ID != b.principal {
			return tara.LoginView{}, false
		}
		if !m.agentAuthorized(b, b.principal) {
			return tara.LoginView{}, false
		}
	default:
		return tara.LoginView{}, false
	}
	if b.offer.StoredPush && !m.pushContactCurrent(b) {
		return tara.LoginView{}, false
	}
	return view, true
}

func activeView(view tara.LoginView, attemptID string, now time.Time) bool {
	if view.AttemptID == "" || view.AttemptID != attemptID {
		return false
	}
	if view.State != loginPending && view.State != loginVerifying {
		return false
	}
	if view.Deadline.IsZero() || !now.Before(view.Deadline) {
		return false
	}
	return true
}

// Invalidate forgets the ticket of one issued viewer URL, when it belongs to
// this manager's base origin and was not yet redeemed.
func (m *Manager) Invalidate(issuedURL string) {
	d, ok := ticketDigest(m.base, issuedURL)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	delete(m.tickets, d)
}

// Close forgets every live ticket and viewer credential.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.tickets = nil
	m.views = nil
	m.controllers = nil
}

func (m *Manager) purgeExpiredLocked(now time.Time) {
	for d, e := range m.tickets {
		if !now.Before(e.deadline) {
			delete(m.tickets, d)
		}
	}
	for id, e := range m.views {
		if !now.Before(e.deadline) {
			delete(m.views, id)
		}
	}
	for key, c := range m.controllers {
		if !c.attemptDeadline.IsZero() && !now.Before(c.attemptDeadline) {
			delete(m.controllers, key)
		} else if c.attemptDeadline.IsZero() && !c.deadline.IsZero() && !now.Before(c.deadline) {
			delete(m.controllers, key)
		}
	}
}

func (m *Manager) countAttemptLocked(service, attemptID string) int {
	n := 0
	for _, e := range m.tickets {
		if e.service == service && e.attemptID == attemptID {
			n++
		}
	}
	for _, e := range m.views {
		if e.service == service && e.attemptID == attemptID {
			n++
		}
	}
	return n
}

func (m *Manager) newViewIDLocked() (string, error) {
	for {
		id, err := randomText(viewIDBytes)
		if err != nil {
			return "", err
		}
		if id == "" {
			continue
		}
		if _, exists := m.views[id]; !exists {
			return id, nil
		}
	}
}

func (m *Manager) dropTicket(d [32]byte, ent *ticketEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tickets[d] == ent {
		delete(m.tickets, d)
	}
}

func (m *Manager) dropViewer(id string, ent *viewerEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.views[id] == ent {
		delete(m.views, id)
	}
}
