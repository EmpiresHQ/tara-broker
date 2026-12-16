package tara

import "testing"

func TestStatusPrincipalID(t *testing.T) {
	var none Status
	if got := none.PrincipalID(); got != "" {
		t.Fatalf("PrincipalID() with no principal = %q, want empty", got)
	}
	st := Status{Principal: &Actor{ID: "actor-id-1", Name: "Actor Name"}}
	if got := st.PrincipalID(); got != "actor-id-1" {
		t.Fatalf("PrincipalID() = %q, want the principal's id", got)
	}
}
