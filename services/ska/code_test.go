package ska

import "testing"

func TestNormalizePersonalCode(t *testing.T) {
	for raw, want := range map[string]string{
		"ee00000000000": "00000000000", "EE00000000000": "00000000000", "00000000000": "00000000000",
		"": "", "ee": "", "ee0000000000": "", "lt00000000000": "", "eeee00000000000": "", "ee0000000000x": "",
	} {
		if got, ok := normalizePersonalCode(raw); got != want || ok != (want != "") {
			t.Errorf("%q = %q, %v", raw, got, ok)
		}
	}
}
