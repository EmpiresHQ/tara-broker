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
			"months_back": {
				"type": "integer",
				"description": "How many months back to read registry bookings from, 0 to 60; the default is 12."
			},
			"months_ahead": {
				"type": "integer",
				"description": "How many months ahead to read registry bookings to, 0 to 24; the default is 12."
			}
		},
		"additionalProperties": false
	}`
	// appointmentsOutputSchema is the result of the appointments tool: one
	// key per portal call.
	appointmentsOutputSchema = `{
		"type": "object",
		"properties": {
			"appointments": {},
			"digital-registry-appointments": {}
		},
		"required": ["appointments", "digital-registry-appointments"]
	}`
	// defaultAppointmentsBack and defaultAppointmentsAhead are how far around
	// today the appointments tool reads registry bookings when the agent names
	// no window.
	defaultAppointmentsBack  = 12
	defaultAppointmentsAhead = 12
	// maxAppointmentsBack and maxAppointmentsAhead bound that window.
	maxAppointmentsBack  = 60
	maxAppointmentsAhead = 24
	referralsSchema      = `{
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
	// listOutputSchema is the result of every tool that returns a page of
	// contracts section 7. It is the same for all of them.
	listOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "items": {"type": "object"}},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"}
		},
		"required": ["items", "total", "offset", "complete"]
	}`
)

// The fields each list tool keeps, exactly as docs/plan/E4-projections.md lists
// them. Nothing else of the portal's answer reaches an agent.
var (
	// referralPaths are the fields of one referral.
	referralPaths = []string{
		"idRoot",
		"idExtension",
		"documentCode",
		"dateCreated",
		"serviceCode",
		"displayName",
		"validFrom",
		"validUntil",
		"status",
		"performer",
		"isBookableReferral",
		"isExpired",
	}
	// prescriptionPaths are the fields of one prescription.
	prescriptionPaths = []string{
		"prescriptionMeta.id",
		"prescriptionMeta.status",
		"prescriptionMeta.type",
		"prescriptionMeta.created",
		"prescriptionMeta.validFrom",
		"prescriptionMeta.validUntil",
		"prescriptionMeta.frequency",
		"prescriptionMeta.mandate",
		"creator.name",
		"creator.specialityCode",
		"creator.legalEntityName",
		"treatment.activeIngredients[].ingredientName",
		"treatment.activeIngredients[].amount",
		"treatment.diagnosis",
		"treatment.thirdLevelRhkDiagnosis",
		"treatment.explanations",
		"treatment.pharmaceuticalFormName",
		"treatment.usageInfo",
		"treatment.atcCode",
		"issued.issuedMedicationExtended[].medicationName",
		"issued.issuedMedicationExtended[].medicationAmount.medicationCount",
		"issued.issuedMedicationExtended[].medicationAmount.medicationUnit",
		"issued.issuedMedicationExtended[].medicationAmount.leftOverCount",
		"issued.issuedMedicationExtended[].medicationAmount.leftOverUnit",
		"issued.issuedDate",
		"treatmentLength",
		"prescribedAmount",
		"medicine",
	}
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
			"with the time, the place and the practitioner. Bookings made through the national " +
			"registry are in the second list, past and future.",
		InputSchema:  json.RawMessage(appointmentsSchema),
		OutputSchema: json.RawMessage(appointmentsOutputSchema),
		Handler:      handleAppointments,
	}
}

// referralsTool lists referrals to specialists.
func referralsTool() service.Tool {
	return service.Tool{
		Name: "referrals",
		Description: "Lists the referrals (saatekirjad) written for the person the call is made as, " +
			"with the service and how long the referral is valid.",
		InputSchema:  json.RawMessage(referralsSchema),
		OutputSchema: json.RawMessage(listOutputSchema),
		Handler:      handleReferrals,
	}
}

// prescriptionsTool lists prescriptions written and sold.
func prescriptionsTool() service.Tool {
	return service.Tool{
		Name: "prescriptions",
		Description: "Lists the prescriptions written and sold for the person the call is made as, " +
			"over the last months.",
		InputSchema:  json.RawMessage(prescriptionsSchema),
		OutputSchema: json.RawMessage(listOutputSchema),
		Handler:      handlePrescriptions,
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

// appointmentsArgs are the arguments of the appointments tool. Pointers tell
// "not given" from a value that happens to be zero.
type appointmentsArgs struct {
	MonthsBack  *int `json:"months_back"`
	MonthsAhead *int `json:"months_ahead"`
}

// handleAppointments lists the appointments of the operation's subject from
// both the classical appointments endpoint and the national registry, over a
// window around op.Now.
func handleAppointments(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in appointmentsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	back := defaultAppointmentsBack
	if in.MonthsBack != nil {
		if *in.MonthsBack < 0 || *in.MonthsBack > maxAppointmentsBack {
			return nil, tara.Errf(tara.CodeBadRequest, "months_back must be between 0 and 60")
		}
		back = *in.MonthsBack
	}
	ahead := defaultAppointmentsAhead
	if in.MonthsAhead != nil {
		if *in.MonthsAhead < 0 || *in.MonthsAhead > maxAppointmentsAhead {
			return nil, tara.Errf(tara.CodeBadRequest, "months_ahead must be between 0 and 24")
		}
		ahead = *in.MonthsAhead
	}
	from := addMonths(op.Now, -back).Format(dateLayout)
	to := addMonths(op.Now, ahead).Format(dateLayout)
	return collectAppointments(ctx, op, from, to)
}

// collectAppointments reads both appointment lists of the operation's subject
// and returns one object with one key per endpoint. The classical appointments
// are returned as the portal sent them; the registry bookings are projected. A
// 404 of one call keeps its key with an error and the other list is still
// returned. Any other error fails the whole tool.
func collectAppointments(ctx context.Context, op *tara.Op, from, to string) (any, error) {
	result := make(map[string]any, 2)

	appts, present, err := fetchResult(ctx, op, "appointments", nil)
	if err != nil {
		err = op.Refusal(ctx, err)
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			return nil, err
		}
		result["appointments"] = map[string]any{"error": string(tara.CodeResourceDenied)}
	} else {
		list, ok := appts.([]any)
		if !present || !ok {
			return nil, errUnreadableAnswer()
		}
		result["appointments"] = list
	}

	q := url.Values{"dateFrom": []string{from}, "dateTo": []string{to}}
	registry, present, err := fetchResult(ctx, op, "digital-registry-appointments", q)
	if err != nil {
		err = op.Refusal(ctx, err)
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			return nil, err
		}
		result["digital-registry-appointments"] =
			map[string]any{"error": string(tara.CodeResourceDenied)}
	} else {
		list, ok := registry.([]any)
		if !present || !ok {
			return nil, errUnreadableAnswer()
		}
		items := make([]any, len(list))
		for i, item := range list {
			items[i] = projectRegistryAppointment(item)
		}
		result["digital-registry-appointments"] = items
	}

	size, err := jsonSize(result)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return result, nil
}

// handleReferrals lists the referrals of the operation's subject.
func handleReferrals(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in listArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return fetchList(ctx, op, "referrals", nil, in.offsetOrZero(), referralPaths)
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
	return fetchList(ctx, op, "prescriptions", q, offset, prescriptionPaths)
}

// fetchList reads a list endpoint as the operation's subject and returns its
// envelope. Every item is narrowed to paths, exactly as docs/plan/E4-projections.md
// lists them; with no paths the portal's objects are returned as they are
// (appointments are kept whole until one has been seen).
func fetchList(ctx context.Context, op *tara.Op, endpoint string, q url.Values, offset int, paths []string) (any, error) {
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
	items := answer.Result
	if len(paths) > 0 {
		items = make([]any, len(answer.Result))
		for i, item := range answer.Result {
			items[i] = pick(item, paths...)
		}
	}
	return listResult(items, offset, listLimit)
}
