package health

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	cancelArgs   = `{"appointment_id":"1.2.5_booking-1"}`
	cancelOther  = `{"idRoot":"1.2.5","idExtension":"booking-2","status":"new","isUpdatable":true}`
	cancelListed = `{"result":[` + cancelOther + `,{"idRoot":"1.2.5","idExtension":"booking-1","status":"new","effectiveTime":"2035-04-01T09:00:00","isUpdatable":true}]}`
	cancelGone   = `{"result":[` + cancelOther + `]}`
)

// cancelClient lists the appointment until the cancellation has been sent and
// answers after from then on.
func cancelClient(t *testing.T, write bool, after string) *taratest.FakeClient {
	t.Helper()
	fc := taratest.NewToolClient(newTestService(), "cancel_appointment", write)
	scriptCancel(fc, after)
	return fc
}

func scriptCancel(fc *taratest.FakeClient, after string) {
	fc.On("dr-cancel", 204, ``)
	fc.OnFunc("appointments", func(tara.Request) (*tara.Response, error) {
		body := cancelListed
		for _, r := range fc.Requests() {
			if r.Endpoint == "dr-cancel" {
				body = after
			}
		}
		return &tara.Response{Status: 200, Body: []byte(body)}, nil
	})
}

func runCancel(t *testing.T, fc *taratest.FakeClient, args string) (any, error) {
	t.Helper()
	return callTool(t, taratest.NewOp(fc, testSubjectActor(), testPrincipalActor()), "cancel_appointment", args)
}

func TestCancel(t *testing.T) {
	for name, after := range map[string]string{
		"gone":      cancelGone,
		"nullified": strings.Replace(cancelListed, `"booking-1","status":"new"`, `"booking-1","status":"nullified"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			fc := cancelClient(t, true, after)
			got, err := runCancel(t, fc, cancelArgs)
			if err != nil {
				t.Fatalf("cancel failed: %v", err)
			}
			taratest.RequireJSON(t, "cancel", got, `{"status":"sent","operation":"cancel","completion":"completed"}`)
			if sent := bookSent(fc); sent != "appointments dr-cancel appointments" {
				t.Fatalf("requests = %s", sent)
			}
			taratest.RequireJSON(t, "cancel body", json.RawMessage(fc.Requests()[1].Body),
				`{"personalCode":"`+testSubject+`","appointmentId":"1.2.5_booking-1"}`)
		})
	}
}

// cancelAt is the list with the appointment this long after the test clock.
func cancelAt(ahead time.Duration) string {
	zone, err := time.LoadLocation(appointmentZone)
	if err != nil {
		panic(err)
	}
	op := taratest.NewOp(taratest.NewToolClient(newTestService(), "cancel_appointment", true), testSubjectActor(), testPrincipalActor())
	return strings.Replace(cancelListed, "2035-04-01T09:00:00", op.Now.Add(ahead).In(zone).Format(appointmentLayout), 1)
}

// TestCancelNotice checks that a visit just outside the notice is cancelled.
func TestCancelNotice(t *testing.T) {
	fc := cancelClient(t, true, cancelGone)
	list := cancelAt(25 * time.Hour)
	fc.OnFunc("appointments", func(tara.Request) (*tara.Response, error) {
		body := list
		if strings.Contains(bookSent(fc), "dr-cancel") {
			body = cancelGone
		}
		return &tara.Response{Status: 200, Body: []byte(body)}, nil
	})
	if _, err := runCancel(t, fc, cancelArgs); err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
}

// TestCancelSendsNothing covers the refusals that come before the request.
func TestCancelSendsNothing(t *testing.T) {
	for name, tc := range map[string]struct{ args, list, want string }{
		"bad id":        {`{"appointment_id":"x"}`, cancelListed, errCancelBadID.Error()},
		"not listed":    {cancelArgs, cancelGone, errCancelNotFound.Error()},
		"not updatable": {cancelArgs, strings.ReplaceAll(cancelListed, "true", "false"), errCancelClosed.Error()},
		"no flag":       {cancelArgs, strings.ReplaceAll(cancelListed, `,"isUpdatable":true`, ""), errCancelClosed.Error()},
		"cancelled":     {cancelArgs, strings.Replace(cancelListed, `"booking-1","status":"new"`, `"booking-1","status":"nullified"`, 1), errCancelNotFound.Error()},
		"too late":      {cancelArgs, cancelAt(23 * time.Hour), errCancelClosed.Error()},
		"no time":       {cancelArgs, strings.Replace(cancelListed, "2035-04-01T09:00:00", "", 1), errUnreadableAnswer().Error()},
		"repeated flag": {cancelArgs, strings.Replace(cancelListed, `"status":"new","eff`, `"isUpdatable":false,"eff`, 1), errUnreadableAnswer().Error()},
		"repeated id":   {cancelArgs, strings.Replace(cancelListed, "booking-2", "booking-1", 1), errUnreadableAnswer().Error()},
		"unreadable":    {cancelArgs, `{"result":null}`, errUnreadableAnswer().Error()},
	} {
		t.Run(name, func(t *testing.T) {
			fc := cancelClient(t, true, cancelGone)
			on(t, fc, "appointments", 200, tc.list)
			if got, err := runCancel(t, fc, tc.args); got != nil || err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %s", err, tc.want)
			}
			if sent := bookSent(fc); strings.Contains(sent, "dr-cancel") {
				t.Errorf("requests = %s, want no cancellation", sent)
			}
		})
	}
	fc := cancelClient(t, false, cancelGone)
	_, err := runCancel(t, fc, cancelArgs)
	if tara.CodeOf(err) != tara.CodeBadRequest || strings.Contains(bookSent(fc), "dr-cancel") {
		t.Errorf("cancel without write access: %v", err)
	}
}

// TestCancelOnce checks that the request is never repeated and that only the
// appointments list proves a cancellation.
func TestCancelOnce(t *testing.T) {
	unknown := "delivery_unknown: " + tara.CancelUnknownMessage
	for name, tc := range map[string]struct {
		spoil func(*taratest.FakeClient)
		after string
		want  string
	}{
		"lost":         {func(fc *taratest.FakeClient) { fc.FailTransport("dr-cancel") }, cancelGone, unknown},
		"500":          {func(fc *taratest.FakeClient) { fc.On("dr-cancel", 500, "private") }, cancelGone, unknown},
		"too late":     {func(fc *taratest.FakeClient) { fc.On("dr-cancel", 400, `{"code":"IS_NO_LONGER_EDITABLE"}`) }, cancelListed, errCancelClosed.Error()},
		"still listed": {func(*taratest.FakeClient) {}, cancelListed, unknown},
		"no ids":       {func(*taratest.FakeClient) {}, `{"result":[{}]}`, unknown},
		"two results":  {func(*taratest.FakeClient) {}, `{"result":[` + cancelOther + `],"result":[]}`, unknown},
		"list failed":  {func(*taratest.FakeClient) {}, "not json", unknown},
	} {
		t.Run(name, func(t *testing.T) {
			fc := cancelClient(t, true, tc.after)
			tc.spoil(fc)
			if got, err := runCancel(t, fc, cancelArgs); got != nil || err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %s", err, tc.want)
			}
			if n := strings.Count(bookSent(fc), "dr-cancel"); n != 1 {
				t.Errorf("sent %d cancellations, want 1", n)
			}
		})
	}
}
