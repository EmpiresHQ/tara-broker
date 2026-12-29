package rahvastikuregister

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func rrRunRestrictionPreview(t *testing.T, broker tara.Broker, svc *Service, args string) (service.Preview, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, setRestrictionTool)
	result, _, err := broker.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  setRestrictionTool,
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
		t.Fatalf("restriction preview returned %T, want service.Preview", result)
	}
	return pv, nil
}

func rrRunRestrictionDispatch(t *testing.T, broker tara.Broker, svc *Service, args string, wantState []byte) (any, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, setRestrictionTool)
	result, _, err := broker.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  setRestrictionTool,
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

func TestSetRestrictionThroughCoreAndLocalFake(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	var c *tara.Core
	var st *store.Store
	t.Cleanup(func() {
		if c != nil {
			c.Close()
		}
		if st != nil {
			_ = st.Close()
		}
		f.clock.ClearWaiters()
	})

	owner, childOne, childTwo := restrictionBaseRows()
	initial := restrictionFixture(restrictionTestCurrent, []string{owner, childOne, childTwo}, nil)
	changed := restrictionFixture(restrictionTestCurrent, []string{
		owner,
		childOne,
		restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", "", "", false, true),
	}, nil)
	f.SetApplicants(t, restrictionApplicantsBody())
	f.SetRestrictions(t, initial)
	c, st = openRRCoreAt(t, f, svc, dir)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))

	args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", restrictionChosenEnd)
	preview, err := rrRunRestrictionPreview(t, c, svc, args)
	if err != nil {
		t.Fatalf("preview returned error code %q", tara.CodeOf(err))
	}
	p := preview.Preview.(restrictionPreview)
	if p.Action != restrictionActionBan || p.Type != restrictionKindAdvert || p.Target.Code != testSubjectCode {
		t.Fatal("preview did not name the restriction change")
	}
	if len(f.requestsTo(f.origin, http.MethodPost, fakeRRRestrictionSetPath)) != 0 {
		t.Fatal("preview sent a write request")
	}

	f.SetRestrictions(t, changed)
	got, err := rrRunRestrictionDispatch(t, c, svc, args, preview.State)
	if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("changed row dispatch gave %v (code %q), want refusal", got, tara.CodeOf(err))
	}
	if len(f.requestsTo(f.origin, http.MethodPost, fakeRRRestrictionSetPath)) != 0 {
		t.Fatal("a changed row dispatched a write")
	}

	f.SetRestrictions(t, initial)
	result, err := rrRunRestrictionDispatch(t, c, svc, args, preview.State)
	if err != nil {
		t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
	}
	wr, ok := result.(service.WriteResult)
	if !ok || wr.Status != "sent" || wr.State == nil {
		t.Fatalf("dispatch result = %#v, want sent with state", result)
	}
	posts := f.requestsTo(f.origin, http.MethodPost, fakeRRRestrictionSetPath)
	if len(posts) != 1 {
		t.Fatalf("dispatch sent %d post(s), want 1", len(posts))
	}
	requireRRPortalCookie(t, "restriction write", posts[0], f.latestCookieValue())
	requireRRPortalHeaders(t, "restriction write", posts[0], f.latestLandingValue())
	var posted map[string]any
	if err := json.Unmarshal(posts[0].Body, &posted); err != nil {
		t.Fatal("the restriction write body is not valid JSON")
	}
	if posted["type"] != restrictionKindAdvert || posted["language"] != "et" ||
		posted["restrictionsWithChanges"] != true {
		t.Fatal("the write body did not carry the chosen branch as read")
	}
	rows, _ := posted["restrictions"].([]any)
	if len(rows) != 3 {
		t.Fatalf("the write body has %d row(s), want 3", len(rows))
	}
	state := decodeResultMap(t, "restriction state", wr.State)
	advert := state["advert_person_restrictions"].(map[string]any)
	stateRows := advert["restrictions"].([]any)
	first := stateRows[0].(map[string]any)
	if first["code"] != testSubjectCode || first["start_date"] != restrictionTestCurrentZ ||
		first["end_date"] != restrictionChosenNoon || first["unlimited"] != false {
		t.Fatal("the state after the write is not the updated list")
	}

	f.QueueRestrictionPostReads(t, "")
	childArgs := restrictionArgs(restrictionKindAdvert, restrictionActionLift, childOneCode, "")
	childPreview, err := rrRunRestrictionPreview(t, c, svc, childArgs)
	if err != nil {
		t.Fatalf("child preview returned error code %q", tara.CodeOf(err))
	}
	result, err = rrRunRestrictionDispatch(t, c, svc, childArgs, childPreview.State)
	if err != nil {
		t.Fatalf("accepted write with failed read returned error code %q", tara.CodeOf(err))
	}
	wr, ok = result.(service.WriteResult)
	if !ok || wr.Status != "accepted" || wr.State != nil {
		t.Fatalf("write result after failed read = %#v, want accepted with no state", result)
	}
	if got := len(f.requestsTo(f.origin, http.MethodPost, fakeRRRestrictionSetPath)); got != 2 {
		t.Fatalf("the two writes sent %d post(s), want 2", got)
	}
}
