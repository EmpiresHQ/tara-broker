// Package dokobit implements the Dokobit authentication provider
// (docs/plan/contracts.md section 6). It drives the embedded browser flow
// through Runtime.Browser and PortalIO only: Go never contacts id.dokobit.com.
package dokobit

import (
	"errors"
	"net/url"
	"strings"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// providerID is the stable provider identifier every Dokobit binding uses.
const providerID = "dokobit"

// Value bounds of the declarations a portal supplies and of the opaque values
// an attempt carries.
const (
	maxOpaqueBytes   = 4096
	maxRouteKeyBytes = 128
	maxFieldBytes    = 64
	maxLocaleBytes   = 32
	maxOriginBytes   = 512
	maxPathBytes     = 2048
)

// The fixed failures of the Dokobit provider. Every message is written here:
// no portal text, token, session, code, phone or link ever stands in one.
var (
	errNoContext        = errors.New("dokobit: operation without a context")
	errNoRuntime        = errors.New("dokobit: the attempt has no runtime")
	errNoPortalIO       = errors.New("dokobit: the portal has no portal IO")
	errForeignOffer     = errors.New("dokobit: the offer is not this binding's")
	errBadOffer         = errors.New("dokobit: the offer is not the verified classic widget")
	errBadConfig        = errors.New("dokobit: the portal configuration is incomplete")
	errNoSessionToken   = errors.New("dokobit: the mint answer has no session token")
	errBadStart         = errors.New("dokobit: the start is not for the embedded widget")
	errNoState          = errors.New("dokobit: the attempt has no browser state")
	errNoEntropy        = errors.New("dokobit: could not create the browser state")
	errBadBrowserResult = errors.New("dokobit: the browser result is not the one return token")
	errBadProof         = errors.New("dokobit: the proof is not one return token")
)

// provider is one portal's immutable embedded binding: its key, its copied
// configuration, the verified methods it may offer and its normalised frame
// origin. It holds no state between attempts.
type provider struct {
	key         string
	cfg         Portal
	frameOrigin string
	methods     []authn.Method
	valid       bool
}

var _ authn.Provider = provider{}

func (p provider) ID() string { return providerID }

// Offers lists what this tenant has verified for the embedded widget: classic
// Smart-ID alone, with the provider page owning both the input and the
// comparison. QR is off, Mobile-ID and the card are unmeasured, and a manual
// browser entry advertises no stored push.
func (p provider) Offers() []authn.Offer {
	if !p.valid || len(p.methods) == 0 {
		return nil
	}
	offers := make([]authn.Offer, 0, len(p.methods))
	for _, m := range p.methods {
		offers = append(offers, authn.Offer{
			Binding:  p.key,
			Provider: providerID,
			Method:   m,
			Input:    authn.InputWidget,
			Surface:  authn.SurfaceWidget,
		})
	}
	return offers
}

func (p provider) configError() error {
	if !p.valid {
		return errBadConfig
	}
	return nil
}

// offerError checks the selected offer before any operation: another portal's
// offer and any shape the verified classic widget does not declare are refused
// without touching the runtime.
func (p provider) offerError(o authn.Offer) error {
	if o.Binding != p.key || o.Provider != providerID {
		return errForeignOffer
	}
	if o.Method != authn.MethodSmartIDCode || o.Input != authn.InputWidget ||
		o.Surface != authn.SurfaceWidget || o.StoredPush || o.LocalCard || len(o.Choices) != 0 {
		return errBadOffer
	}
	return nil
}

// verifiedMethods keeps only the methods T1 proved for the embedded widget, in
// the order the portal declared them, without duplicates. Unverified choices
// are absent, never guessed.
func verifiedMethods(methods []authn.Method) []authn.Method {
	seen := false
	var out []authn.Method
	for _, m := range methods {
		if m != authn.MethodSmartIDCode || seen {
			continue
		}
		seen = true
		out = append(out, m)
	}
	return out
}

// configFieldsValid checks every string a portal supplies apart from the frame
// origin, whose canonical form is checked separately.
func configFieldsValid(key string, cfg Portal) bool {
	if !validRouteKey(key) || !validRouteKey(cfg.Mint) || !validRouteKey(cfg.Finish) || cfg.Mint == cfg.Finish {
		return false
	}
	if !validFieldName(cfg.ReturnField) || !validLocale(cfg.Locale) || !validFramePath(cfg.FramePath) {
		return false
	}
	return cfg.Check != nil
}

// validOpaque reports whether s is a bounded, non-empty, printable ASCII
// opaque value: a session token, a return token, a challenge or a state.
func validOpaque(s string) bool {
	if s == "" || len(s) > maxOpaqueBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func validRouteKey(s string) bool {
	if s == "" || len(s) > maxRouteKeyBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validFieldName accepts one plain JSON field name that cannot collide with
// the fixed locale field of the finish body.
func validFieldName(s string) bool {
	if s == "" || len(s) > maxFieldBytes || s == "locale" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		digit := c >= '0' && c <= '9'
		if i == 0 && !letter {
			return false
		}
		if !letter && !digit {
			return false
		}
	}
	return true
}

func validLocale(s string) bool {
	if s == "" || len(s) > maxLocaleBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// validFramePath accepts one exact absolute wrapper path without a query,
// fragment, escape, traversal or control byte.
func validFramePath(p string) bool {
	if p == "" || len(p) > maxPathBytes || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	if strings.ContainsAny(p, `?#\%@:`) || strings.Contains(p, "//") {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] <= 0x20 || p[i] == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// canonicalFrameOrigin parses one exact HTTPS origin for the separately
// deployed wrapper: no path, query, fragment, userinfo or non-default port.
// It returns the canonical lower-case origin so the launch and the provider
// rule carry the same value without guessing an alias.
func canonicalFrameOrigin(raw string) (string, bool) {
	if raw == "" || len(raw) > maxOriginBytes || strings.TrimSpace(raw) != raw {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return "", false
		}
	}
	if strings.ContainsAny(raw, `*?\#`) || !strings.HasPrefix(raw, "https://") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" {
		return "", false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" {
		return "", false
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasSuffix(host, ".") || strings.Contains(host, "..") || strings.HasPrefix(host, ".") {
		return "", false
	}
	if strings.Contains(host, ":") {
		for i := 0; i < len(host); i++ {
			c := host[i]
			switch {
			case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c == ':', c == '.':
			default:
				return "", false
			}
		}
		host = "[" + host + "]"
	} else {
		for _, label := range strings.Split(host, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", false
			}
			for i := 0; i < len(label); i++ {
				c := label[i]
				if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
					return "", false
				}
			}
		}
	}
	return "https://" + host, true
}
