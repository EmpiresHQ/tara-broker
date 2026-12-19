package health

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// workSchema is the hand-written input schema of the work tool. Every
	// property is described and no other key is accepted.
	workSchema = `{
		"type": "object",
		"properties": {
			"since": {
				"type": "string",
				"description": "The first day to read assessments from, in YYYY-MM-DD form; the default is 2020-01-01."
			}
		},
		"additionalProperties": false
	}`
	// defaultSince is the first day the work tool reads from when the agent
	// names no date.
	defaultSince = "2020-01-01"
	// workOutputSchema is the result of the work tool: one key per portal call.
	workOutputSchema = `{
		"type": "object",
		"properties": {
			"work-incapacity": {},
			"work-ability": {}
		},
		"required": ["work-incapacity", "work-ability"]
	}`
)

// workIncapacityPaths are the fields of the work incapacity certificates the
// work tool keeps, exactly as docs/plan/E4-projections.md lists them. Nothing
// else of the portal's answer reaches an agent. The work-ability answer holds
// no fixed shape in the fixture, so E4-S1 keeps that whole answer as the portal
// sent it.
var workIncapacityPaths = []string{
	"metadata",
	"workIncapacities[].id",
	"workIncapacities[].periodStart",
	"workIncapacities[].periodEnd",
	"workIncapacities[].periodInDays",
	"workIncapacities[].closedAt",
	"workIncapacities[].type",
	"workIncapacities[].reason",
	"workIncapacities[].status",
	"workIncapacities[].benefit.compensatedDays",
	"workIncapacities[].benefit.compensatedPayDifferenceDays",
	"workIncapacities[].benefit.compensationRate",
	"workIncapacities[].benefit.dailyBenefit",
	"workIncapacities[].benefit.dailyIncomeWithCompensation",
	"workIncapacities[].benefit.monthlyIncome",
	"workIncapacities[].benefit.paymentAmount",
	"workIncapacities[].benefit.paymentDate",
	"workIncapacities[].benefit.totalAmountWithIncomeTax",
	"workIncapacities[].benefit.incomeTaxAmount",
	"workIncapacities[].benefit.withheldCorrectionAmount",
	"workIncapacities[].easierWork",
	"workIncapacities[].healthCareProviderName",
	"workIncapacities[].doctorName",
	"workIncapacities[].countOfDocuments",
}

// workTool reports the work incapacity certificates and the work ability
// assessments of the person the call is made as.
func workTool() service.Tool {
	return service.Tool{
		Name: "work",
		Description: "Reports the work incapacity certificates and the work ability assessments " +
			"of the person the call is made as: the sick-leave periods with their benefit, and " +
			"the capacity assessments since a given day.",
		InputSchema:  json.RawMessage(workSchema),
		OutputSchema: json.RawMessage(workOutputSchema),
		Handler:      handleWork,
	}
}

// workArgs are the arguments of the work tool. A pointer tells "not given" from
// a value.
type workArgs struct {
	Since *string `json:"since"`
}

// handleWork reads the work incapacity certificates and the work ability
// assessments of the operation's subject. The since date is the startDate query
// parameter of work-ability, the one endpoint of the two whose row in the
// endpoint table declares it; work-incapacity takes no query.
func handleWork(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in workArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	since := defaultSince
	if in.Since != nil {
		if !isDate(*in.Since) {
			return nil, errBadSince()
		}
		since = *in.Since
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "work-incapacity",
			paths:    workIncapacityPaths,
			shape:    shapeObject,
		},
		portalCall{
			endpoint: "work-ability",
			query:    url.Values{"startDate": []string{since}},
			shape:    shapeList,
		},
	)
}

// isDate reports whether s is a real calendar day written as YYYY-MM-DD and
// nothing else.
func isDate(s string) bool {
	parsed, err := time.Parse(dateLayout, s)
	if err != nil {
		return false
	}
	return parsed.Format(dateLayout) == s
}

// errBadSince is the answer to a since argument that is not a date in
// YYYY-MM-DD form.
func errBadSince() error {
	return tara.Errf(tara.CodeBadRequest, "since must be a date in YYYY-MM-DD form")
}
