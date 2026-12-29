package store

import (
	"path/filepath"
	"testing"
	"time"
)

func BenchmarkSaveLoginEncryptedSessions(b *testing.B) {
	dir := filepath.Join(b.TempDir(), "state")
	st, err := Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	if err := st.SetAdminHash(unlockedTestAdmin, 1700000000, nil); err != nil {
		b.Fatal(err)
	}
	keys := NewKeyring(st, func() time.Time { return time.Unix(1700000000, 0) }, 1000,
		func(_, password string) bool { return password == unlockedTestPassword })
	if res := keys.Unlock(unlockedTestPassword); res.Status != UnlockUnlocked {
		b.Fatalf("unlock = %q", res.Status)
	}
	if err := st.TakeoverSessions(); err != nil {
		b.Fatal(err)
	}
	sess := Session{
		Service:   "health",
		UserAgent: "synthetic-benchmark-agent",
		Cookies: []Cookie{
			{Name: "SESSION", Value: "synthetic-cookie-value-one", Domain: "portal.example", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: 1767225600},
			{Name: "AWSALB", Value: "synthetic-cookie-value-two", Domain: "portal.example", HostOnly: true, Path: "/", Secure: true, Expires: 1767225600},
		},
		ExpiresAt: 1767225600, RefreshedAt: 1767222000, CreatedAt: 1767222000,
		LandingValue: "synthetic-landing-value", LandingOrigin: "https://portal.example",
	}
	p := Principal{ID: "60001019906", Name: "Mari Maasikas"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := st.SaveLogin(p, sess); err != nil {
			b.Fatal(err)
		}
	}
}
