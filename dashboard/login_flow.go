package dashboard

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/skip2/go-qrcode"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The login flow of one service: the connect page with its two forms, the
// POSTs that start and cancel an attempt, and the JSON the progress area
// polls. Nothing here starts a login by itself: a page load is a page load, and
// the owner is the only one who starts an attempt.

const (
	// qrSize is the side of the QR image in pixels: big enough for a phone held
	// at arm's length.
	qrSize = 320
	// qrPrefix makes the QR image a data: URL. The page then needs no second
	// request for it, and the content security policy may keep img-src at
	// 'self' data:.
	qrPrefix = "data:image/png;base64,"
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
	// written by us and quote nothing the owner typed.
	chooseMethodText  = "Choose a login method."
	mobileIDNeedsText = "Mobile-ID needs a phone number and an identity code."

	// qrFailedText is what an attempt ends with when its device link cannot be
	// drawn. A pending answer with an empty picture would leave the owner
	// waiting for a code that never comes; the link itself is never shown.
	qrFailedText = "The QR code could not be drawn. Start the login again."
)

// loginStatus is the JSON the progress area polls for. The device link is not
// in it: the link is the attempt's own secret, and the page only ever receives
// the picture of it.
type loginStatus struct {
	State       string `json:"state"`
	QR          string `json:"qr"`
	ControlCode string `json:"control_code"`
	Error       string `json:"error"`
}

// serviceLoginPage is what service_login.html renders.
type serviceLoginPage struct {
	Name  string
	Title string

	// Progress is true while an attempt is in flight: the page shows the
	// progress area and the cancel button instead of the forms.
	Progress bool
	Hint     string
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
}

// getServiceLogin shows the connect page of one service: both forms, or the
// progress area of the attempt that is already under way.
func (d *Dashboard) getServiceLogin(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	d.render(w, r, http.StatusOK, "service_login", newServiceLoginPage(st, d.broker.Login(st.Service)))
}

// postServiceLogin starts one login. The two Mobile-ID fields are handed to the
// broker and to nothing else: they are not audited, not logged and not stored,
// which is why nothing here passes them on.
func (d *Dashboard) postServiceLogin(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}

	opt := tara.LoginOptions{Method: tara.LoginMethod(r.PostFormValue("method"))}
	switch opt.Method {
	case tara.LoginSmartIDQR:
		// The Smart-ID app finds the attempt through the code, so there is
		// nothing else to ask the owner for.
	case tara.LoginMobileID:
		opt.Phone = r.PostFormValue("phone")
		opt.IDCode = r.PostFormValue("id_code")
		if opt.Phone == "" || opt.IDCode == "" {
			writeText(w, http.StatusBadRequest, mobileIDNeedsText)
			return
		}
	default:
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}

	_, err := d.broker.BeginLogin(st.Service, opt)
	if err != nil {
		d.flashCode(r, tara.CodeOf(err))
	}
	d.auditLoginBegin(st.Service, err)
	redirect(w, loginPagePath(st.Service))
}

// postServiceLoginCancel abandons the attempt of one service and goes back to
// the services page, where the connect link is again.
func (d *Dashboard) postServiceLoginCancel(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}
	d.broker.CancelLogin(st.Service)
	redirect(w, "/")
}

// getServiceLoginStatus answers what became of the attempt: the state, the QR
// image of the current device link, the Mobile-ID control code, and our own
// sentence when it failed.
func (d *Dashboard) getServiceLoginStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := d.loginService(w, r)
	if !ok {
		return
	}

	view := d.broker.Login(st.Service)

	// A login that is over keeps no credentials: there is nothing left to scan
	// and nothing left to compare, and whatever the attempt left behind is a
	// code for an attempt that no longer exists. The state and our sentence are
	// answered; the QR image and the control code are not, and a stale link that
	// cannot even be drawn must not turn a finished login into a failure.
	out := loginStatus{State: view.State, Error: view.Error}
	if view.State != loginDone && view.State != loginStateFailed {
		out.ControlCode = view.ControlCode
		if view.DeviceLink != "" {
			qr, err := qrDataURL(view.DeviceLink)
			if err != nil {
				// The link is the attempt's secret: it is not in the log either.
				d.logger.Error("dashboard: cannot render a device link as a QR image", "service", st.Service)
				out = loginStatus{State: loginStateFailed, Error: qrFailedText}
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

// newServiceLoginPage turns a status and a login view into the page. Only the
// two states of an attempt in flight show the progress area: a finished or
// failed attempt means the owner may start another one.
func newServiceLoginPage(st tara.Status, view tara.LoginView) serviceLoginPage {
	p := serviceLoginPage{Name: st.Service, Title: st.Title}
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
	p.Progress = true
	p.StatusURL = loginStatusPath(st.Service)
	switch view.Method {
	case tara.LoginMobileID:
		p.Hint = mobileIDHint
		p.ControlCode = view.ControlCode
		p.ShowControlCode = true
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

// loginStatusPath is the status the progress area polls.
func loginStatusPath(service string) string {
	return loginPagePath(service) + "/status"
}

// qrDataURL renders a device link as the QR image the page shows.
func qrDataURL(link string) (string, error) {
	image, err := qrcode.Encode(link, qrcode.Medium, qrSize)
	if err != nil {
		return "", err
	}
	return qrPrefix + base64.StdEncoding.EncodeToString(image), nil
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
