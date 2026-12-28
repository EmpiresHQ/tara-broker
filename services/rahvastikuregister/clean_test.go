package rahvastikuregister

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestLooksLongBase64DistinguishesProseAndWrappedBase64 checks that ordinary
// space-separated words are not mistaken for wrapped base64 while real wrapped
// chunks are still dropped.
func TestLooksLongBase64DistinguishesProseAndWrappedBase64(t *testing.T) {
	wrappedShort := strings.Repeat("QUJDREVG", 3) + "\n" + strings.Repeat("REVGQUJD", 3)
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"ordinary warning with long words", "Registered residence information unavailable", false},
		{"ordinary sentence with long words", "Registered residence information unavailable today", false},
		{"wrapped ordinary words", "Registered residence\ninformation unavailable", false},
		{"space-separated short chunks without breaks", strings.Repeat("QUJD", 4) + " " + strings.Repeat("REVG", 4), false},
		{"short wrapped base64 chunks", wrappedShort, true},
		{"unpadded final chunk", strings.Repeat("QUJDREVG", 3) + "\n" + "QUJDREVGR0", true},
		{"short final line", strings.Repeat("QUJDREVG", 3) + "QUJD" + "\nQUJD", true},
		{"contiguous base64", strings.Repeat("QUJD", 10), true},
		{"long line of wrapped base64", strings.Repeat("QUJD", 20) + "\n" + strings.Repeat("REVG", 10), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := looksLongBase64(tc.text); got != tc.want {
				t.Fatalf("looksLongBase64 = %v, want %v", got, tc.want)
			}
			cleaned, keep, err := cleanString(tc.text)
			if err != nil {
				t.Fatalf("cleanString returned error code %q", errCode(err))
			}
			if tc.want && (keep || cleaned != "") {
				t.Fatal("encoded text was kept by cleanString")
			}
			if !tc.want && (!keep || cleaned != tc.text) {
				t.Fatal("ordinary text was dropped or changed by cleanString")
			}
		})
	}
}

func errCode(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestCleanValueDropsUnsafeObjectKeys(t *testing.T) {
	value := map[string]any{
		"KEEP-KEY":                    "KEEP-VALUE",
		"EE001234567890123456":        "IBAN-KEY-MARKER",
		"https://example.invalid/KEY": "LINK-KEY-MARKER",
		"data:text/plain;base64,KEY":  "DATA-KEY-MARKER",
		strings.Repeat("QUJDREVG", 6): "BASE64-KEY-MARKER",
		"nested": map[string]any{
			"KEEP-NESTED-KEY":      "KEEP-NESTED-VALUE",
			"EE111234567890123456": "NESTED-IBAN-KEY-MARKER",
		},
	}
	cleaned, keep, err := cleanValue(value, 0, errUnreadableApplications)
	if err != nil || !keep {
		t.Fatalf("cleanValue failed: keep=%v err=%v", keep, err)
	}
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		t.Fatal("cleaned value does not marshal")
	}
	text := string(encoded)
	for _, marker := range []string{
		"IBAN-KEY-MARKER", "LINK-KEY-MARKER", "DATA-KEY-MARKER", "BASE64-KEY-MARKER",
		"NESTED-IBAN-KEY-MARKER", "EE001234567890123456",
	} {
		if strings.Contains(text, marker) {
			t.Errorf("cleanValue kept unsafe key marker %q", marker)
		}
	}
	for _, safe := range []string{"KEEP-KEY", "KEEP-VALUE", "KEEP-NESTED-KEY", "KEEP-NESTED-VALUE"} {
		if !strings.Contains(text, safe) {
			t.Errorf("cleanValue dropped safe key or value %q", safe)
		}
	}
}
