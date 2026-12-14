package tara

import (
	"net/url"
	"regexp"
)

// The shapes TARA's login pages use, copied verbatim from the MVP's client
// (git show 52c62b3:mvp/internal/tara/client.go). The login page renders its
// CSRF token either into the form or into a meta tag, and the Mobile-ID page
// shows the control code as four digits next to a word for "code".
var (
	formCSRFRe    = regexp.MustCompile(`id="sidQrCodeForm"[\s\S]*?name="_csrf"\s+value="([^"]+)"`)
	metaCSRFRe    = regexp.MustCompile(`name="_csrf"\s+content="([^"]+)"`)
	anyCSRFRe     = regexp.MustCompile(`name="_csrf"\s+value="([^"]+)"`)
	controlCodeRe = regexp.MustCompile(`(?i)(?:control[-_ ]?code|kood)[^0-9]{0,40}?(\d{4})`)
)

// extractCSRF pulls the CSRF token TARA renders into its login page.
func extractCSRF(body []byte) string {
	for _, re := range []*regexp.Regexp{formCSRFRe, metaCSRFRe, anyCSRFRe} {
		if m := re.FindSubmatch(body); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// linkParam pulls one query parameter out of a Smart-ID device link.
func linkParam(link, key string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Query().Get(key)
}
