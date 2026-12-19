package health

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// certificatesSchema is the hand-written input schema of the certificates
	// tool. The id is optional and no other key is accepted.
	certificatesSchema = `{
		"type": "object",
		"properties": {
			"id": {
				"type": "string",
				"description": "The id of one health certificate from the cards: the id root of the certificate and its extension, joined by an underscore. Leave it out to list the cards."
			}
		},
		"additionalProperties": false
	}`
	// certificatesOutputSchema is the result of the certificates tool: either
	// the cards or one document.
	certificatesOutputSchema = `{"type": "object"}`
)

// cardPaths are the fields of one card, exactly as docs/plan/E4-projections.md
// lists them. Nothing else of the portal's answer reaches an agent.
var cardPaths = []string{
	"type",
	"healthCertificate",
	"workAbility",
	"workIncapacity",
	"healthHistory",
	"europeanHealthInsuranceCard",
	"voluntaryInsurance",
	"advancedHealthcareDirective",
}

// certificatePaths are the fields of one health certificate, exactly as
// docs/plan/E4-projections.md lists them. Nothing else of the portal's answer
// reaches an agent.
var certificatePaths = []string{
	"certificate.id",
	"certificate.status",
	"certificate.validFrom",
	"certificate.validUntil",
	"certificate.creationTime",
	"certificate.person.name",
	"certificate.person.organization",
	"certificate.declarationStatus",
	"certificate.declarationId",
	"certificate.declarationFilledCode",
	"certificate.diagnoses[].date",
	"certificate.diagnoses[].code",
	"certificate.diagnoses[].name",
	"certificate.diagnoses[].contraindications",
	"certificate.prescriptions",
	"certificate.operations",
	"certificate.analyses.findings[].date",
	"certificate.analyses.findings[].name",
	"certificate.analyses.findings[].description",
	"certificate.analyses.findings[].result",
	"certificate.analyses.findings[].areasOfUse",
	"certificate.analyses.findings[].subAnalyses[].date",
	"certificate.analyses.findings[].subAnalyses",
	"certificate.analyses.findings[].subAnalyses[].name",
	"certificate.analyses.findings[].subAnalyses[].description",
	"certificate.analyses.findings[].subAnalyses[].result",
	"certificate.analyses.findings[].subAnalyses[].areasOfUse",
	"certificate.analyses.findings[].subAnalyses[].subAnalyses",
	"certificate.analyses.indicators[].date",
	"certificate.analyses.indicators[].name",
	"certificate.analyses.indicators[].description",
	"certificate.analyses.indicators[].result",
	"certificate.analyses.indicators[].areasOfUse",
	"certificate.analyses.indicators[].subAnalyses",
	"certificate.objectiveFindings[].date",
	"certificate.objectiveFindings[].name",
	"certificate.objectiveFindings[].description",
	"certificate.objectiveFindings[].result",
	"certificate.objectiveFindings[].areasOfUse",
	"certificate.objectiveFindings[].subAnalyses",
	"certificate.functions[].date",
	"certificate.functions[].name",
	"certificate.functions[].description",
	"certificate.functions[].result",
	"certificate.functions[].areasOfUse",
	"certificate.functions[].subAnalyses",
	"decisions[].id",
	"decisions[].status",
	"decisions[].areaOfUse",
	"decisions[].decision",
	"decisions[].validFrom",
	"decisions[].validUntil",
	"decisions[].patient.name",
	"decisions[].patient.organization",
	"decisions[].author",
	"decisions[].organization.name",
	"declaration.id",
	"declaration.status",
	"declaration.validFrom",
	"declaration.validUntil",
	"declaration.person.name",
	"declaration.person.organization",
	"declaration.dataEnterer.name",
	"declaration.dataEnterer.organization",
	"declaration.author.name",
	"declaration.author.organization",
	"declaration.sections[].code",
	"declaration.sections[].name",
	"declaration.sections[].answers",
	"declaration.sections[].relatedProcedures",
	"declaration.sections[].relatedProcedures[].type",
	"declaration.sections[].relatedProcedures[].code",
	"declaration.sections[].relatedProcedures[].name",
	"declaration.sections[].relatedProcedures[].start",
	"declaration.sections[].relatedProcedures[].end",
}

// certificatesTool reports the health certificates and cards of the person the
// call is made as.
func certificatesTool() service.Tool {
	return service.Tool{
		Name: "certificates",
		Description: "Lists the health certificate cards of the person the call is made as " +
			"(the driver's certificate and the other cards of the dashboard), or reads one " +
			"health certificate in full when an id is given.",
		InputSchema:  json.RawMessage(certificatesSchema),
		OutputSchema: json.RawMessage(certificatesOutputSchema),
		Handler:      handleCertificates,
	}
}

// certificatesArgs are the arguments of the certificates tool. A pointer tells
// "no id given" from an id.
type certificatesArgs struct {
	ID *string `json:"id"`
}

// handleCertificates lists the cards, or reads the one certificate the id
// names. A certificate is never cut: one that does not fit is refused whole.
func handleCertificates(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in certificatesArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if in.ID == nil {
		return certificateCards(ctx, op)
	}
	if strings.TrimSpace(*in.ID) == "" {
		// An empty id names no document, and the client would refuse an empty
		// path argument; say so here and send nothing.
		return nil, tara.Errf(tara.CodeBadRequest, "id must not be blank")
	}
	return certificateDocument(ctx, op, *in.ID)
}

// certificateCards reads the cards of the quicklinks endpoint and projects
// them under one key. The cards are not paged, so an answer that does not fit
// is refused whole instead of being cut.
func certificateCards(ctx context.Context, op *tara.Op) (any, error) {
	cards, present, err := fetchResult(ctx, op, "quicklinks", nil)
	if err != nil {
		return nil, err
	}
	list, ok := cards.([]any)
	if !present || !ok {
		// Projecting anything but a list would hand the agent cards the
		// portal never sent.
		return nil, errUnreadableAnswer()
	}
	projected := make([]any, len(list))
	for i, card := range list {
		projected[i] = pick(card, cardPaths...)
	}
	result := map[string]any{"cards": projected}
	size, err := jsonSize(result)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return result, nil
}

// certificateDocument reads one health certificate of the operation's subject
// through the id the agent gave.
func certificateDocument(ctx context.Context, op *tara.Op, id string) (any, error) {
	var answer struct {
		Result map[string]any `json:"result"`
	}
	if err := fetch(ctx, op, "health-certificate", map[string]string{"id": id}, nil, &answer); err != nil {
		return nil, err
	}
	if answer.Result == nil {
		// A null or missing result names no document. Projecting it would hand
		// the agent an empty certificate as if the portal had confirmed one.
		return nil, errUnreadableAnswer()
	}
	document := pick(answer.Result, certificatePaths...)
	size, err := jsonSize(document)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "document too large")
	}
	return document, nil
}
