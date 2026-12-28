package ska

import (
	"strings"
	"testing"
)

func TestIBANLengthTableAndGroupedAccounts(t *testing.T) {
	entries := []struct {
		country string
		length  int
	}{
		{"AD", 24}, {"AT", 20}, {"BE", 16}, {"BG", 22}, {"CH", 21},
		{"CY", 28}, {"CZ", 24}, {"DE", 22}, {"DK", 18}, {"EE", 20},
		{"ES", 24}, {"FI", 18}, {"FR", 27}, {"GB", 22}, {"GI", 23},
		{"GR", 27}, {"HR", 21}, {"HU", 28}, {"IE", 22}, {"IS", 26},
		{"IT", 27}, {"LI", 21}, {"LT", 20}, {"LU", 20}, {"LV", 21},
		{"MC", 27}, {"MT", 31}, {"NL", 18}, {"NO", 15}, {"PL", 28},
		{"PT", 25}, {"RO", 24}, {"SE", 24}, {"SI", 19}, {"SK", 24},
		{"SM", 27}, {"VA", 22},
	}
	if len(ibanLengths) != len(entries) {
		t.Fatalf("ibanLengths has %d entries, want %d", len(ibanLengths), len(entries))
	}
	digits := strings.Repeat("1234567890", 4)
	for _, entry := range entries {
		if got := ibanLengths[entry.country]; got != entry.length {
			t.Errorf("iban length for %s = %d, want %d", entry.country, got, entry.length)
		}
		account := entry.country + "00" + digits[:entry.length-4]
		if len(account) != entry.length {
			t.Fatalf("test account for %s has length %d, want %d", entry.country, len(account), entry.length)
		}
		want := "****" + account[len(account)-4:] + " 100 EUR"
		if got := filterText(account + " 100 EUR"); got != want {
			t.Errorf("contiguous %s account = %q, want %q", entry.country, got, want)
		}
	}
	for _, entry := range []struct {
		country string
		length  int
	}{
		{"NO", 15}, {"EE", 20}, {"GB", 22}, {"MT", 31},
	} {
		account := entry.country + "00" + digits[:entry.length-4]
		grouped := groupByFour(account)
		want := "****" + account[len(account)-4:] + " 100 EUR"
		if got := filterText(grouped + " 100 EUR"); got != want {
			t.Errorf("grouped %s account = %q, want %q", entry.country, got, want)
		}
	}
	nbsp := "EE00\u00a01234\u00a05678\u00a09012\u00a03456 100 EUR"
	if got := filterText(nbsp); got != "****3456 100 EUR" {
		t.Errorf("nonbreaking grouped account = %q, want %q", got, "****3456 100 EUR")
	}
}

func groupByFour(s string) string {
	var parts []string
	for len(s) > 0 {
		n := 4
		if len(s) < n {
			n = len(s)
		}
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return strings.Join(parts, " ")
}

func TestFilterAccountRegressionExamples(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "embedded contiguous", in: "IBANEE001234567890123456", want: "IBAN****3456"},
		{name: "embedded lower grouped", in: "gb00 test 1234 5678 9012 34", want: "****1234"},
		{name: "known with amount", in: "EE00 1234 5678 9012 3456 100 EUR", want: "****3456 100 EUR"},
		{name: "unknown with amount", in: "ZZ00 1234 5678 9012 3456 100 EUR", want: "****3456 100 EUR"},
		{name: "unknown with grouped thousands", in: "ZZ00 1234 5678 9012 3456 1,234.56 EUR", want: "****3456 1,234.56 EUR"},
		{name: "unknown with euro sign", in: "ZZ00 1234 5678 9012 3456 100 €", want: "****3456 100 €"},
		{name: "unknown with space thousands", in: "ZZ00 1234 5678 9012 3456 1 234.56 EUR", want: "****3456 1 234.56 EUR"},
		{name: "unknown with nbsp thousands", in: "ZZ00 1234 5678 9012 3456 1\u00a0234.56 EUR", want: "****3456 1\u00a0234.56 EUR"},
		{name: "unknown with decimal comma", in: "ZZ00 1234 5678 9012 3456 100,50 EUR", want: "****3456 100,50 EUR"},
		{name: "unknown with decimal comma euro", in: "ZZ00 1234 5678 9012 3456 100,50 €", want: "****3456 100,50 €"},
		{name: "unknown contiguous with punctuation", in: "label ZZ001234567890123456, end", want: "label ****3456, end"},
		{name: "parentheses around account", in: "(ZZ00 1234 5678 9012)", want: "(****9012)"},
		{name: "period after account", in: "ZZ00 1234 5678 9012.", want: "****9012."},
		{name: "comma after account", in: "ZZ00 1234 5678 9012, next", want: "****9012, next"},
		{name: "period after amount", in: "ZZ00 1234 5678 9012 3456 100 EUR.", want: "****3456 100 EUR."},
		{name: "parentheses around amount", in: "(ZZ00 1234 5678 9012 3456 100 EUR)", want: "(****3456 100 EUR)"},
		{name: "ordinary date text", in: "On 12 January 2026", want: "On 12 January 2026"},
		{name: "known grouped prefix", in: "DE 00 1234 5678 9012 3456 78", want: "****5678"},
		{name: "unknown grouped separated prefix", in: "zz 00 1234 5678 9012 abcd", want: "zz 00 1234 5678 9012 abcd"},
		{name: "unknown lowercase grouped", in: "zz00 1234 5678 9012 abcd", want: "****abcd"},
		{name: "unknown mixed grouped", in: "ZZ00 1234 5678 9012 AbCd", want: "****AbCd"},
		{name: "unknown lowercase grouped amount", in: "zz00 1234 5678 9012 abcd 100 eur", want: "****abcd 100 eur"},
		{name: "unknown mixed grouped amount", in: "zZ00 1234 5678 9012 aBcD 1,234.56 EUR", want: "****aBcD 1,234.56 EUR"},
		{name: "hyphen grouped", in: "NO00-1234-5678-901 100 EUR", want: "****8901 100 EUR"},
		{name: "ordinary metadata", in: "Metadata: received", want: "Metadata: received"},
		{name: "ordinary profile", in: "Profile: received", want: "Profile: received"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := filterText(tc.in); got != tc.want {
				t.Errorf("filterText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFilterLinks(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "https", in: "see https://example.invalid/a now", want: "see now"},
		{name: "scheme", in: "open custom://example.invalid/path now", want: "open now"},
		{name: "data", in: "keep data:text/plain,hello text", want: "keep text"},
		{name: "mailto", in: "mail mailto:user@example.invalid now", want: "mail now"},
		{name: "javascript", in: "click javascript:alert(1) now", want: "click now"},
		{name: "file", in: "open file:/tmp/secret now", want: "open now"},
		{name: "leading slash word", in: "open /relative/path now", want: "open now"},
		{name: "metadata stays", in: "Metadata: received", want: "Metadata: received"},
		{name: "profile colon stays", in: "Profile: received", want: "Profile: received"},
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
