package rahvastikuregister

import (
	"net/http"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestAddedToolsThroughCoreAndLocalFake(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	var c *tara.Core
	var st *store.Store
	closeAll := func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	f.SetApplications(t, syntheticApplicationsBody)
	f.SetNotices(t, syntheticNoticesBody)
	f.SetDataTracker(t, syntheticDataTrackerBody)
	f.SetRestrictions(t, syntheticRestrictionsBody)

	c, st = openRRCoreAt(t, f, svc, dir)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))

	for _, tc := range []struct {
		name string
		args string
		path string
	}{
		{"applications", `{}`, fakeRRApplicationsPath},
		{"notices", `{"page":2,"page_size":2,"only_unread":true}`, fakeRRNoticesPath},
		{"data_use", `{"limit":2}`, fakeRRDataTrackerPath},
		{"restrictions", `{}`, fakeRRRestrictionsPath},
	} {
		mark := len(f.Requests())
		result, _, err, ran := rrRunTool(t, c, svc, tc.name, tc.args)
		if err != nil || !ran {
			t.Fatalf("%s returned error code %q, ran=%v", tc.name, tara.CodeOf(err), ran)
		}
		if result == nil {
			t.Fatalf("%s returned no result", tc.name)
		}
		post := f.Requests()[mark:]
		if len(post) != 2 {
			t.Fatalf("%s made %d request(s), want account and the tool read", tc.name, len(post))
		}
		if post[0].Method != http.MethodGet || post[0].Path != fakeRRAccountPath {
			t.Fatalf("%s did not check the account first", tc.name)
		}
		if post[1].Origin != f.origin || post[1].Method != http.MethodGet || post[1].Path != tc.path {
			t.Fatalf("%s made an unexpected second request %s %s", tc.name, post[1].Method, post[1].Path)
		}
		requireRRPortalCookie(t, tc.name, post[1], f.latestCookieValue())
		requireRRPortalHeaders(t, tc.name, post[1], f.latestLandingValue())
		if tc.name == "notices" {
			q, err := url.ParseQuery(post[1].Query)
			if err != nil {
				t.Fatalf("notices query is malformed")
			}
			if len(q) != 3 || q.Get("page") != "2" || q.Get("pageSize") != "2" ||
				q.Get("filter") != "OnNagemata()" {
				t.Fatalf("notices query = %v, want page=2 pageSize=2 filter=OnNagemata()", q)
			}
		} else if post[1].Query != "" {
			t.Fatalf("%s sent an unexpected query", tc.name)
		}
	}
}
