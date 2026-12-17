package tara

import (
	"strings"
	"testing"
)

// mustPlatformIndex builds an index from synthetic claims and fails when the
// declarations are refused.
func mustPlatformIndex(t *testing.T, claims map[string]PlatformClaims) *PlatformIndex {
	t.Helper()
	idx, err := NewPlatformIndex(claims)
	if err != nil {
		t.Fatalf("NewPlatformIndex returned an error: %v", err)
	}
	if idx == nil {
		t.Fatal("NewPlatformIndex returned no index")
	}
	return idx
}

func wantPlatformMatch(t *testing.T, idx *PlatformIndex, host, reg, service, kind string) {
	t.Helper()
	gotService, gotKind := idx.Match(host, reg)
	if gotService != service || gotKind != kind {
		t.Fatalf("Match returned (%q, %q), want (%q, %q)", gotService, gotKind, service, kind)
	}
}

func wantPlatformIndexError(t *testing.T, claims map[string]PlatformClaims, fix string) {
	t.Helper()
	idx, err := NewPlatformIndex(claims)
	if err == nil {
		t.Fatalf("NewPlatformIndex returned no error, want one mentioning %q", fix)
	}
	if idx != nil {
		t.Fatal("NewPlatformIndex returned an index together with its error")
	}
	if CodeOf(err) != CodeBadRequest {
		t.Fatalf("error code = %q, want %q", CodeOf(err), CodeBadRequest)
	}
	if !strings.Contains(strings.ToLower(err.Error()), fix) {
		t.Fatalf("error %q does not mention %q", err.Error(), fix)
	}
}

func TestPlatformHostExact(t *testing.T) {
	accepted := []struct {
		raw  string
		want string
	}{
		{"Portal.Example.COM", "portal.example.com"},
		{"https://Portal.Example.COM/some/path?q=1#frag", "portal.example.com"},
		{"HTTPS://portal.example.com/after", "portal.example.com"},
		{"portal.example.com", "portal.example.com"},
		{"https://portal.example.com:443/login", "portal.example.com"},
		{"https://portal.example.com", "portal.example.com"},
		{"a-b.c-d.example", "a-b.c-d.example"},
		{"www.unrecognized.example", "www.unrecognized.example"},
	}
	for _, c := range accepted {
		got, ok := PlatformHost(c.raw)
		if !ok || got != c.want {
			t.Errorf("PlatformHost(%q) = (%q, %v), want (%q, true)", c.raw, got, ok, c.want)
		}
	}
	if got, ok := PlatformHost("WWW.Example.COM"); !ok || got != "www.example.com" {
		t.Errorf("PlatformHost did not lowercase a bare host: got (%q, %v)", got, ok)
	}

	idx := mustPlatformIndex(t, map[string]PlatformClaims{
		"host-plugin": {Hosts: []string{"portal.example.com"}},
	})
	wantPlatformMatch(t, idx, "portal.example.com", "", "host-plugin", "host")
	wantPlatformMatch(t, idx, "PORTAL.EXAMPLE.COM", "", "host-plugin", "host")
	for _, lookalike := range []string{
		"www.portal.example.com",
		"portal.example.com.evil",
		"portal.example.co",
		"sub.portal.example.com",
		"portal.example.com.",
	} {
		wantPlatformMatch(t, idx, lookalike, "", "", "none")
	}
}

func TestUnsafePlatform(t *testing.T) {
	// Control: a safe host must be accepted, so refusing everything is not
	// mistaken for validation.
	if got, ok := PlatformHost("https://safe.example/path?x=1#here"); !ok || got != "safe.example" {
		t.Fatalf("PlatformHost of a safe URL = (%q, %v), want (\"safe.example\", true)", got, ok)
	}

	bad := []string{
		"",
		"https://user:pass@portal.example.com/path",
		"https://user@portal.example.com/",
		"https://portal.example.com:8443/x",
		"https://portal.example.com:4430/",
		"https://portal.example.com:0443/",
		"http://portal.example.com/",
		"ftp://portal.example.com/",
		"portal.example.com/path",
		"/portal.example.com",
		"//portal.example.com",
		"portal.example.com:443",
		"https://portal.example.com\\@evil.example/",
		"https://evil.example\\portal.example.com/",
		"https://portal.example.com\n",
		"portal\x00.example.com",
		" portal.example.com",
		"portal example.com",
		"portal.example.com.",
		"portal..example.com",
		".portal.example.com",
		"*.portal.example.com",
		"-portal.example.com",
		"portal-.example.com",
		"portal_example.com",
		"pörtal.example.com",
		"https://pörtal.example.com/",
		"https://192.0.2.10/",
		"192.0.2.10",
		"127.0.0.1",
		"https://[2001:db8::1]/",
		"[2001:db8::1]",
		"https://portal.example.com%2f.evil.example/",
		"https://portal.example.com%2Eevil.example/",
		"https://portal%2eexample.com/",
		"https://clinic.example/?bad=%zz",
		"https://clinic.example/\u0085",
		"https://portal.example.com:443:80/",
		"https://portal.example.com:/",
		"https://portal.example.com./",
		"https://",
		"https:///portal.example.com",
		"https:portal.example.com",
		"javascript:alert(1)",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." +
			strings.Repeat("c", 63) + "." + strings.Repeat("d", 62),
	}
	for _, raw := range bad {
		got, ok := PlatformHost(raw)
		if ok || got != "" {
			t.Errorf("PlatformHost(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}
}

func TestPlatformHostWins(t *testing.T) {
	idx := mustPlatformIndex(t, map[string]PlatformClaims{
		"host-plugin": {
			Hosts:            []string{"platform.example", "shared.example"},
			Codes:            []string{"CODE-HOST"},
			PracticeRegCodes: []string{"11111111"},
		},
		"practice-plugin": {
			Hosts:            []string{"other.example"},
			Codes:            []string{"CODE-PRACTICE"},
			PracticeRegCodes: []string{"22222222"},
		},
	})
	wantPlatformMatch(t, idx, "platform.example", "22222222", "host-plugin", "host")
	wantPlatformMatch(t, idx, "shared.example", "22222222", "host-plugin", "host")
	wantPlatformMatch(t, idx, "platform.example", "11111111", "host-plugin", "host")
	wantPlatformMatch(t, idx, "other.example", "11111111", "practice-plugin", "host")
	wantPlatformMatch(t, idx, "unknown.example", "22222222", "practice-plugin", "organization_reg_code")
	wantPlatformMatch(t, idx, "unknown.example", "11111111", "host-plugin", "organization_reg_code")
	wantPlatformMatch(t, idx, "unknown.example", "", "", "none")
}

func TestPracticeRegFallback(t *testing.T) {
	idx := mustPlatformIndex(t, map[string]PlatformClaims{
		"clinic": {
			Hosts:            []string{"clinic.example"},
			PracticeRegCodes: []string{"00012345", "12345678"},
		},
	})
	wantPlatformMatch(t, idx, "clinic.example", "00012345", "clinic", "host")
	wantPlatformMatch(t, idx, "", "00012345", "clinic", "organization_reg_code")
	wantPlatformMatch(t, idx, "", "12345678", "clinic", "organization_reg_code")
	wantPlatformMatch(t, idx, "unrecognized.example", "00012345", "clinic", "organization_reg_code")
	wantPlatformMatch(t, idx, "sub.clinic.example", "00012345", "clinic", "organization_reg_code")
	for _, malformedQuery := range []string{"", "12345", "000123450", "00012346", "1234abcd"} {
		wantPlatformMatch(t, idx, "", malformedQuery, "", "none")
	}

	for _, bad := range []string{"", "1234567", "123456789", "1234abcd", "１２３４５６７８"} {
		wantPlatformIndexError(t, map[string]PlatformClaims{
			"clinic": {PracticeRegCodes: []string{bad}},
		}, "practice")
	}
	wantPlatformIndexError(t, map[string]PlatformClaims{
		"clinic": {PracticeRegCodes: []string{"00012345", "00012345"}},
	}, "practice")
	wantPlatformIndexError(t, map[string]PlatformClaims{
		"one": {PracticeRegCodes: []string{"00012345"}},
		"two": {PracticeRegCodes: []string{"00012345"}},
	}, "practice")
}

func TestNameOnlyUnknown(t *testing.T) {
	idx := mustPlatformIndex(t, map[string]PlatformClaims{
		"clinic": {
			Hosts:            []string{"clinic.example"},
			Codes:            []string{"PLAT-777", "branch-9"},
			PracticeRegCodes: []string{"00012345"},
		},
	})
	wantPlatformMatch(t, idx, "clinic.example", "", "clinic", "host")
	wantPlatformMatch(t, idx, "", "00012345", "clinic", "organization_reg_code")

	for _, host := range []string{
		"www.clinic.example",
		"branch.clinic.example",
		"PLAT-777",
		"plat-777",
		"branch-9",
		"Clinic Name",
		"clinic.ee",
	} {
		wantPlatformMatch(t, idx, host, "", "", "none")
	}
	for _, reg := range []string{"PLAT-777", "branch-9", "Clinic Name"} {
		wantPlatformMatch(t, idx, "", reg, "", "none")
	}
}
