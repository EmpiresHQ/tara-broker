package ska

import (
	"strings"
	"testing"
)

func TestFilterLinks(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "https", in: "see https://example.invalid/a now", want: "see [link] now"},
		{name: "scheme", in: "open custom://example.invalid/path now", want: "open [link] now"},
		{name: "data text without token", in: "keep data:text/plain,hello text", want: "keep data:text/plain,hello text"},
		{name: "mailto without token", in: "mail mailto:user@example.invalid now", want: "mail mailto:user@example.invalid now"},
		{name: "javascript without token", in: "click javascript:alert(1) now", want: "click javascript:alert(1) now"},
		{name: "leading slash word", in: "open /relative/path now", want: "open [link] now"},
		{name: "slash after parenthesis", in: "open (/relative/path) now", want: "open [link] now"},
		{name: "slash after quote", in: "see '/relative/path' now", want: "see [link] now"},
		{name: "currency unit slash stays", in: "100 €/month", want: "100 €/month"},
		{name: "currency unit slash beside link", in: "100 €/month /relative/path", want: "100 €/month [link]"},
		{name: "query token", in: "see details?token=TEST_MARKER now", want: "see [link] now"},
		{name: "query only token", in: "see ?session=TEST_MARKER now", want: "see [link] now"},
		{name: "semicolon token", in: "see page;jsessionid=TEST_MARKER now", want: "see [link] now"},
		{name: "fragment token", in: "see #access_token=TEST_MARKER now", want: "see [link] now"},
		{name: "token after parenthesis", in: "see (details?token=TEST_MARKER) now", want: "see [link] now"},
		{name: "token after quote", in: `see "details?token=TEST_MARKER" now`, want: "see [link] now"},
		{name: "equals without delimiter", in: "keep a=b now", want: "keep a=b now"},
		{name: "question without equals", in: "keep foo?bar now", want: "keep foo?bar now"},
		{name: "equals before question", in: "keep foo=bar?baz now", want: "keep foo=bar?baz now"},
		{name: "metadata stays", in: "Metadata: received", want: "Metadata: received"},
		{name: "profile colon stays", in: "Profile: received", want: "Profile: received"},
		{name: "spacing stays", in: "a  https://example.invalid/x\tb", want: "a  [link]\tb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := filterText(tc.in); got != tc.want {
				t.Errorf("filterText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFilterLinksLongUnbrokenInput(t *testing.T) {
	long := strings.Repeat("a", 200000)
	if got := filterText(long); got != long {
		t.Fatalf("long unbroken text changed length from %d to %d", len(long), len(got))
	}
}

func TestTypedDateAndAmountValidation(t *testing.T) {
	for _, good := range []string{"2026-12-31", "2026-02-01T10:00:00", "2026-02-01T10:00:00Z"} {
		if !validDateShape(good) {
			t.Errorf("validDateShape(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "31.12.2026", "2026-12", "2026-13-01", "not a date"} {
		if validDateShape(bad) {
			t.Errorf("validDateShape(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"0", "100", "1000.50", "-12.34"} {
		if !isPlainDecimalString(good) {
			t.Errorf("isPlainDecimalString(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "1e3", "1,000", "10.", ".5", " 10", "10 "} {
		if isPlainDecimalString(bad) {
			t.Errorf("isPlainDecimalString(%q) = true, want false", bad)
		}
	}
}
