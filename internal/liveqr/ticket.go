package liveqr

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	maxEntries       = 1024
	maxPerAttempt    = 16
	ticketTTL        = 5 * time.Minute
	ticketBytes      = 32
	viewerSecretSize = 32
	viewIDBytes      = 16
	nonceBytes       = 32
)

var (
	errClosed        = errors.New("live viewer is closed")
	errTicketInvalid = errors.New("live viewer ticket is invalid")
	errViewerInvalid = errors.New("live viewer credentials are invalid")
	errLimit         = errors.New("live viewer limit reached")
	errBaseInvalid   = errors.New("live viewer base is invalid")
	errNotConfigured = errors.New("live viewer is not configured")
)

// binding is what every ticket and viewer credential is bound to: one live
// attempt, its offer, source, starter, issuer, pinned person and deadline.
type binding struct {
	service         string
	attemptID       string
	source          tara.LoginSource
	starterID       int64
	issuerID        int64
	personID        int64
	principal       string
	offer           authn.Offer
	contactCode     string
	contactRevision int64
	attemptDeadline time.Time
	deadline        time.Time
}

type ticketEntry struct {
	binding
}

type viewerEntry struct {
	binding
	nonce        string
	secretDigest [32]byte
}

func randomText(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func digestOf(raw string) [32]byte {
	return sha256.Sum256([]byte(raw))
}

func copyOffer(o authn.Offer) authn.Offer {
	c := o
	if o.Choices != nil {
		c.Choices = append([]authn.Method(nil), o.Choices...)
	}
	return c
}

func offerMatchesView(o authn.Offer, view tara.LoginView) bool {
	return o.Binding == view.Binding && o.Provider == view.Provider &&
		o.Method == view.Method && o.Input == view.Need && o.Surface == view.Surface
}

func offerEqual(a, b authn.Offer) bool {
	if a.Binding != b.Binding || a.Provider != b.Provider || a.Method != b.Method ||
		a.Input != b.Input || a.Surface != b.Surface || a.StoredPush != b.StoredPush ||
		a.LocalCard != b.LocalCard || len(a.Choices) != len(b.Choices) {
		return false
	}
	for i := range a.Choices {
		if a.Choices[i] != b.Choices[i] {
			return false
		}
	}
	return true
}

func findOffer(offers []authn.Offer, view tara.LoginView) (authn.Offer, bool) {
	for _, o := range offers {
		if offerMatchesView(o, view) {
			return copyOffer(o), true
		}
	}
	return authn.Offer{}, false
}

func offerPresent(offers []authn.Offer, wanted authn.Offer) bool {
	for _, o := range offers {
		if offerEqual(o, wanted) {
			return true
		}
	}
	return false
}

// validateBase accepts only a direct http or https origin with an explicit
// port and no user, path, query or fragment. It returns the canonical origin.
func validateBase(raw string) (string, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\\") {
		return "", errBaseInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errBaseInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errBaseInvalid
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errBaseInvalid
	}
	port := u.Port()
	if port == "" {
		return "", errBaseInvalid
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errBaseInvalid
	}
	return scheme + "://" + u.Host, nil
}

// ticketDigest extracts and hashes the ticket from an issued viewer URL of
// this manager's base origin.
func ticketDigest(base, issuedURL string) ([32]byte, bool) {
	var zero [32]byte
	prefix := base + "/live/"
	if !strings.HasPrefix(issuedURL, prefix) {
		return zero, false
	}
	ticket := issuedURL[len(prefix):]
	if ticket == "" || strings.ContainsAny(ticket, "/?#") {
		return zero, false
	}
	return digestOf(ticket), true
}
