package rahvastikuregister

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/writecheck"
)

func newResidenceCore(t *testing.T, configure func(*rrFake)) (*rrFake, *Service, *tara.Core, *store.Store) {
	t.Helper()
	f := newRRFake(t)
	if configure != nil {
		configure(f)
	}
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	c, st := openRRCoreAt(t, f, svc, dir)
	t.Cleanup(func() {
		c.Close()
		_ = st.Close()
		f.clock.ClearWaiters()
	})
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	return f, svc, c, st
}

func residenceFakeConfigured(t *testing.T, f *rrFake) {
	t.Helper()
	f.SetApplications(t, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
	f.SetResidenceDetail(t, "201", residenceDetailBody(residenceTestID))
}

func rrRunResidencePreview(t *testing.T, broker tara.Broker, svc *Service, args string) (service.Preview, error) {
	t.Helper()
	chosen := taratestToolNamed(t, svc, answerResidenceConsentTool)
	result, _, err := broker.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  answerResidenceConsentTool,
		Write:     true,
		Confirmed: true,
		Confirm: func(subject, principal tara.Actor, result any) (bool, error) {
			return false, nil
		},
		Dispatch: func(ctx context.Context, op *tara.Op) (any, error) {
			return nil, tara.Errf(tara.CodeUpstream, "dispatch was not expected")
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return chosen.Handler(ctx, op, json.RawMessage(args))
	})
	if err != nil {
		return service.Preview{}, err
	}
	pv, ok := result.(service.Preview)
	if !ok {
		t.Fatalf("residence preview returned %T, want service.Preview", result)
	}
	return pv, nil
}

func taratestToolNamed(t *testing.T, svc *Service, name string) service.Tool {
	t.Helper()
	for _, tool := range svc.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("the service does not declare tool %q", name)
	return service.Tool{}
}

func rrRunResidenceDispatch(t *testing.T, broker tara.Broker, svc *Service, args string, wantState []byte) (any, error) {
	t.Helper()
	chosen := taratestToolNamed(t, svc, answerResidenceConsentTool)
	result, _, err := broker.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  answerResidenceConsentTool,
		Write:     true,
		Confirmed: true,
		Confirm: func(subject, principal tara.Actor, result any) (bool, error) {
			pv, ok := result.(service.Preview)
			if !ok {
				return false, tara.Errf(tara.CodeUpstream, "invalid preview")
			}
			if string(pv.State) != string(wantState) {
				return false, tara.Errf(tara.CodeBadRequest, "confirmation is not valid")
			}
			return true, nil
		},
		Dispatch: func(ctx context.Context, op *tara.Op) (any, error) {
			return chosen.Dispatch(ctx, op, json.RawMessage(args))
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return chosen.Handler(ctx, op, json.RawMessage(args))
	})
	return result, err
}

func rrResidenceWrites(f *rrFake) []rrRecordedRequest {
	var out []rrRecordedRequest
	for _, rec := range f.requestsTo(f.origin, http.MethodPut, fakeRRResidenceConfirmPrefix+"201") {
		out = append(out, rec)
	}
	for _, rec := range f.requestsTo(f.origin, http.MethodDelete, fakeRRResidenceCancelPrefix+"201") {
		out = append(out, rec)
	}
	return out
}

func TestResidenceConsentThroughCoreAndLocalFake(t *testing.T) {
	f, svc, c, _ := newResidenceCore(t, func(f *rrFake) {
		residenceFakeConfigured(t, f)
	})
	args := residenceArgs(residenceTestID, residenceActionAgree)
	preview, err := rrRunResidencePreview(t, c, svc, args)
	if err != nil {
		t.Fatalf("preview returned error code %q", tara.CodeOf(err))
	}
	p := preview.Preview.(residenceConsentPreview)
	if p.Action != residenceActionAgree || p.ApplicationID != residenceTestID ||
		p.Applicant.Code != residenceApplicantCode || p.Address != residenceSyntheticAddr ||
		len(p.People) != 2 {
		t.Fatal("preview did not name the application, applicant, address and people")
	}
	if len(rrResidenceWrites(f)) != 0 {
		t.Fatal("preview sent a write")
	}
	reads := f.Requests()
	if len(reads) < 2 ||
		reads[len(reads)-2].Path != fakeRRApplicationsPath ||
		reads[len(reads)-1].Path != fakeRRResidenceDetailPrefix+"201" {
		t.Fatal("preview did not read the waiting list and detail in the same call")
	}
	requireRRPortalCookie(t, "residence detail read", reads[len(reads)-1], f.latestCookieValue())
	requireRRPortalHeaders(t, "residence detail read", reads[len(reads)-1], f.latestLandingValue())

	changedApplicant := strings.Replace(residenceDetailBody(residenceTestID), `"firstName":"JUKU"`, `"firstName":"JUKU2"`, 1)
	f.SetResidenceDetail(t, "201", changedApplicant)
	result, err := rrRunResidenceDispatch(t, c, svc, args, preview.State)
	if result != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("changed applicant dispatch gave %v (code %q), want refusal", result, tara.CodeOf(err))
	}
	if len(rrResidenceWrites(f)) != 0 {
		t.Fatal("a changed applicant dispatched a write")
	}

	changedAddress := strings.Replace(residenceDetailBody(residenceTestID), residenceSyntheticAddr, "Synthetic Street 2, Tallinn", 1)
	f.SetResidenceDetail(t, "201", changedAddress)
	result, err = rrRunResidenceDispatch(t, c, svc, args, preview.State)
	if result != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("changed address dispatch gave %v (code %q), want refusal", result, tara.CodeOf(err))
	}
	if len(rrResidenceWrites(f)) != 0 {
		t.Fatal("a changed address dispatched a write")
	}

	f.SetResidenceDetail(t, "201", residenceDetailBody(residenceTestID))
	result, err = rrRunResidenceDispatch(t, c, svc, args, preview.State)
	if err != nil {
		t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
	}
	wr, ok := result.(service.WriteResult)
	if !ok || wr.Status != "accepted" || wr.State != nil {
		t.Fatalf("dispatch result = %#v, want accepted with no state", result)
	}
	writes := rrResidenceWrites(f)
	if len(writes) != 1 || writes[0].Method != http.MethodPut ||
		writes[0].Path != fakeRRResidenceConfirmPrefix+"201" ||
		string(writes[0].Body) != residenceConfirmBody {
		t.Fatal("agree did not send the page's PUT body to confirm the application")
	}
	if writes[0].Header.Get("Content-Type") != acceptJSON {
		t.Fatal("agree request did not carry the JSON content type")
	}

	refuseArgs := residenceArgs(residenceTestID, residenceActionRefuse)
	refusePreview, err := rrRunResidencePreview(t, c, svc, refuseArgs)
	if err != nil {
		t.Fatalf("refuse preview returned error code %q", tara.CodeOf(err))
	}
	result, err = rrRunResidenceDispatch(t, c, svc, refuseArgs, refusePreview.State)
	if err != nil {
		t.Fatalf("refuse dispatch returned error code %q", tara.CodeOf(err))
	}
	if wr, ok := result.(service.WriteResult); !ok || wr.Status != "accepted" || wr.State != nil {
		t.Fatalf("refuse result = %#v, want accepted with no state", result)
	}
	writes = rrResidenceWrites(f)
	if len(writes) != 2 || writes[1].Method != http.MethodDelete ||
		writes[1].Path != fakeRRResidenceCancelPrefix+"201" || len(writes[1].Body) != 0 ||
		writes[1].Header.Get("Content-Type") != "" {
		t.Fatal("refuse did not send exactly one bodyless DELETE to cancel the application")
	}

	f.SetResidenceWrite(t, http.StatusInternalServerError, "PORTAL-MARKER")
	unclearPreview, err := rrRunResidencePreview(t, c, svc, args)
	if err != nil {
		t.Fatalf("unclear preview returned error code %q", tara.CodeOf(err))
	}
	result, err = rrRunResidenceDispatch(t, c, svc, args, unclearPreview.State)
	if result != nil || err == nil || err.Error() != errResidenceUnknown.Error() ||
		tara.CodeOf(err) != tara.CodeDeliveryUnknown {
		t.Fatalf("unclear delivery gave %v (code %q), want fixed delivery_unknown", err, tara.CodeOf(err))
	}
	if strings.Contains(err.Error(), "PORTAL-MARKER") {
		t.Fatal("unclear delivery repeated portal text")
	}
	if got := len(rrResidenceWrites(f)); got != 3 {
		t.Fatalf("unclear delivery made %d writes in total, want exactly one more", got)
	}
}

func TestResidenceConsentFixedMessagesThroughCore(t *testing.T) {
	validArgs := residenceArgs(residenceTestID, residenceActionAgree)
	previewCases := []struct {
		name      string
		configure func(*rrFake)
		wantErr   error
		wantCode  tara.Code
	}{
		{
			name: "non-A01 type",
			configure: func(f *rrFake) {
				f.SetApplications(t, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A02")))
			},
			wantErr:  errResidenceType,
			wantCode: tara.CodeBadRequest,
		},
		{
			name: "id not in waiting list",
			configure: func(f *rrFake) {
				f.SetApplications(t, residenceWaitingBody(residenceWaitingEntry(residenceOtherID, "A01")))
			},
			wantErr:  errResidenceTarget,
			wantCode: tara.CodeBadRequest,
		},
		{
			name: "duplicate waiting rows",
			configure: func(f *rrFake) {
				f.SetApplications(t, residenceWaitingBody(
					residenceWaitingEntry(residenceTestID, "A01"),
					residenceWaitingEntry(residenceTestID, "A01")))
			},
			wantErr:  errResidenceTarget,
			wantCode: tara.CodeBadRequest,
		},
		{
			name: "malformed waiting entry",
			configure: func(f *rrFake) {
				f.SetApplications(t, `{"applicationsWaitingForApproval":[{"applicationType":"A01"}]}`)
			},
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
		},
		{
			name: "malformed detail",
			configure: func(f *rrFake) {
				residenceFakeConfigured(t, f)
				detail := strings.Replace(residenceDetailBody(residenceTestID),
					`"address": "`+residenceSyntheticAddr+`",`, ``, 1)
				f.SetResidenceDetail(t, "201", detail)
			},
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
		},
		{
			name: "detail id mismatch",
			configure: func(f *rrFake) {
				f.SetApplications(t, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
				f.SetResidenceDetail(t, "201", residenceDetailBody(residenceOtherID))
			},
			wantErr:  errResidenceDetailMismatch,
			wantCode: tara.CodeBadRequest,
		},
	}
	for _, tc := range previewCases {
		t.Run(tc.name, func(t *testing.T) {
			_, svc, c, _ := newResidenceCore(t, tc.configure)
			got, err := rrRunResidencePreview(t, c, svc, validArgs)
			if err != nil || got.Preview == nil {
				if err == nil {
					t.Fatal("refusal returned a preview")
				}
				if err.Error() != tc.wantErr.Error() || tara.CodeOf(err) != tc.wantCode {
					t.Fatalf("%s gave %q (code %q), want %q", tc.name, err.Error(), tara.CodeOf(err), tc.wantErr.Error())
				}
				return
			}
			t.Fatalf("%s was not refused", tc.name)
		})
	}

	t.Run("4xx write refusal", func(t *testing.T) {
		f, svc, c, _ := newResidenceCore(t, func(f *rrFake) {
			residenceFakeConfigured(t, f)
		})
		preview, err := rrRunResidencePreview(t, c, svc, validArgs)
		if err != nil {
			t.Fatalf("preview returned error code %q", tara.CodeOf(err))
		}
		f.SetResidenceWrite(t, http.StatusBadRequest, `{"message":"PORTAL-MARKER"}`)
		result, err := rrRunResidenceDispatch(t, c, svc, validArgs, preview.State)
		if result != nil || err == nil || err.Error() != errResidenceRefused.Error() ||
			tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("4xx refusal gave %v (code %q), want %q", err, tara.CodeOf(err), errResidenceRefused.Error())
		}
		if strings.Contains(err.Error(), "PORTAL-MARKER") {
			t.Fatal("4xx refusal repeated the portal body")
		}
	})
}

func TestResidenceConsentRouterSwitchRefused(t *testing.T) {
	f, svc, c, st := newResidenceCore(t, func(f *rrFake) {
		residenceFakeConfigured(t, f)
	})
	writecheck.Check(t, writecheck.Case{
		Plugin:        svc,
		Broker:        c,
		Store:         st,
		Clock:         f.clock,
		PrincipalID:   testSubjectCode,
		Tool:          answerResidenceConsentTool,
		OtherTool:     "applications",
		Args:          residenceArgs(residenceTestID, residenceActionAgree),
		ConfirmArgs:   residenceArgs(residenceTestID, residenceActionRefuse),
		Outcome:       string(tara.CodeBadRequest),
		Marker:        residenceActionAgree,
		Mutations:     func() int { return len(rrResidenceWrites(f)) },
		WantMutations: 0,
	})
	if got := len(rrResidenceWrites(f)); got != 0 {
		t.Fatalf("switching agree to refuse through the router made %d write(s), want 0", got)
	}
}
