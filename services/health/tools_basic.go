package health

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The input schemas are hand written, one per tool. A tool without arguments
// still declares an object with no properties, so that every key an agent
// sends can be refused.
const (
	whoamiSchema = `{
		"type": "object",
		"properties": {},
		"additionalProperties": false
	}`
	appointmentsSchema = `{
		"type": "object",
		"properties": {
			"offset": {
				"type": "integer",
				"description": "How many appointments to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	referralsSchema = `{
		"type": "object",
		"properties": {
			"offset": {
				"type": "integer",
				"description": "How many referrals to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	prescriptionsSchema = `{
		"type": "object",
		"properties": {
			"months": {
				"type": "integer",
				"description": "How many months back to read, 1 to 120; the default is 12."
			},
			"offset": {
				"type": "integer",
				"description": "How many prescriptions to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
)

// whoamiTool reports who the session is acting as.
func whoamiTool() service.Tool {
	return service.Tool{
		Name: "whoami",
		Description: "Reports who the call is made as: the person whose records are read, " +
			"and how that person relates to the one who logged in.",
		InputSchema: json.RawMessage(whoamiSchema),
		Handler:     handleWhoami,
	}
}

// appointmentsTool lists booked appointments.
func appointmentsTool() service.Tool {
	return service.Tool{
		Name: "appointments",
		Description: "Lists the appointments booked for the person the call is made as, " +
			"with the time, the place and the practitioner.",
		InputSchema: json.RawMessage(appointmentsSchema),
		Handler:     handleAppointments,
	}
}

// referralsTool lists referrals to specialists.
func referralsTool() service.Tool {
	return service.Tool{
		Name: "referrals",
		Description: "Lists the referrals (saatekirjad) written for the person the call is made as, " +
			"with the service and how long the referral is valid.",
		InputSchema: json.RawMessage(referralsSchema),
		Handler:     handleReferrals,
	}
}

// prescriptionsTool lists prescriptions written and sold.
func prescriptionsTool() service.Tool {
	return service.Tool{
		Name: "prescriptions",
		Description: "Lists the prescriptions written and sold for the person the call is made as, " +
			"over the last months.",
		InputSchema: json.RawMessage(prescriptionsSchema),
		Handler:     handlePrescriptions,
	}
}

// listArgs are the arguments of a paged list tool. A missing offset is 0;
// a pointer tells "not given" from "given as 0".
type listArgs struct {
	Offset *int `json:"offset"`
}

// offsetOrZero is the offset the agent asked for.
func (a listArgs) offsetOrZero() int {
	if a.Offset == nil {
		return 0
	}
	return *a.Offset
}

// prescriptionsArgs are the arguments of the prescriptions tool.
type prescriptionsArgs struct {
	Months *int `json:"months"`
	Offset *int `json:"offset"`
}

// whoamiResult is what the whoami tool returns: the verified subject, plus
// what the portal says the session may do, when the answer holds those fields
// at all. RawMessage keeps an answer of null a null and not a missing field.
type whoamiResult struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Relation    string          `json:"relation"`
	Permissions json.RawMessage `json:"permissions,omitempty"`
	Roles       json.RawMessage `json:"roles,omitempty"`
}

// handleWhoami reports the identity the call is made as. The identity comes
// from the operation, which the core has verified; the portal answer adds only
// the permissions and roles.
func handleWhoami(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// whoami takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}

	var answer struct {
		Permissions json.RawMessage `json:"permissions"`
		Roles       json.RawMessage `json:"roles"`
	}
	if err := fetch(ctx, op, "current-user", nil, nil, &answer); err != nil {
		return nil, err
	}
	res := whoamiResult{
		ID:          op.Subject.ID,
		Name:        op.Subject.Name,
		Relation:    op.Subject.Relation,
		Permissions: answer.Permissions,
		Roles:       answer.Roles,
	}
	// The permissions and roles of a real account are the portal's to size, so
	// the answer is measured before it is handed to an agent.
	if size, err := jsonSize(res); err != nil {
		return nil, err
	} else if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return res, nil
}

// handleAppointments lists the appointments of the operation's subject.
func handleAppointments(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in listArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return fetchList(ctx, op, "appointments", nil, in.offsetOrZero())
}

// handleReferrals lists the referrals of the operation's subject.
func handleReferrals(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in listArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return fetchList(ctx, op, "referrals", nil, in.offsetOrZero())
}

// handlePrescriptions lists the prescriptions of the operation's subject over
// the last months.
func handlePrescriptions(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in prescriptionsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}

	months := defaultMonths
	if in.Months != nil {
		months = *in.Months
	}
	from, to := window(op.Now, months)
	q := url.Values{
		"startDate":    []string{from},
		"endDate":      []string{to},
		"requestTypes": []string{prescriptionRequestTypes},
	}

	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	return fetchList(ctx, op, "prescriptions", q, offset)
}

// fetchList reads a list endpoint as the operation's subject and returns its
// envelope. items are the portal's objects as they are; the projection of E4-T4
// narrows them.
func fetchList(ctx context.Context, op *tara.Op, endpoint string, q url.Values, offset int) (any, error) {
	if offset < 0 {
		// The offset is ours to check: there is no list to read it against
		// before the request, and a negative one can never be honoured.
		return nil, errOffsetOutOfRange()
	}
	var answer struct {
		Result []any `json:"result"`
	}
	if err := fetch(ctx, op, endpoint, nil, q, &answer); err != nil {
		return nil, err
	}
	return listResult(answer.Result, offset, listLimit)
}
