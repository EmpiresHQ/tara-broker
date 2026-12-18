package tara

import (
	"context"
	"testing"
)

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

// practiceStubClient is a Client that also implements PracticeReporter.
type practiceStubClient struct {
	got   PracticeEvidence
	calls int
	err   error
}

func (s *practiceStubClient) Do(context.Context, Request) (*Response, error) { return nil, nil }

func (s *practiceStubClient) ReportPractice(ev PracticeEvidence) error {
	s.calls++
	s.got = ev
	return s.err
}

// bareStubClient is a Client without the optional practice reporter.
type bareStubClient struct{}

func (bareStubClient) Do(context.Context, Request) (*Response, error) { return nil, nil }

var _ PracticeReporter = (*practiceStubClient)(nil)

// TestReportPracticeDelegates checks that ReportPractice reaches the optional
// reporter of a scoped client, propagates its error, and does nothing for a
// nil client or a client without the interface.
func TestReportPracticeDelegates(t *testing.T) {
	ev := PracticeEvidence{
		PracticeReg: "12345678", GPCode: "G1",
		LocalPractice: "L1", LocalGP: "LG1", Membership: "member",
	}
	if err := ReportPractice(nil, ev); err != nil {
		t.Fatalf("ReportPractice on a nil client returned %v, want nil", err)
	}
	if err := ReportPractice(bareStubClient{}, ev); err != nil {
		t.Fatalf("ReportPractice without the optional interface returned %v, want nil", err)
	}

	ok := &practiceStubClient{}
	if err := ReportPractice(ok, ev); err != nil {
		t.Fatalf("ReportPractice on a supporting client returned %v, want nil", err)
	}
	if ok.calls != 1 {
		t.Fatalf("ReportPractice called the reporter %d time(s), want 1", ok.calls)
	}
	if ok.got.PracticeReg != ev.PracticeReg || ok.got.GPCode != ev.GPCode ||
		ok.got.LocalPractice != ev.LocalPractice || ok.got.LocalGP != ev.LocalGP ||
		ok.got.Membership != ev.Membership {
		t.Fatal("ReportPractice did not pass the evidence unchanged")
	}

	refusing := &practiceStubClient{err: Errf(CodeBadRequest, "fixed refusal")}
	got := ReportPractice(refusing, ev)
	if refusing.calls != 1 {
		t.Fatalf("ReportPractice called the reporter %d time(s), want 1", refusing.calls)
	}
	if got == nil || got.Error() != "bad_request: fixed refusal" {
		t.Fatalf("ReportPractice gave %v, want the reporter's error", got)
	}
}
