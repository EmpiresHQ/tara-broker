package store

import (
	"strings"
	"testing"
)

// TestCookieIssuerPersistsInSessionJSON checks that a stored cookie carries
// its trusted issuer through the session JSON and that a legacy row without an
// issuer still decodes.
func TestCookieIssuerPersistsInSessionJSON(t *testing.T) {
	const legacy = `[{"name":"SESSION","value":"synthetic-a","domain":"portal.test","host_only":true,"path":"/","secure":true,"http_only":true,"expires":4102444800}]`
	cookies, err := decodeCookies(legacy)
	if err != nil {
		t.Fatalf("decodeCookies of a legacy row returned an error: %v", err)
	}
	if len(cookies) != 1 || cookies[0].Name != "SESSION" {
		t.Fatalf("legacy row decoded to %d cookies, want one SESSION", len(cookies))
	}
	if cookies[0].Issuer != "" {
		t.Fatalf("legacy row acquired an issuer without one being stored")
	}

	encoded, err := encodeCookies([]Cookie{{
		Issuer: "https://portal.test", Name: "SESSION", Value: "synthetic-b",
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
	}})
	if err != nil {
		t.Fatalf("encodeCookies returned an error: %v", err)
	}
	if !strings.Contains(encoded, `"issuer":"https://portal.test"`) {
		t.Fatalf("encoded session cookies do not persist the trusted issuer field")
	}
	round, err := decodeCookies(encoded)
	if err != nil {
		t.Fatalf("decodeCookies of an encoded row returned an error: %v", err)
	}
	if len(round) != 1 || round[0].Issuer != "https://portal.test" {
		t.Fatalf("round trip lost the trusted issuer")
	}

	plain, err := encodeCookies([]Cookie{{Name: "SESSION", Path: "/"}})
	if err != nil {
		t.Fatalf("encodeCookies of a legacy cookie returned an error: %v", err)
	}
	if strings.Contains(plain, `"issuer"`) {
		t.Fatalf("a cookie without an issuer encoded an issuer field")
	}
}
