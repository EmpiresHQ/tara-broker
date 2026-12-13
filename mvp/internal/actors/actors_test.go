package actors

import (
	"testing"
)

func TestRememberRoundTrip(t *testing.T) {
	t.Setenv("TARA_BROKER_HOME", t.TempDir())

	if _, ok := Remembered("health"); ok {
		t.Fatal("empty state should have no choice")
	}
	if err := Remember(Choice{Service: "health", ID: "00000000003", Name: "LIIS MAASIKAS"}); err != nil {
		t.Fatal(err)
	}
	c, ok := Remembered("health")
	if !ok {
		t.Fatal("choice not stored")
	}
	if c.ID != "00000000003" || c.Name != "LIIS MAASIKAS" || c.At.IsZero() {
		t.Errorf("stored %+v", c)
	}
	if err := Clear("health"); err != nil {
		t.Fatal(err)
	}
	if _, ok := Remembered("health"); ok {
		t.Error("Clear left the choice behind")
	}
}

func TestClearMissingIsFine(t *testing.T) {
	t.Setenv("TARA_BROKER_HOME", t.TempDir())
	if err := Clear("health"); err != nil {
		t.Errorf("Clear on empty state: %v", err)
	}
}

func TestOpenUnknownService(t *testing.T) {
	if _, err := Open("emta"); err == nil {
		t.Fatal("emta has no actors source yet, Open should fail")
	}
}
