package ska

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/writecheck"
)

func newInquirySession(t *testing.T, configure func(*skaFake)) (*skaFake, *Service, *tara.Core, *store.Store) {
	t.Helper()
	f := newSkaFake(t)
	if configure != nil {
		configure(f)
	}
	svc := New(Options{Origin: f.origin})
	c, st := openSkaCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
	t.Cleanup(func() {
		c.Close()
		_ = st.Close()
	})
	skaLogin(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
	return f, svc, c, st
}

func runInquiryPreview(t *testing.T, c *tara.Core, svc *Service, args string) (any, error) {
	t.Helper()
	tool, ok := service.FindTool(svc.Tools(), inquiryToolName)
	if !ok || tool.Handler == nil {
		t.Fatal("send_inquiry is not declared")
	}
	result, _, err := c.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  inquiryToolName,
		Write:     true,
		Confirmed: true,
		Confirm:   func(tara.Actor, tara.Actor, any) (bool, error) { return false, nil },
		Dispatch:  func(context.Context, *tara.Op) (any, error) { return nil, errInvalidArguments },
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return tool.Handler(ctx, op, json.RawMessage(args))
	})
	return result, err
}

func inquiryArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("cannot encode inquiry test arguments")
	}
	return string(encoded)
}

func requireInquiryReadsNoCSRFHeader(t *testing.T, f *skaFake) {
	t.Helper()
	for _, rec := range f.Requests() {
		if rec.Origin != f.origin || rec.Method != http.MethodGet {
			continue
		}
		if rec.Header.Get(csrfHeader) != "" {
			t.Errorf("GET %s carried X-XSRF-TOKEN, want none", rec.Path)
		}
		if strings.HasPrefix(rec.Path, fakeSKAInboxPath+"/") {
			t.Errorf("GET %s opened an inquiry body or write route", rec.Path)
		}
	}
}

func requireInquiryWriteHeaders(t *testing.T, f *skaFake, method, path string) int {
	t.Helper()
	recs := f.requestsTo(f.origin, method, path)
	for _, rec := range recs {
		if rec.Header.Get("Represented-Id") != "" {
			t.Errorf("write carried Represented-Id")
		}
		if rec.Header.Get(csrfHeader) != fakeSKACSRFValue {
			t.Errorf("write X-XSRF-TOKEN = %q, want the synthetic CSRF value", rec.Header.Get(csrfHeader))
		}
		found := false
		for _, ck := range skaCookies(rec) {
			if ck.Name == csrfCookie && ck.Value == fakeSKACSRFValue {
				found = true
			}
		}
		if !found {
			t.Errorf("write did not carry the XSRF-TOKEN cookie")
		}
	}
	return len(recs)
}

func requireInquiryWritecheck(t *testing.T, env *inquiryWriteEnv, tc writecheckCase) {
	t.Helper()
	marker := tc.marker
	if marker == "" {
		marker = "SYNTHETIC-INQUIRY-MARKER-7f3a"
	}
	env.markerSeen[marker] = true
	writecheck.Check(t, writecheck.Case{
		Plugin:        env.svc,
		Broker:        env.core,
		Store:         env.st,
		Clock:         env.f.clock,
		PrincipalID:   testSubjectCode,
		Tool:          inquiryToolName,
		OtherTool:     "inbox",
		Args:          tc.args,
		Outcome:       tc.outcome,
		Status:        tc.status,
		Marker:        marker,
		Mutations:     func() int { return len(env.f.InquiryWrites()) },
		WantMutations: tc.wantMutations,
		Action:        tc.action,
		Between:       tc.between,
	})
}

type writecheckCase struct {
	args          string
	outcome       string
	status        string
	wantMutations int
	action        string
	marker        string
	between       func()
}

type inquiryWriteEnv struct {
	f          *skaFake
	svc        *Service
	core       *tara.Core
	st         *store.Store
	markerSeen map[string]bool
}

func newInquiryWriteEnv(t *testing.T, configure func(*skaFake)) *inquiryWriteEnv {
	t.Helper()
	f, svc, c, st := newInquirySession(t, configure)
	return &inquiryWriteEnv{f: f, svc: svc, core: c, st: st, markerSeen: map[string]bool{}}
}

func TestInquiryLocalFakeChoicesAndPreviews(t *testing.T) {
	f, svc, c, _ := newInquirySession(t, nil)
	const marker = "SYNTHETIC-INQUIRY-TEXT-MARKER-7f3a"

	choicesResult, err := runInquiryPreview(t, c, svc, `{}`)
	if err != nil {
		t.Fatalf("choices returned an error with code %q", tara.CodeOf(err))
	}
	choices, ok := choicesResult.(service.Choices)
	if !ok {
		t.Fatalf("choices returned %T, want service.Choices", choicesResult)
	}
	payload, ok := choices.Choices.(inquiryChoices)
	if !ok {
		t.Fatalf("choices payload is %T", choices.Choices)
	}
	if len(payload.Subjects) != 3 || len(payload.Domains) != 2 ||
		payload.Domains[0] != "FAMILY" || payload.Domains[1] != "PENSION" {
		t.Errorf("choices payload does not match the subject and domain list")
	}
	if len(f.InquiryWrites()) != 0 {
		t.Fatal("choices call sent a write")
	}

	selectedArgs := inquiryArgs(t, map[string]any{
		"text": "Synthetic selected inquiry " + marker, "subject_id": "SUBJ-1", "domain": "FAMILY",
	})
	selectedResult, err := runInquiryPreview(t, c, svc, selectedArgs)
	if err != nil {
		t.Fatalf("selected preview returned an error with code %q", tara.CodeOf(err))
	}
	selected, ok := selectedResult.(service.Preview)
	if !ok {
		t.Fatalf("selected preview returned %T, want service.Preview", selectedResult)
	}
	pv, ok := selected.Preview.(sendInquiryPreview)
	if !ok || pv.Action != "new_inquiry" || pv.SubjectID != "SUBJ-1" ||
		pv.Domain != "FAMILY" || pv.SubjectName != "Peretoetus" ||
		pv.Text != "Synthetic selected inquiry "+marker {
		t.Errorf("selected preview = %+v", pv)
	}
	if len(selected.State) == 0 {
		t.Error("selected preview has no private state")
	}

	freeArgs := inquiryArgs(t, map[string]any{
		"text": "Synthetic free inquiry " + marker, "subject": "Synthetic free subject", "domain": "FAMILY",
	})
	freeResult, err := runInquiryPreview(t, c, svc, freeArgs)
	if err != nil {
		t.Fatalf("free preview returned an error with code %q", tara.CodeOf(err))
	}
	freePreview := freeResult.(service.Preview).Preview.(sendInquiryPreview)
	if freePreview.Action != "new_inquiry" || freePreview.Subject != "Synthetic free subject" ||
		freePreview.Domain != "FAMILY" || freePreview.Text != "Synthetic free inquiry "+marker {
		t.Errorf("free preview = %+v", freePreview)
	}

	replyArgs := inquiryArgs(t, map[string]any{
		"text": "Synthetic reply " + marker, "reply_to_id": "INQ-1",
	})
	replyResult, err := runInquiryPreview(t, c, svc, replyArgs)
	if err != nil {
		t.Fatalf("reply preview returned an error with code %q", tara.CodeOf(err))
	}
	replyPreview := replyResult.(service.Preview).Preview.(sendInquiryPreview)
	if replyPreview.Action != "reply" || replyPreview.InquiryID != "INQ-1" ||
		replyPreview.InquirySubject != "Synthetic inquiry one [link] Metadata: received" ||
		replyPreview.ReceivedAt != "2026-02-01T10:00:00" ||
		replyPreview.Text != "Synthetic reply "+marker {
		t.Errorf("reply preview = %+v", replyPreview)
	}
	if strings.Contains(taratestText(replyPreview), "SYNTHETICINQUIRYBODY") {
		t.Error("reply preview exposed an inquiry body")
	}
	if len(f.InquiryWrites()) != 0 {
		t.Fatal("preview calls sent a write")
	}
	for _, rec := range f.Requests() {
		if rec.Origin == f.origin && rec.Method == http.MethodPost {
			t.Errorf("preview sent POST %s", rec.Path)
		}
	}
	requireInquiryReadsNoCSRFHeader(t, f)
}

func taratestText(v any) string {
	encoded, _ := json.Marshal(v)
	return string(encoded)
}

func TestInquiryLocalFakeWrongPairForeignAndLaterPage(t *testing.T) {
	f, svc, c, _ := newInquirySession(t, nil)
	mark := len(f.InquiryWrites())

	wrongPair := inquiryArgs(t, map[string]any{
		"text": "Synthetic inquiry", "subject_id": "SUBJ-1", "domain": "PENSION",
	})
	if result, err := runInquiryPreview(t, c, svc, wrongPair); result != nil || err == nil ||
		tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("wrong subject and domain pair was not refused with bad_request")
	}
	foreign := inquiryArgs(t, map[string]any{
		"text": "Synthetic reply", "reply_to_id": "INQ-FOREIGN",
	})
	if result, err := runInquiryPreview(t, c, svc, foreign); result != nil || err == nil ||
		tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("foreign inbox id was not refused with bad_request")
	}
	if len(f.InquiryWrites()) != mark {
		t.Fatal("refused previews sent a write")
	}

	later := newLaterPageInboxItems()
	f2, svc2, c2, _ := newInquirySession(t, func(fake *skaFake) {
		fake.SetInboxItems(t, later)
	})
	pageArgs := inquiryArgs(t, map[string]any{
		"text": "Synthetic reply", "reply_to_id": "INQ-25", "page": 1,
	})
	got, err := runInquiryPreview(t, c2, svc2, pageArgs)
	if err != nil {
		t.Fatalf("later-page preview returned an error with code %q", tara.CodeOf(err))
	}
	pv := got.(service.Preview).Preview.(sendInquiryPreview)
	if pv.InquiryID != "INQ-25" || pv.InquirySubject != "Synthetic later page inquiry" ||
		pv.ReceivedAt != "2026-03-01T09:00:00" {
		t.Errorf("later-page preview = %+v", pv)
	}
	recs := f2.requestsTo(fakeSKAOrigin, http.MethodGet, fakeSKAInboxPath)
	if len(recs) == 0 || recs[len(recs)-1].Query != "page=1&size=25" {
		t.Errorf("later-page preview did not request inbox page 1 size 25")
	}
	foreignEarlier := inquiryArgs(t, map[string]any{
		"text": "Synthetic reply", "reply_to_id": "INQ-PAGE-0", "page": 1,
	})
	if result, err := runInquiryPreview(t, c2, svc2, foreignEarlier); result != nil || err == nil ||
		tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("id on another page was not refused with bad_request")
	}
	if len(f2.InquiryWrites()) != 0 {
		t.Fatal("later-page previews sent a write")
	}
	requireInquiryReadsNoCSRFHeader(t, f2)
}

func newLaterPageInboxItems() []string {
	items := make([]string, 26)
	for i := 0; i < 25; i++ {
		items[i] = fmt.Sprintf(
			`{"id":"INQ-PAGE-%d","subject":"Synthetic page zero inquiry %d","receivedAt":"2026-02-%02dT10:00:00","read":false,"body":"SYNTHETICINQUIRYBODY"}`,
			i, i, i+1)
	}
	items[25] = `{"id":"INQ-25","subject":"Synthetic later page inquiry","receivedAt":"2026-03-01T09:00:00","read":false,"body":"SYNTHETICINQUIRYBODY"}`
	return items
}

func TestInquiryLocalFakeStateChangesWithTheChosenEntry(t *testing.T) {
	f, svc, c, _ := newInquirySession(t, nil)
	args := inquiryArgs(t, map[string]any{
		"text": "Synthetic reply", "reply_to_id": "INQ-1",
	})
	first, err := runInquiryPreview(t, c, svc, args)
	if err != nil {
		t.Fatalf("first preview returned an error with code %q", tara.CodeOf(err))
	}
	firstState := append([]byte(nil), first.(service.Preview).State...)
	items := append([]string(nil), fakeSKAInquiries...)
	items[0] = strings.Replace(items[0], `"read":false`, `"read":true`, 1)
	f.SetInboxItems(t, items)
	second, err := runInquiryPreview(t, c, svc, args)
	if err != nil {
		t.Fatalf("second preview returned an error with code %q", tara.CodeOf(err))
	}
	secondState := second.(service.Preview).State
	if bytes.Equal(firstState, secondState) {
		t.Error("preview state did not change when the replied inbox entry changed")
	}
	if len(f.InquiryWrites()) != 0 {
		t.Fatal("state change previews sent a write")
	}
}

func TestSendInquiryWritecheckNewBothFormsAndReplyLaterPage(t *testing.T) {
	t.Run("new selected subject", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		const marker = "SYNTHETIC-WC-SELECTED-MARKER-7f3a"
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic selected inquiry " + marker, "subject_id": "SUBJ-1", "domain": "FAMILY",
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1, action: actionInquiry, marker: marker,
		})
		writes := env.f.InquiryWrites()
		if len(writes) != 1 || writes[0].Kind != "new" || writes[0].PartName != "message" {
			t.Fatalf("selected confirmation wrote %+v, want one message part", writes)
		}
		want := `{"content":"Synthetic selected inquiry ` + marker +
			`","domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`
		if writes[0].Body != want {
			t.Errorf("selected write body = %s, want exact body", writes[0].Body)
		}
		if n := requireInquiryWriteHeaders(t, env.f, http.MethodPost, fakeSKAInboxNewPath); n != 1 {
			t.Errorf("selected flow sent %d inquiry POST(s), want 1", n)
		}
		requireInquiryReadsNoCSRFHeader(t, env.f)
	})

	t.Run("new free subject", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		const marker = "SYNTHETIC-WC-FREE-MARKER-9c2d"
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic free inquiry " + marker, "subject": "Synthetic free subject", "domain": "FAMILY",
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1, action: actionInquiry, marker: marker,
		})
		writes := env.f.InquiryWrites()
		if len(writes) != 1 || writes[0].Kind != "new" {
			t.Fatalf("free confirmation wrote %+v, want one new inquiry", writes)
		}
		want := `{"content":"Synthetic free inquiry ` + marker +
			`","domain":"FAMILY","subjectId":null,"subject":"Synthetic free subject"}`
		if writes[0].Body != want {
			t.Errorf("free write body = %s, want exact body", writes[0].Body)
		}
		requireInquiryReadsNoCSRFHeader(t, env.f)
	})

	t.Run("reply on a later page", func(t *testing.T) {
		env := newInquiryWriteEnv(t, func(f *skaFake) {
			f.SetInboxItems(t, newLaterPageInboxItems())
		})
		const marker = "SYNTHETIC-WC-REPLY-MARKER-4b6e"
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic reply " + marker, "reply_to_id": "INQ-25", "page": 1,
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1, action: actionReply, marker: marker,
		})
		replyPath := fakeSKAInboxPath + "/INQ-25/reply"
		if n := requireInquiryWriteHeaders(t, env.f, http.MethodPost, replyPath); n != 1 {
			t.Fatalf("reply flow sent %d POST(s), want 1", n)
		}
		writes := env.f.InquiryWrites()
		if len(writes) != 1 || writes[0].Kind != "reply" || writes[0].ID != "INQ-25" ||
			writes[0].PartName != "reply" ||
			writes[0].Body != `{"content":"Synthetic reply `+marker+`"}` {
			t.Fatalf("reply write = %+v, want exact reply part body", writes)
		}
		recs := env.f.requestsTo(fakeSKAOrigin, http.MethodGet, fakeSKAInboxPath)
		if len(recs) == 0 || recs[len(recs)-1].Query != "page=1&size=25" {
			t.Errorf("reply confirmed flow did not read inbox page 1 size 25")
		}
		requireInquiryReadsNoCSRFHeader(t, env.f)
	})
}

func TestSendInquiryWritecheckOmittedDomainUsesConfirmedDomain(t *testing.T) {
	env := newInquiryWriteEnv(t, nil)
	const marker = "SYNTHETIC-OMITTED-DOMAIN-MARKER-6a1f"
	changed := strings.Replace(fakeSKAMessageSubjectsJSON, `"domain": "PENSION"`, `"domain": "FAMILY"`, 1)
	if changed == fakeSKAMessageSubjectsJSON {
		t.Fatal("fixture does not contain the expected PENSION domain")
	}
	env.f.SetMessageSubjectsSequence(t,
		fakeSKAMessageSubjectsJSON,
		fakeSKAMessageSubjectsJSON,
		changed,
	)
	args := inquiryArgs(t, map[string]any{
		"text": "Synthetic inquiry " + marker, "subject_id": "SUBJ-2",
	})
	requireInquiryWritecheck(t, env, writecheckCase{
		args: args, outcome: "ok", status: "accepted", wantMutations: 1,
		action: actionInquiry, marker: marker,
	})
	writes := env.f.InquiryWrites()
	if len(writes) != 1 || writes[0].Kind != "new" {
		t.Fatalf("omitted-domain flow wrote %+v, want one new inquiry", writes)
	}
	want := `{"content":"Synthetic inquiry ` + marker +
		`","domain":"PENSION","subjectId":"SUBJ-2","subject":null}`
	if writes[0].Body != want {
		t.Errorf("omitted-domain write body = %s, want the previewed PENSION domain", writes[0].Body)
	}
	subjectsGets := env.f.requestsTo(fakeSKAOrigin, http.MethodGet, fakeSKAMessageSubjectsPath)
	if len(subjectsGets) != 2 {
		t.Errorf("omitted-domain flow made %d message-subjects GET(s), want exactly preview and confirmation reads", len(subjectsGets))
	}
	if n := len(env.f.requestsTo(fakeSKAOrigin, http.MethodPost, fakeSKAInboxNewPath)); n != 1 {
		t.Errorf("omitted-domain flow sent %d inquiry POST(s), want 1", n)
	}
	requireInquiryReadsNoCSRFHeader(t, env.f)
}

func TestSendInquiryWritecheckChangedStateAndDelivery(t *testing.T) {
	t.Run("changed inbox entry refused", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic reply SYNTHETIC-CHANGED-STATE-MARKER-1a2b", "reply_to_id": "INQ-1",
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "bad_request", wantMutations: 0, action: "",
			marker: "SYNTHETIC-CHANGED-STATE-MARKER-1a2b",
			between: func() {
				items := append([]string(nil), fakeSKAInquiries...)
				items[0] = strings.Replace(items[0], `"read":false`, `"read":true`, 1)
				env.f.SetInboxItems(t, items)
			},
		})
		if len(env.f.InquiryWrites()) != 0 {
			t.Fatal("changed state confirmed a write")
		}
	})

	t.Run("changed chosen subject refused by preview state", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		const marker = "SYNTHETIC-CHANGED-SUBJECT-MARKER-2b4d"
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic inquiry " + marker, "subject_id": "SUBJ-1", "domain": "FAMILY",
		})
		// Change the chosen subject's record between the preview and confirm.
		changed := strings.Replace(fakeSKAMessageSubjectsJSON, "Peretoetus", "Peretoetus changed", 1)
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "bad_request", wantMutations: 0, action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAMessageSubjectsPath, http.StatusOK, changed)
			},
		})
		if len(env.f.InquiryWrites()) != 0 {
			t.Fatal("changed chosen subject confirmed a write")
		}
	})

	t.Run("unclear delivery without repeat", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		const marker = "SYNTHETIC-UNCLEAR-DELIVERY-MARKER-5d7f"
		env.f.SetInquiryWriteResponse(t, http.StatusInternalServerError, "<html>"+marker+"</html>")
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic inquiry " + marker, "subject_id": "SUBJ-1", "domain": "FAMILY",
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: string(tara.CodeDeliveryUnknown), wantMutations: 1,
			action: actionInquiry, marker: marker,
		})
		if len(env.f.InquiryWrites()) != 1 {
			t.Fatalf("unclear delivery sent %d write(s), want exactly 1", len(env.f.InquiryWrites()))
		}
		if n := len(env.f.requestsTo(fakeSKAOrigin, http.MethodPost, fakeSKAInboxNewPath)); n != 1 {
			t.Errorf("unclear delivery sent %d POST(s), want exactly 1 without retry", n)
		}
	})

	t.Run("accepted non-json 2xx without invented fields", func(t *testing.T) {
		env := newInquiryWriteEnv(t, nil)
		const marker = "SYNTHETIC-ACCEPTED-BODY-MARKER-8e1c"
		env.f.SetInquiryWriteResponse(t, http.StatusOK, "<html>"+marker+"</html>")
		args := inquiryArgs(t, map[string]any{
			"text": "Synthetic inquiry " + marker, "subject": "Synthetic free subject", "domain": "FAMILY",
		})
		requireInquiryWritecheck(t, env, writecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1, action: actionInquiry, marker: marker,
		})
		if len(env.f.InquiryWrites()) != 1 {
			t.Fatalf("accepted 2xx sent %d write(s), want 1", len(env.f.InquiryWrites()))
		}
	})
}

func TestSavedSessionWithoutCSRFCookie(t *testing.T) {
	f := newSkaFake(t)
	f.SetOmitLoginCSRF(t, true)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")

	c, st := openSkaCoreAt(t, f, svc, dir)
	var closeNow = func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
	}
	t.Cleanup(closeNow)

	skaLogin(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
	if got := f.latestCSRFValue(); got != "" {
		t.Fatal("fixture unexpectedly issued an XSRF cookie")
	}
	cookies := storedSkaCookies(t, st)
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || cookies[0].Path != "/" {
		t.Fatalf("old-style stored session holds %d cookie(s), want only SESSION on /", len(cookies))
	}
	initial := f.latestSessionValue()
	if initial == "" {
		t.Fatal("login issued no SESSION cookie")
	}

	// Reads work and the session renews without the optional cookie.
	if _, _, err, ran := skaRunTool(t, c, svc, "whoami", `{}`); err != nil || !ran {
		t.Fatalf("whoami on a session without XSRF failed with code %q", tara.CodeOf(err))
	}
	if got := storedSkaCookies(t, st); len(got) != 1 || got[0].Name != sessionCookie {
		t.Fatal("a read changed the saved session cookies")
	}
	loginStatus := skaStatusNow(t, c, "after old-style login")
	due := loginStatus.ExpiresAt.Add(-tara.RefreshMargin)
	requirePendingAt(t, f.clock, due)
	f.clock.Advance(due.Sub(f.clock.Now()))
	fakeportal.Eventually(t, func() bool {
		return len(f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "userActive=true")) == 1
	})
	extended := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "userActive=true")
	if len(extended) != 1 {
		t.Fatalf("old-style session sent %d extend request(s), want 1", len(extended))
	}
	requireSKASessionCookies(t, "the old-style extend request", extended[0], initial, "")
	if extended[0].Header.Get(csrfHeader) != "" {
		t.Fatal("the old-style renewal sent X-XSRF-TOKEN")
	}
	if got := storedSkaCookies(t, st); len(got) != 1 || got[0].Name != sessionCookie || got[0].Value != initial {
		t.Fatal("renewal changed or dropped the saved old-style session cookie")
	}

	// Reopen from the saved session and try the write: only the write is
	// refused with the fixed log-in-again message and no portal write.
	closeNow()
	c, st = openSkaCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		status, err := c.Status("ska")
		return err == nil && status.State == tara.StateConnected
	})
	if got := storedSkaCookies(t, st); len(got) != 1 || got[0].Name != sessionCookie || got[0].Value != initial {
		t.Fatal("reopening changed the saved old-style session")
	}

	const marker = "SYNTHETIC-MISSING-CSRF-MARKER-3d9a"
	args := inquiryArgs(t, map[string]any{
		"text": "Synthetic inquiry " + marker, "subject_id": "SUBJ-1", "domain": "FAMILY",
	})
	writecheck.Check(t, writecheck.Case{
		Plugin:        svc,
		Broker:        c,
		Store:         st,
		Clock:         f.clock,
		PrincipalID:   testSubjectCode,
		Tool:          inquiryToolName,
		OtherTool:     "inbox",
		Args:          args,
		Outcome:       string(tara.CodeNotConnected),
		Marker:        marker,
		Mutations:     func() int { return len(f.InquiryWrites()) },
		WantMutations: 0,
		Action:        actionInquiry,
	})
	if len(f.InquiryWrites()) != 0 {
		t.Fatal("write without XSRF reached the portal")
	}
	if n := len(f.requestsTo(f.origin, http.MethodPost, fakeSKAInboxNewPath)); n != 0 {
		t.Errorf("write without XSRF sent %d POST(s), want 0", n)
	}
	status := skaStatusNow(t, c, "after refused write")
	if status.State != tara.StateConnected {
		t.Fatalf("refused write left state %q, want connected", status.State)
	}
	if _, _, err, ran := skaRunTool(t, c, svc, "whoami", `{}`); err != nil || !ran {
		t.Fatalf("read after refused write failed with code %q", tara.CodeOf(err))
	}
	if got := storedSkaCookies(t, st); len(got) != 1 || got[0].Name != sessionCookie || got[0].Value != initial {
		t.Fatal("refused write changed the saved old-style session")
	}
	requireInquiryReadsNoCSRFHeader(t, f)
}
