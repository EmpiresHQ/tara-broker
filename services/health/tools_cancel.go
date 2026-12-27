package health

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	cancelTool = "cancel_appointment"
	cancelName = "dr-cancel"

	// The portal writes appointment times as Estonian local time.
	appointmentLayout = "2006-01-02T15:04:05"
	appointmentZone   = "Europe/Tallinn"
	// cancelNotice is how long before the visit the portal stops offering it.
	cancelNotice = 24 * time.Hour
)

const cancelSchema = `{
	"type": "object",
	"properties": {
		"appointment_id": {"type": "string", "description": "The id of the appointment from the appointments or book tool, unchanged."}
	},
	"required": ["appointment_id"],
	"additionalProperties": false
}`

var (
	errCancelBadID    = tara.Errf(tara.CodeBadRequest, "appointment_id must be the id of an appointment from the appointments tool")
	errCancelNotFound = tara.Errf(tara.CodeBadRequest, "no such appointment; nothing was cancelled")
	errCancelClosed   = tara.Errf(tara.CodeBadRequest,
		"this appointment can only be cancelled through the clinic; nothing was cancelled")
	errCancelUnknown = tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.CancelUnknownMessage)
)

func cancelAppointmentTool() service.Tool {
	return service.Tool{
		Name: cancelTool,
		Description: "Cancels one booked appointment of the person the call is made as; this cannot be undone. " +
			"Tell the owner the time, place and doctor and cancel only after they agree to cancel exactly that one. " +
			"Within 24 hours of the visit only the clinic can cancel. Never repeat a failed call: check the appointments tool first.",
		InputSchema:  json.RawMessage(cancelSchema),
		OutputSchema: json.RawMessage(`{"type":"object"}`),
		Write:        true,
		Handler:      handleCancel,
	}
}

// handleCancel cancels one listed appointment. The request is sent at most once
// and only for an appointment the portal lists and lets the person change.
func handleCancel(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	var in struct {
		AppointmentID string `json:"appointment_id"`
	}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if _, ok := splitPortalID(in.AppointmentID); !ok {
		return nil, errCancelBadID
	}
	item, err := listedAppointment(ctx, op, in.AppointmentID)
	if err != nil {
		return nil, err
	}
	if item == nil || stringAt(item, "status") == "nullified" {
		return nil, errCancelNotFound
	}
	if updatable, _ := lookupPath(item, "isUpdatable"); updatable != true {
		return nil, errCancelClosed
	}
	zone, err := time.LoadLocation(appointmentZone)
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "the time zone of the appointment is not available")
	}
	starts, err := time.ParseInLocation(appointmentLayout, stringAt(item, "effectiveTime"), zone)
	if err != nil {
		return nil, errUnreadableAnswer()
	}
	now := op.Now
	if now.IsZero() {
		now = tara.RealClock{}.Now()
	}
	if starts.Sub(now) < cancelNotice {
		return nil, errCancelClosed
	}

	body, err := json.Marshal(map[string]string{"personalCode": op.Subject.ID, "appointmentId": in.AppointmentID})
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "could not build the request")
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: cancelName,
		Header:   http.Header{"Accept": {acceptAny}, "Content-Type": {contentTypeJSON}},
		Body:     body,
	})
	switch tara.CodeOf(err) {
	case tara.CodeDenied, tara.CodeBadRequest:
		return nil, err // refused before anything was sent
	}
	if err != nil || resp == nil {
		return nil, errCancelUnknown
	}
	if resp.Status < 200 || resp.Status >= 300 {
		switch portalErrorCode(resp.Body) {
		case "IS_NO_LONGER_EDITABLE", "APPOINTMENT_NOT_EDITABLE", "RECURRING_APPOINTMENT_NOT_EDITABLE":
			return nil, errCancelClosed
		}
		return nil, errCancelUnknown
	}
	// The measured answer is an empty 204. A broken body is not accepted, and
	// only the list proves the cancellation.
	if len(bytes.TrimSpace(resp.Body)) > 0 && !json.Valid(resp.Body) {
		return nil, errCancelUnknown
	}
	left, err := listedAppointment(ctx, op, in.AppointmentID)
	if err != nil || (left != nil && stringAt(left, "status") != "nullified") {
		return nil, errCancelUnknown
	}
	return service.Delivery{Status: "sent", Operation: "cancel", Completion: "completed"}, nil
}

// listedAppointment returns the item of the appointments list with this id, or
// nil when the list does not hold it. The list is evidence that an appointment
// is gone, so a repeated key, an entry without an id or a repeated id is an error.
func listedAppointment(ctx context.Context, op *tara.Op, id string) (any, error) {
	value, present, ambiguous, err := fetchResultRaw(ctx, op, "appointments", nil)
	if err != nil {
		return nil, err
	}
	list, ok := value.([]any)
	if !present || !ok || ambiguous {
		return nil, errUnreadableAnswer()
	}
	var found any
	seen := map[string]bool{}
	for _, item := range list {
		itemID := appointmentID(item)
		if itemID == "" || seen[itemID] {
			return nil, errUnreadableAnswer()
		}
		seen[itemID] = true
		if itemID == id {
			found = item
		}
	}
	return found, nil
}
