package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/internal/loginqr"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The login flow of one service: the connect page built from the service's
// effective offers, the POSTs that start and cancel an attempt, and the JSON
// the progress area polls. Nothing here starts a login by itself: a page load
// is a page load, and the owner is the only one who starts an attempt.

const (
	// loginBeginTool is the tool name of the audit row a started attempt
	// writes.
	loginBeginTool = "login-begin"

	// The login states the dashboard acts on. pending and verifying are the two
	// that are still in flight; done and failed are the ones that are over, and
	// a login that is over has nothing left to scan or to compare.
	loginPending     = "pending"
	loginVerifying   = "verifying"
	loginDone        = "done"
	loginStateFailed = "failed"

	// The hints of the progress area: what the owner has to do with the phone.
	smartIDHint  = "Scan with the Smart-ID app and confirm with PIN1"
	mobileIDHint = "Check that your phone shows the same code, then enter PIN1"

	// Refusals of a POST that does not say what the broker needs. They are
	// written by us and quote nothing the owner typed or saved.
	chooseMethodText      = "Choose a login method."
	attemptMissingText    = "No login attempt was named."
	contactFieldsText     = "Login details are set on the Login details page."
	loginSetupMissingText = "Set up the login details first."
	loginOfferSetupText   = "Set up login details"
	loginOfferPhoneSetup  = "Add the Mobile-ID phone"
	loginExpiredText      = "The login timed out. Start it again."
	smartIDCodeOfferLabel = "Smart-ID (code)"
	smartIDQROfferLabel   = "Smart-ID (QR code)"
	mobileIDOfferLabel    = "Mobile-ID"
	cardOfferLabel        = "Logs in by ID card"
	idCardHint            = "Confirm the login with your ID card and PIN1"

	// qrFailedText is what an attempt ends with when its picture cannot be
	// rendered. A pending answer with an empty picture would leave the owner
	// waiting for a code that never comes; the link itself is never shown.
	qrFailedText = "The QR code could not be drawn. Start the login again."

	// browserLoginHint is the owner's instruction while a browser-required
	// attempt is displayed on the connect page.
	browserLoginHint    = "Continue in the browser login window."
	browserHandoffError = "The browser login could not be opened. Start the login again."
)

// loginStatus is the JSON the progress area polls for. The device link is not
// in it: the link is the attempt's own secret, and the page only ever receives
// the rendered picture of it.
type loginStatus struct {
	AttemptID           string `json:"attempt_id"`
	State               string `json:"state"`
	QR                  string `json:"qr"`
	ControlCode         string `json:"control_code"`
	Error               string `json:"error"`
	FrameRemainingMS    int64  `json:"frame_remaining_ms"`
	DeadlineRemainingMS int64  `json:"deadline_remaining_ms"`
}

// loginOfferView is one effective offer the dashboard can render. A stored
// push whose saved details are missing is not a button but a link to the
// owner's setup page.
type loginOfferView struct {
	Binding         string
	Method          string
	Label           string
	NeedsSetup      bool
	SetupText       string
	BrowserRequired bool
	Card            bool
}

// serviceLoginPage is what service_login.html renders.
type serviceLoginPage struct {
	Name  string
	Title string

	// Offers are the supported effective offers of the service, in order.
	Offers []loginOfferView

	// Progress is true while an attempt is in flight: the page shows the
	// progress area and the cancel button instead of the forms.
	Progress            bool
	AttemptID           string
	DeadlineRemainingMS int64
	FrameRemainingMS    int64
	Hint                string
	// ShowQR and ShowControlCode say which parts of the progress area this
	// method fills in. Each element is rendered even while it is still empty:
	// the script fills it as soon as the portal has something to show.
	ShowQR          bool
	ShowControlCode bool
	ControlCode     string
	StatusURL       string
	// Error is the sentence shown above the forms when the attempt failed
	// before the owner was sent back here. It is the broker's own text, written
	// by us, and never a portal body.
	Error string
	// CardEligible is true when automatic ID card reconnect is eligible.
	CardEligible bool
	// CardMethod is true when the owner-only ID card method is offered.
	CardMethod bool
	// CardStopText and CardStopHint show a durable card suspension and the
	// unlock or set-pin instruction. Both are empty when not stopped.
	CardStopText string
	CardStopHint string
	// CardGlobalText and CardGlobalHint give the shared host lock reason.
	CardGlobalText string
	CardGlobalHint string
	// CardLastAt and CardLastText show the last fixed card login result.
	CardLastAt   string
	CardLastText string
	// CardPINStored, CardPINUsable, CardPINUnreadable and CardPINLegacy
	// describe the stored ID card PIN1 state without ever showing its value.
	CardPINStored     bool
	CardPINUsable     bool
	CardPINUnreadable bool
	CardPINLegacy     bool
}

// getServiceLogin shows the connect page of one service: the forms built from
// its effective offers, or the progress area of the attempt that is already
// under way.
func (d *Dashboard) getServiceLogin(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	view := d.broker.Login(st.Service)
	page := newServiceLoginPage(st, view, d.clock.Now(), d.loginOffers(st))
	pinInfo := d.cardPINInfo()
	page.CardPINStored = pinInfo.Present
	page.CardPINUsable = pinInfo.Usable
	page.CardPINUnreadable = pinInfo.Unreadable
	page.CardPINLegacy = pinInfo.Legacy
	d.render(w, r, http.StatusOK, "service_login", page)
}

// postServiceLogin starts one login from a selector alone. The saved contact
// details are read by the broker, never posted through this page; the removed
// raw contact fields are refused even when empty.
func (d *Dashboard) postServiceLogin(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}
	if hasContactFields(r.PostForm) {
		writeText(w, http.StatusBadRequest, contactFieldsText)
		return
	}
	if len(r.PostForm["method"]) > 1 || len(r.PostForm["binding"]) > 1 {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}
	method := tara.LoginMethod(r.PostFormValue("method"))
	binding := r.PostFormValue("binding")
	offer, found := chooseLoginOffer(d.loginOffers(st), binding, method)
	if !found {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}
	if offer.NeedsSetup {
		writeText(w, http.StatusBadRequest, loginSetupMissingText)
		return
	}
	if d.lock != nil && d.lock.Locked() {
		writeText(w, http.StatusConflict, store.LockedMessage)
		return
	}

	opt := tara.LoginOptions{Binding: offer.Binding, Method: method}
	if offer.Card {
		if d.lock != nil && d.lock.Locked() {
			writeText(w, http.StatusConflict, store.LockedMessage)
			return
		}
		pin, present, msg := cardPINFromForm(r)
		if msg != "" {
			writeText(w, http.StatusBadRequest, msg)
			return
		}
		if pin != "" {
			opt.CardPIN = pin
		} else if present && !d.cardPINInfo().Usable {
			writeText(w, http.StatusBadRequest, cardPINRequiredText)
			return
		} else if !present && !d.cardPINInfo().Usable {
			writeText(w, http.StatusBadRequest, cardPINRequiredText)
			return
		}
	} else if _, present := r.PostForm["card_pin"]; present {
		writeText(w, http.StatusBadRequest, cardPINNotAccepted)
		return
	}
	attemptID, err := d.broker.BeginLogin(st.Service, opt)
	d.auditLoginBegin(st.Service, err)
	browserURL := ""
	if err == nil && offer.BrowserRequired {
		issued, issueErr := d.issueOwnerBrowserURL(st.Service, attemptID)
		if issueErr != nil {
			d.broker.CancelAttempt(st.Service, attemptID)
			if r.Header.Get("Accept") == "application/json" {
				writeText(w, http.StatusInternalServerError, browserHandoffError)
				return
			}
			d.flashCode(r, tara.CodeUpstream)
			redirect(w, loginPagePath(st.Service))
			return
		}
		browserURL = issued
	}
	// The services dialog stays on the page. Bind it to the attempt this
	// POST started, even if another tab immediately replaces it.
	if r.Header.Get("Accept") == "application/json" {
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		d.writeJSON(w, http.StatusOK, struct {
			AttemptID           string `json:"attempt_id"`
			StatusURL           string `json:"status_url"`
			DeadlineRemainingMS int64  `json:"deadline_remaining_ms"`
			BrowserRequired     bool   `json:"browser_required,omitempty"`
			BrowserURL          string `json:"browser_url,omitempty"`
		}{attemptID, loginStatusPath(st.Service, attemptID), tara.LoginTimeout.Milliseconds(),
			offer.BrowserRequired, browserURL})
		return
	}
	if err != nil {
		d.flashCode(r, tara.CodeOf(err))
		redirect(w, loginPagePath(st.Service))
		return
	}
	if offer.BrowserRequired {
		target, ok := liveTicketURL(browserURL)
		if !ok {
			d.broker.CancelAttempt(st.Service, attemptID)
			d.flashCode(r, tara.CodeUpstream)
			redirect(w, loginPagePath(st.Service))
			return
		}
		// The issued URL names the canonical live origin; redirecting to it
		// keeps the viewer on the origin the claim handler requires even when
		// this dashboard request arrived through another allowed host.
		redirect(w, target)
		return
	}
	redirect(w, loginPagePath(st.Service))
}

// ownerLiveIssuer is the owner ticket issuer of the shared live page. The real
// *liveqr.Manager implements it; pass-through test viewers need not.
type ownerLiveIssuer interface {
	IssueOwner(service, attemptID string) (string, error)
}

// issueOwnerBrowserURL mints one scoped owner live URL for a browser-required
// dashboard attempt. Failures are fixed and never quote a ticket or launch value.
func (d *Dashboard) issueOwnerBrowserURL(service, attemptID string) (string, error) {
	if d.live == nil || service == "" || attemptID == "" {
		return "", errors.New("live viewer is not available")
	}
	underlying := d.live
	if cfg, ok := underlying.(*liveFrameConfig); ok && cfg.liveViewer != nil {
		underlying = cfg.liveViewer
	}
	issuer, ok := underlying.(ownerLiveIssuer)
	if !ok {
		return "", errors.New("live viewer is not available")
	}
	issued, err := issuer.IssueOwner(service, attemptID)
	if err != nil || issued == "" {
		return "", errors.New("live viewer is not available")
	}
	return issued, nil
}

// liveTicketURL validates an issued canonical live URL, returning it unchanged
// and refusing non-HTTP schemes, credentials, query, fragment and multi-segment
// ticket values.
func liveTicketURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" ||
		u.RawPath != "" || u.Opaque != "" {
		return "", false
	}
	const prefix = "/live/"
	if !strings.HasPrefix(u.Path, prefix) {
		return "", false
	}
	ticket := strings.TrimPrefix(u.Path, prefix)
	if ticket == "" || strings.ContainsAny(ticket, "/?#") {
		return "", false
	}
	return raw, true
}

// hasContactFields reports whether a submitted form still carries one of the
// removed raw contact fields, even when its value is empty.
func hasContactFields(form url.Values) bool {
	for _, key := range []string{"phone", "id_code"} {
		if _, present := form[key]; present {
			return true
		}
	}
	return false
}

// chooseLoginOffer resolves one submitted selector against the rendered offers.
func chooseLoginOffer(offers []loginOfferView, binding string, method tara.LoginMethod) (loginOfferView, bool) {
	var matches []loginOfferView
	for _, offer := range offers {
		if offer.Method != string(method) {
			continue
		}
		if binding != "" && offer.Binding != binding {
			continue
		}
		matches = append(matches, offer)
	}
	if len(matches) != 1 {
		return loginOfferView{}, false
	}
	return matches[0], true
}

// postServiceLoginCancel abandons one exact attempt of one service and goes
// back to the services page. An old tab's attempt id cannot cancel a
// replacement attempt.
func (d *Dashboard) postServiceLoginCancel(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		writeText(w, http.StatusBadRequest, attemptMissingText)
		return
	}
	values := r.PostForm["attempt_id"]
	if len(values) != 1 || values[0] == "" {
		writeText(w, http.StatusBadRequest, attemptMissingText)
		return
	}
	d.broker.CancelAttempt(st.Service, values[0])
	redirect(w, "/")
}

// getServiceLoginStatus answers what became of one exact attempt: the state,
// the rendered picture of the current device link or provider frame, the
// comparison code, and our own sentence when it failed. A different attempt
// id gets an empty state and never sees the replacement's credentials.
func (d *Dashboard) getServiceLoginStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	values := r.URL.Query()["attempt_id"]
	if len(values) != 1 || values[0] == "" {
		writeText(w, http.StatusBadRequest, attemptMissingText)
		return
	}
	attemptID := values[0]

	view := d.broker.Login(st.Service)
	out := loginStatus{AttemptID: attemptID}
	if view.AttemptID != attemptID {
		d.writeJSON(w, http.StatusOK, out)
		return
	}
	if view.State == loginDone || view.State == loginStateFailed {
		out.State = view.State
		out.Error = view.Error
		d.writeJSON(w, http.StatusOK, out)
		return
	}
	now := d.clock.Now()
	if loginExpired(view, now) {
		out.State = loginStateFailed
		out.Error = loginExpiredText
		d.writeJSON(w, http.StatusOK, out)
		return
	}

	out.State = view.State
	out.DeadlineRemainingMS = remainingMS(view.Deadline, now)
	frameExpired := frameExpired(view, now)
	if !frameExpired {
		out.FrameRemainingMS = remainingMS(view.FrameUntil, now)
	}
	if view.Surface == authn.SurfaceWidget || view.Surface == authn.SurfaceRedirect {
		// The browser page owns its prompt and comparison; no broker code or
		// fake QR picture is projected into the dashboard status.
		d.writeJSON(w, http.StatusOK, out)
		return
	}
	switch view.Method {
	case tara.LoginMobileID, tara.LoginSmartIDCode:
		if !frameExpired {
			out.ControlCode = view.ControlCode
		}
	default:
		if !frameExpired && (view.DeviceLink != "" || view.QRPNG != "") {
			qr, err := renderLoginPicture(view.DeviceLink, view.QRPNG)
			if err != nil {
				// The link is the attempt's secret: it is not in the log either.
				d.logger.Error("dashboard: cannot render a login picture", "service", st.Service)
				out = loginStatus{AttemptID: attemptID, State: loginStateFailed, Error: qrFailedText}
			} else {
				out.QR = qr
			}
		}
	}
	d.writeJSON(w, http.StatusOK, out)
}

// loginService reads the service the request names. A name the broker does not
// know is a 404: there is no such page and nothing to start. Any other failure
// is shown as its code, and the page is rendered without the service's own
// details, because a status that cannot be read is not a service that is gone.
func (d *Dashboard) loginService(w http.ResponseWriter, r *http.Request) (tara.Status, bool) {
	name := r.PathValue("name")
	st, err := d.broker.Status(name)
	if err == nil {
		return st, true
	}
	code := tara.CodeOf(err)
	if code == tara.CodeBadRequest {
		writeText(w, http.StatusNotFound, notFoundText)
		return tara.Status{}, false
	}
	d.logger.Error("dashboard: cannot read the status of a service", "service", name, "code", string(code))
	d.flashCode(r, code)
	return tara.Status{Service: name}, true
}

func isSmartIDQR(offer authn.Offer) bool {
	return !offer.LocalCard && offer.Method == tara.LoginSmartIDQR && offer.Input == authn.InputNone &&
		(offer.Surface == authn.SurfaceQRLink || offer.Surface == authn.SurfaceQRPNG)
}

// isStoredSmartIDPush reports a classic Smart-ID push to the stored personal
// code whose comparison code the owner checks on the phone.
func isStoredSmartIDPush(offer authn.Offer) bool {
	return !offer.LocalCard && offer.Method == tara.LoginSmartIDCode && offer.StoredPush &&
		offer.Input == authn.InputPersonalCode && offer.Surface == authn.SurfaceCompare
}

// isLocalCardOffer reports the one well-formed owner-only ID card offer.
func isLocalCardOffer(offer authn.Offer) bool {
	return offer.LocalCard && offer.Method == authn.MethodIDCard &&
		offer.Input == authn.InputNone && offer.Surface == authn.SurfaceNone
}

// hasLocalCardOffer reports whether any offer is the well-formed local card.
func hasLocalCardOffer(offers []authn.Offer) bool {
	for _, offer := range offers {
		if isLocalCardOffer(offer) {
			return true
		}
	}
	return false
}

// isBrowserLoginOffer reports whether an offer must be completed on the
// shared browser live page with an owner URL.
func isBrowserLoginOffer(offer authn.Offer) bool {
	if offer.LocalCard {
		return false
	}
	return offer.Surface == authn.SurfaceWidget || offer.Surface == authn.SurfaceRedirect
}

// browserLoginLabel names a browser-required offer without echoing a contact
// value or a portal-specific brand.
func browserLoginLabel(offer authn.Offer) string {
	if len(offer.Choices) > 0 {
		return "Choose a login method in the browser"
	}
	switch offer.Method {
	case tara.LoginSmartIDCode:
		return "Smart-ID in browser"
	case tara.LoginMobileID:
		return "Mobile-ID in browser"
	case tara.LoginIDCard:
		return "ID card in browser"
	default:
		return "Log in in browser"
	}
}

// loginOffers maps a service's effective offers to the ones this page can
// render: QR links, stored pushes through saved details, browser-required
// handoffs and the owner-only ID card method. Malformed offers stay hidden, and
// no offer ever renders a contact input.
func (d *Dashboard) loginOffers(st tara.Status) []loginOfferView {
	contact := store.OwnerContact{}
	if d.store != nil {
		if got, err := d.store.OwnerContact(); err == nil {
			contact = got
		}
	}
	var out []loginOfferView
	for _, offer := range st.Offers {
		if isLocalCardOffer(offer) {
			out = append(out, loginOfferView{
				Binding: offer.Binding,
				Method:  string(offer.Method),
				Label:   cardOfferLabel,
				Card:    true,
			})
			continue
		}
		if offer.LocalCard {
			continue
		}
		if isBrowserLoginOffer(offer) {
			switch offer.Method {
			case tara.LoginSmartIDCode, tara.LoginMobileID, tara.LoginIDCard:
				out = append(out, loginOfferView{
					Binding:         offer.Binding,
					Method:          string(offer.Method),
					Label:           browserLoginLabel(offer),
					BrowserRequired: true,
				})
			}
			continue
		}
		switch offer.Method {
		case tara.LoginSmartIDQR:
			if !isSmartIDQR(offer) {
				continue
			}
			out = append(out, loginOfferView{
				Binding: offer.Binding,
				Method:  string(offer.Method),
				Label:   smartIDQROfferLabel,
			})
		case tara.LoginSmartIDCode:
			if !offer.StoredPush || offer.Surface != authn.SurfaceCompare ||
				offer.Input != authn.InputPersonalCode {
				continue
			}
			view := loginOfferView{
				Binding: offer.Binding,
				Method:  string(offer.Method),
				Label:   smartIDCodeOfferLabel,
			}
			if contact.IDCode == "" {
				view.NeedsSetup = true
				view.SetupText = loginOfferSetupText
			}
			out = append(out, view)
		case tara.LoginMobileID:
			if !offer.StoredPush || offer.Surface != authn.SurfaceCompare ||
				offer.Input != authn.InputPhoneAndCode {
				continue
			}
			view := loginOfferView{
				Binding: offer.Binding,
				Method:  string(offer.Method),
				Label:   mobileIDOfferLabel,
			}
			switch {
			case contact.IDCode == "":
				view.NeedsSetup = true
				view.SetupText = loginOfferSetupText
			case contact.Phone == "":
				view.NeedsSetup = true
				view.SetupText = loginOfferPhoneSetup
			}
			out = append(out, view)
		}
	}
	return out
}

// auditLoginBegin records one started attempt. The row names the tool and the
// service; what the owner typed at the login is not audit data and never
// reaches the store.
func (d *Dashboard) auditLoginBegin(service string, beginErr error) {
	outcome := "ok"
	if beginErr != nil {
		outcome = string(tara.CodeOf(beginErr))
	}
	err := d.store.AuditEvent(store.AuditRow{
		At:      d.clock.Now().Unix(),
		Kind:    "admin",
		Agent:   adminAgent,
		Service: service,
		Tool:    loginBeginTool,
		Outcome: outcome,
	})
	if err != nil {
		d.logger.Error("dashboard: cannot write the audit row", "tool", loginBeginTool, "error", err)
	}
}

// renderLoginPicture renders one login picture through the shared loginqr
// helper. It returns "" when there is no picture, and never returns the device
// link itself.
func renderLoginPicture(deviceLink, base64PNG string) (string, error) {
	if deviceLink == "" && base64PNG == "" {
		return "", nil
	}
	return loginqr.Image(deviceLink, base64PNG)
}

// loginExpired reports whether an attempt's deadline has passed.
func loginExpired(view tara.LoginView, now time.Time) bool {
	return !view.Deadline.IsZero() && !now.Before(view.Deadline)
}

// frameExpired reports whether the current frame's lifetime has passed.
func frameExpired(view tara.LoginView, now time.Time) bool {
	return !view.FrameUntil.IsZero() && !now.Before(view.FrameUntil)
}

// remainingMS returns how many milliseconds are left until until, or zero when
// the lifetime is unset or already over.
func remainingMS(until, now time.Time) int64 {
	if until.IsZero() {
		return 0
	}
	left := until.Sub(now)
	if left <= 0 {
		return 0
	}
	return left.Milliseconds()
}

// newServiceLoginPage turns a status and a login view into the page. Only the
// two states of an attempt in flight show the progress area: a finished,
// failed or expired attempt means the owner may start another one.
func newServiceLoginPage(st tara.Status, view tara.LoginView, now time.Time, offers []loginOfferView) serviceLoginPage {
	p := serviceLoginPage{
		Name: st.Service, Title: st.Title, Offers: offers,
		CardEligible: st.CardEligible,
	}
	if st.CardLocked && st.CardAvailable {
		p.CardGlobalText, p.CardGlobalHint = cardGlobalLockWarning()
	}
	if st.CardLastResult != "" && !st.CardLastAt.IsZero() {
		p.CardLastAt = localTimeText(st.CardLastAt)
		p.CardLastText = cardLastResultText(st.CardLastResult)
	}
	for _, offer := range offers {
		if offer.Method == string(tara.LoginIDCard) {
			p.CardMethod = true
		}
	}
	if st.CardStop != "" {
		p.CardStopText, p.CardStopHint = cardStopWarning(st.CardStop)
	}
	if view.State == loginStateFailed {
		// The attempt ended while the progress page was polling. The owner gets
		// the forms again and the reason above them; a failure nobody can read
		// is a failure the owner repeats.
		p.Error = view.Error
		return p
	}
	if view.State != loginPending && view.State != loginVerifying {
		return p
	}
	if loginExpired(view, now) {
		p.Error = loginExpiredText
		return p
	}
	if view.AttemptID == "" {
		return p
	}
	p.Progress = true
	p.AttemptID = view.AttemptID
	p.StatusURL = loginStatusPath(st.Service, view.AttemptID)
	p.DeadlineRemainingMS = remainingMS(view.Deadline, now)
	expiredFrame := frameExpired(view, now)
	if !expiredFrame {
		p.FrameRemainingMS = remainingMS(view.FrameUntil, now)
	}
	if view.Surface == authn.SurfaceWidget || view.Surface == authn.SurfaceRedirect {
		p.Hint = browserLoginHint
		return p
	}
	switch view.Method {
	case tara.LoginMobileID, tara.LoginSmartIDCode:
		p.Hint = mobileIDHint
		if !expiredFrame {
			p.ControlCode = view.ControlCode
		}
		p.ShowControlCode = true
	case tara.LoginIDCard:
		p.Hint = idCardHint
	default:
		p.Hint = smartIDHint
		p.ShowQR = true
	}
	return p
}

// loginPagePath is the connect page of a service. The name came from the
// broker, and it is escaped all the same: the path is built, not trusted.
func loginPagePath(service string) string {
	return "/services/" + url.PathEscape(service) + "/login"
}

// loginStatusPath is the status the progress area polls for one exact attempt.
func loginStatusPath(service, attemptID string) string {
	return loginPagePath(service) + "/status?attempt_id=" + url.QueryEscape(attemptID)
}

// writeJSON answers one JSON value. It is encoded before the status line goes
// out, so that a value that cannot be encoded is an empty 500 and not half a
// document.
func (d *Dashboard) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		d.logger.Error("dashboard: cannot encode a JSON answer")
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		d.logger.Error("dashboard: cannot write a JSON answer")
	}
}
