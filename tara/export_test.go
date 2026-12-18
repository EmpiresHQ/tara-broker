package tara

// LegacyCookieFixture explicitly identifies the retained tara test fixture
// services: only these opt into zero-rule policy compatibility. Production
// services and probes never implement it.
func (*testService) LegacyCookieFixture() bool { return true }

func (*plainService) LegacyCookieFixture() bool { return true }
