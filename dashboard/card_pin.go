package dashboard

import (
	"net/http"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	cardPINRequiredText   = "Enter the ID card PIN1."
	cardPINInvalidText    = "PIN1 must be 4 to 12 digits."
	cardPINNotAccepted    = "The ID card PIN1 is not accepted for this login."
	cardPINNoWaitingText  = "No portal is waiting for a login."
	cardPINNotWaitingText = "This portal is not waiting for a login."
)

type cardPINKey interface {
	EncryptCardPIN(pin []byte) (string, error)
	DecryptCardPIN(ciphertext string) ([]byte, error)
}

type cardPINInfo struct {
	Present    bool
	Usable     bool
	Unreadable bool
	Legacy     bool
}

func (d *Dashboard) cardPINKey() cardPINKey {
	if k, ok := d.lock.(cardPINKey); ok {
		return k
	}
	if d.localKeys != nil {
		return d.localKeys
	}
	return nil
}

func (d *Dashboard) cardPINInfo() cardPINInfo {
	var info cardPINInfo
	ciphertext, present, err := d.store.CardPIN()
	if err != nil {
		d.logger.Error("dashboard: cannot read the card PIN state")
	} else {
		info.Present = present
		if present && (d.lock == nil || !d.lock.Locked()) {
			key := d.cardPINKey()
			if key == nil {
				info.Unreadable = true
			} else {
				plain, derr := key.DecryptCardPIN(ciphertext)
				if derr == nil && validPINText(string(plain)) {
					info.Usable = true
				} else {
					info.Unreadable = true
				}
				clearPINBytes(plain)
			}
		}
	}
	legacy, lerr := d.store.LegacyCardPINPresent()
	if lerr != nil {
		d.logger.Error("dashboard: cannot check the old card PIN file")
	} else {
		info.Legacy = legacy
	}
	return info
}

func validPINText(pin string) bool {
	if len(pin) < 4 || len(pin) > 12 {
		return false
	}
	for i := 0; i < len(pin); i++ {
		if pin[i] < '0' || pin[i] > '9' {
			return false
		}
	}
	return true
}

func clearPINBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// postCardPINDelete removes the stored encrypted ID card PIN1.
func (d *Dashboard) postCardPINDelete(w http.ResponseWriter, r *http.Request) {
	if err := d.store.DeleteCardPIN(); err != nil {
		d.logger.Error("dashboard: cannot delete the stored card PIN")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	redirect(w, "/")
}

// postCardPINReplace starts an owner card login with a newly entered PIN. The
// PIN is stored only if that whole login succeeds.
func (d *Dashboard) postCardPINReplace(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}
	pinText := r.PostFormValue("card_pin")
	if !validPINText(pinText) {
		writeText(w, http.StatusBadRequest, cardPINInvalidText)
		return
	}
	name := r.PostFormValue("service")
	var st tara.Status
	var ok bool
	if name != "" {
		st, ok = d.cardPINService(w, r, name)
	} else {
		st, ok = d.firstCardPINService(w, r)
	}
	if !ok {
		return
	}
	offer, found := cardPINOffer(st)
	if !found {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return
	}
	if d.lock != nil && d.lock.Locked() {
		writeText(w, http.StatusConflict, store.LockedMessage)
		return
	}
	opt := tara.LoginOptions{Binding: offer.Binding, Method: tara.LoginIDCard, CardPIN: pinText}
	attemptID, err := d.broker.BeginLogin(st.Service, opt)
	d.auditLoginBegin(st.Service, err)
	if err != nil || attemptID == "" {
		d.flashCode(r, tara.CodeOf(err))
		redirect(w, "/")
		return
	}
	redirect(w, loginPagePath(st.Service))
}

func (d *Dashboard) cardPINService(w http.ResponseWriter, r *http.Request, name string) (tara.Status, bool) {
	st, err := d.broker.Status(name)
	if err != nil {
		if tara.CodeOf(err) == tara.CodeBadRequest {
			writeText(w, http.StatusNotFound, notFoundText)
			return tara.Status{}, false
		}
		d.logger.Error("dashboard: cannot read the status of a service", "service", name, "code", string(tara.CodeOf(err)))
		d.flashCode(r, tara.CodeOf(err))
		redirect(w, "/")
		return tara.Status{}, false
	}
	if _, found := cardPINOffer(st); !found {
		writeText(w, http.StatusBadRequest, chooseMethodText)
		return tara.Status{}, false
	}
	if st.State != tara.StateNotConnected {
		writeText(w, http.StatusConflict, cardPINNotWaitingText)
		return tara.Status{}, false
	}
	return st, true
}

func (d *Dashboard) firstCardPINService(w http.ResponseWriter, r *http.Request) (tara.Status, bool) {
	for _, st := range d.broker.Statuses() {
		if st.State != tara.StateNotConnected {
			continue
		}
		if _, found := cardPINOffer(st); found {
			return st, true
		}
	}
	writeText(w, http.StatusBadRequest, cardPINNoWaitingText)
	return tara.Status{}, false
}

func cardPINOffer(st tara.Status) (loginOfferView, bool) {
	for _, o := range st.Offers {
		if !isLocalCardOffer(o) {
			continue
		}
		return loginOfferView{Binding: o.Binding, Method: string(o.Method), Label: cardOfferLabel, Card: true}, true
	}
	return loginOfferView{}, false
}

func (d *Dashboard) cardPINServices() []string {
	var out []string
	seen := make(map[string]bool)
	for _, st := range d.broker.Statuses() {
		if seen[st.Service] || st.State != tara.StateNotConnected {
			continue
		}
		if _, ok := cardPINOffer(st); ok {
			seen[st.Service] = true
			out = append(out, st.Service)
		}
	}
	return out
}

// validCardPINForm checks the submitted PIN field. The returned message is
// fixed and never quotes the submitted value.
func cardPINFromForm(r *http.Request) (pin string, present bool, msg string) {
	values, exists := r.PostForm["card_pin"]
	if !exists {
		return "", false, ""
	}
	if len(values) != 1 {
		return "", true, cardPINInvalidText
	}
	value := values[0]
	if value == "" {
		return "", true, ""
	}
	if !validPINText(value) {
		return "", true, cardPINInvalidText
	}
	return value, true, ""
}
