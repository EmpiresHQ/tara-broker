package fines

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// noArgumentsSchema is the input schema of a tool that takes no arguments.
	noArgumentsSchema = `{
		"type": "object",
		"properties": {},
		"additionalProperties": false
	}`
	whoamiSchema = `{
		"type": "object",
		"properties": {
			"personal_code": {"type": "string"},
			"name": {"type": "string"}
		},
		"required": ["personal_code", "name"]
	}`
	finesSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"note": {"type": "string"},
			"person": {
				"type": "object",
				"properties": {
					"code": {"type": "string"},
					"name": {"type": "string"},
					"fines": {"type": "array", "items": {"type": "object"}}
				},
				"required": ["code", "name", "fines"]
			},
			"companies": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"code": {"type": "string"},
						"name": {"type": "string"},
						"legal_form": {"type": "string"},
						"fines": {"type": "array", "items": {"type": "object"}}
					},
					"required": ["code", "name", "legal_form", "fines"]
				}
			}
		},
		"required": ["status", "note", "person", "companies"]
	}`
	fineInputSchema = `{
		"type": "object",
		"properties": {
			"number": {
				"type": "string",
				"description": "The warning fine number (trahviteateNr), 1 to 40 letters, digits or hyphens."
			}
		},
		"required": ["number"],
		"additionalProperties": false
	}`
	fineOutputSchema = `{
		"type": "object",
		"properties": {
			"confirmed": {"type": "string"},
			"fine": {"type": "object"}
		},
		"required": ["confirmed", "fine"]
	}`
	// resultLimit keeps room below tara.ResultLimit for the router's envelope.
	resultLimit = tara.ResultLimit - 2048
	// fineEffect is the fixed label of the E11 acknowledgement exception: fine
	// is the only read-grant tool that confirms receipt.
	fineEffect = "acknowledges receipt"
)

// The tool descriptions. They all state what the plugin does and that it never
// pays; fines lists the statuses and fine explains the confirmation.
const (
	baseDescription   = "Reads the warning fines (hoiatustrahv) of the logged-in person and of the companies they represent. It does not pay."
	whoamiDescription = baseDescription +
		" This tool reports the logged-in person's personal code and name."
	finesDescription = baseDescription +
		" Status: KATTESAAMATA unopened/unpaid; TASUMATA unpaid; LAEKUMISE_OOTEL paying;" +
		" JOUSTUNUD overdue unacknowledged; JOUSTUNUD_KINNITATUD overdue, may reach bailiff;" +
		" JOUSTUNUD_TASUTUD overdue, paying. A KATTESAAMATA fine has not been opened by its owner yet;" +
		" details may be unavailable."
	fineDescription = baseDescription +
		" Opening a fine that was not opened before confirms to the police that it was received," +
		" exactly as the portal's own page does; `confirmed` in the answer says whether that happened."
)

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{whoamiTool(), finesTool(), fineTool()}
}

// checkOp rejects an operation that cannot be carried out.
func checkOp(op *tara.Op) error {
	if op == nil || op.Client == nil {
		return tara.Errf(tara.CodeBadRequest, "no operation")
	}
	return nil
}

// checkSize refuses a result that would not fit under the agent limit.
func checkSize(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return errUnreadableAnswer
	}
	if len(encoded) > resultLimit {
		return errResultTooLarge
	}
	return nil
}

// rawList keeps an empty list an empty JSON array and not null.
func rawList(list []json.RawMessage) []json.RawMessage {
	if list == nil {
		return []json.RawMessage{}
	}
	return list
}

// rawGroup is one addressee group as the portal sends it.
type rawGroup struct {
	AdressaatNimetus    string          `json:"adressaatNimetus"`
	AdresaatKood        string          `json:"adresaatKood"`
	AdressaatNimi       string          `json:"adressaatNimi"`
	JuriidilineVormEnum string          `json:"juriidilineVormEnum"`
	Info                string          `json:"info"`
	TrahvidList         json.RawMessage `json:"trahvidList"`
}

// parsedGroup is a validated addressee group.
type parsedGroup struct {
	Code      string
	Name      string
	LegalForm string
	Info      string
	Fines     []json.RawMessage
}

// isJSONObject reports whether raw is one JSON object.
func isJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed)
}

// parseGroupRaw validates one addressee group. The portal has two name fields;
// either one may be the filled one. Fines stay raw JSON objects, byte for byte.
func parseGroupRaw(raw json.RawMessage, requireLegalForm bool) (parsedGroup, error) {
	if !isJSONObject(raw) {
		return parsedGroup{}, errUnreadableAnswer
	}
	var g rawGroup
	if err := json.Unmarshal(raw, &g); err != nil {
		return parsedGroup{}, errUnreadableAnswer
	}
	name := g.AdressaatNimetus
	if name == "" {
		name = g.AdressaatNimi
	}
	if g.AdresaatKood == "" || name == "" {
		return parsedGroup{}, errUnreadableAnswer
	}
	if requireLegalForm && g.JuriidilineVormEnum == "" {
		return parsedGroup{}, errUnreadableAnswer
	}
	fines, err := parseFinesList(g.TrahvidList)
	if err != nil {
		return parsedGroup{}, err
	}
	return parsedGroup{
		Code:      g.AdresaatKood,
		Name:      name,
		LegalForm: g.JuriidilineVormEnum,
		Info:      g.Info,
		Fines:     fines,
	}, nil
}

// parseFinesList validates a trahvidList array whose entries are JSON objects.
func parseFinesList(raw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errUnreadableAnswer
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil || items == nil {
		return nil, errUnreadableAnswer
	}
	for _, item := range items {
		if !isJSONObject(item) {
			return nil, errUnreadableAnswer
		}
	}
	if len(items) == 0 {
		return []json.RawMessage{}, nil
	}
	return items, nil
}

// parseCompanies validates the jurTrahvidGruppList array of groups.
func parseCompanies(raw json.RawMessage) ([]parsedGroup, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errUnreadableAnswer
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err != nil || entries == nil {
		return nil, errUnreadableAnswer
	}
	out := make([]parsedGroup, 0, len(entries))
	for _, entry := range entries {
		g, err := parseGroupRaw(entry, true)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// finesData is the validated data object of GET /api/trahviteated. Accepted
// is false for an explicitly invalid or rejected envelope; its shape is still
// projected unchanged.
type finesData struct {
	Status    string
	Accepted  bool
	Person    parsedGroup
	Companies []parsedGroup
}

// finesStatusAccepted reports whether a response validation status names an
// accepted fines answer rather than a refusal.
func finesStatusAccepted(status string) bool {
	return status == "OK" || status == "OK_NO_DATA"
}

// fetchFines reads GET /api/trahviteated and validates its shape.
func fetchFines(ctx context.Context, c tara.Client) (*finesData, error) {
	resp, err := doJSON(ctx, c, "fines", nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case http.StatusInternalServerError:
		// The portal answers 500 when there is no session.
		return nil, errMaybeExpiredUpstream()
	case http.StatusNotFound:
		return nil, tara.Errf(tara.CodeResourceDenied, "not found")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	var answer struct {
		Valid *bool `json:"valid"`
		Data  *struct {
			ResponseValidationEnum string          `json:"responseValidationEnum"`
			EraTrahvidGrupp        json.RawMessage `json:"eraTrahvidGrupp"`
			JurTrahvidGruppList    json.RawMessage `json:"jurTrahvidGruppList"`
		} `json:"data"`
	}
	if err := decodeOne(resp.Body, &answer); err != nil || answer.Data == nil {
		return nil, errUnreadableAnswer
	}
	if answer.Data.ResponseValidationEnum == "" {
		return nil, errUnreadableAnswer
	}
	person, err := parseGroupRaw(answer.Data.EraTrahvidGrupp, false)
	if err != nil {
		return nil, err
	}
	companies, err := parseCompanies(answer.Data.JurTrahvidGruppList)
	if err != nil {
		return nil, err
	}
	accepted := (answer.Valid == nil || *answer.Valid) &&
		finesStatusAccepted(answer.Data.ResponseValidationEnum)
	return &finesData{
		Status:    answer.Data.ResponseValidationEnum,
		Accepted:  accepted,
		Person:    person,
		Companies: companies,
	}, nil
}

// whoamiResult is the answer of the whoami tool.
type whoamiResult struct {
	PersonalCode string `json:"personal_code"`
	Name         string `json:"name"`
}

// whoamiTool reports the logged-in person.
func whoamiTool() service.Tool {
	return service.Tool{
		Name:         "whoami",
		Description:  whoamiDescription,
		InputSchema:  json.RawMessage(noArgumentsSchema),
		OutputSchema: json.RawMessage(whoamiSchema),
		Handler:      handleWhoami,
	}
}

// handleWhoami reports the person the session is logged in as.
func handleWhoami(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	data, err := fetchFines(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	res := whoamiResult{PersonalCode: data.Person.Code, Name: data.Person.Name}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	// The person group of the fines answer is verified self evidence only when
	// it names the authenticated person; companies and any other code are
	// never reported as the registry owner.
	if data.Accepted && data.Person.Code == op.Subject.ID &&
		(op.Principal.ID == "" || data.Person.Code == op.Principal.ID) {
		actor := tara.Actor{
			ID:       data.Person.Code,
			Name:     data.Person.Name,
			Kind:     "person",
			Relation: "SELF",
		}
		if err := tara.ReportSelf(op.Client, actor, ""); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// finesPerson is the person's part of the fines result.
type finesPerson struct {
	Code  string            `json:"code"`
	Name  string            `json:"name"`
	Fines []json.RawMessage `json:"fines"`
}

// finesCompany is one company's part of the fines result.
type finesCompany struct {
	Code      string            `json:"code"`
	Name      string            `json:"name"`
	LegalForm string            `json:"legal_form"`
	Fines     []json.RawMessage `json:"fines"`
}

// finesResult is the answer of the fines tool.
type finesResult struct {
	Status    string         `json:"status"`
	Note      string         `json:"note"`
	Person    finesPerson    `json:"person"`
	Companies []finesCompany `json:"companies"`
}

// finesTool lists the warning fines of the person and the companies.
func finesTool() service.Tool {
	return service.Tool{
		Name:         "fines",
		Description:  finesDescription,
		InputSchema:  json.RawMessage(noArgumentsSchema),
		OutputSchema: json.RawMessage(finesSchema),
		Handler:      handleFines,
	}
}

// handleFines lists the warning fines of the person and the companies.
func handleFines(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	data, err := fetchFines(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	res := finesResult{
		Status: data.Status,
		Note:   data.Person.Info,
		Person: finesPerson{
			Code:  data.Person.Code,
			Name:  data.Person.Name,
			Fines: rawList(data.Person.Fines),
		},
		Companies: make([]finesCompany, 0, len(data.Companies)),
	}
	for _, g := range data.Companies {
		res.Companies = append(res.Companies, finesCompany{
			Code:      g.Code,
			Name:      g.Name,
			LegalForm: g.LegalForm,
			Fines:     rawList(g.Fines),
		})
	}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

// fineArgs are the arguments of the fine tool.
type fineArgs struct {
	Number string `json:"number"`
}

// validFineNumber accepts 1 to 40 letters, digits and hyphens.
func validFineNumber(s string) bool {
	if len(s) < 1 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z',
			ch >= '0' && ch <= '9', ch == '-':
		default:
			return false
		}
	}
	return true
}

// fineResult is the answer of the fine tool.
type fineResult struct {
	Confirmed string          `json:"confirmed"`
	Fine      json.RawMessage `json:"fine"`
}

// fineEnvelope is the portal's answer to a single fine call. Valid is a
// pointer so that a missing or null valid field is refused instead of read as
// false.
type fineEnvelope struct {
	Valid *bool           `json:"valid"`
	Msg   json.RawMessage `json:"msg"`
	Data  json.RawMessage `json:"data"`
}

// fineCall sends one fine request, checks its status and decodes the envelope.
// A refusal is returned to the caller, who decides whether it is final.
func fineCall(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, body []byte) (*fineEnvelope, error) {
	resp, err := doJSON(ctx, c, endpoint, pathArgs, body)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case http.StatusNotFound:
		return nil, tara.Errf(tara.CodeBadRequest, "unknown fine number")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	var envelope fineEnvelope
	if err := decodeOne(resp.Body, &envelope); err != nil || envelope.Valid == nil {
		return nil, errUnreadableAnswer
	}
	return &envelope, nil
}

// fineDataFields are the fields of the data object the fine tool branches on.
type fineDataFields struct {
	TrahvStaatusEnum       string `json:"trahvStaatusEnum"`
	ResponseValidationEnum string `json:"responseValidationEnum"`
}

// fineTool reads one fine and sends the confirmation the page would send.
func fineTool() service.Tool {
	return service.Tool{
		Name:         "fine",
		Description:  fineDescription,
		InputSchema:  json.RawMessage(fineInputSchema),
		OutputSchema: json.RawMessage(fineOutputSchema),
		Handler:      handleFine,
		Effect:       fineEffect,
	}
}

// handleFine reads one fine and confirms it when the portal says it needs it.
func handleFine(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in fineArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if !validFineNumber(in.Number) {
		return nil, tara.Errf(tara.CodeBadRequest, "invalid fine number")
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	envelope, err := fineCall(ctx, op.Client, "fine", map[string]string{"nr": in.Number}, nil)
	if err != nil {
		return nil, err
	}
	if !*envelope.Valid {
		reason := refusalReason(envelope.Msg, envelope.Data)
		if reason == "OK_NOT_ACCEPTED" {
			return confirmFine(ctx, op.Client, "received", in.Number)
		}
		return nil, refusedFine(reason)
	}

	fields, err := dataFields(envelope.Data)
	if err != nil {
		return nil, err
	}
	switch fields.TrahvStaatusEnum {
	case "KATTESAAMATA":
		return confirmFine(ctx, op.Client, "received", in.Number)
	case "JOUSTUNUD":
		return confirmFine(ctx, op.Client, "noted", in.Number)
	}
	return fineAnswer("", envelope.Data)
}

// confirmFine sends one PUT confirmation for the fine and returns its data.
func confirmFine(ctx context.Context, c tara.Client, confirmed, number string) (any, error) {
	body, err := json.Marshal(struct {
		Number string `json:"trahviteateNr"`
	}{Number: number})
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "could not build the confirmation body")
	}
	envelope, err := fineCall(ctx, c, confirmed, nil, body)
	if err != nil {
		return nil, err
	}
	if !*envelope.Valid {
		return nil, refusedFine(refusalReason(envelope.Msg, envelope.Data))
	}
	return fineAnswer(confirmed, envelope.Data)
}

// fineAnswer builds the fine result and refuses an unusable data object.
func fineAnswer(confirmed string, data json.RawMessage) (any, error) {
	if _, err := dataFields(data); err != nil {
		return nil, err
	}
	res := fineResult{Confirmed: confirmed, Fine: data}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

// dataFields decodes the fields the tool branches on. A null or malformed data
// object is not the expected JSON.
func dataFields(data json.RawMessage) (*fineDataFields, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, errUnreadableAnswer
	}
	var fields fineDataFields
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, errUnreadableAnswer
	}
	return &fields, nil
}

// refusalReason reads the enum word of a refusal from the data object or msg.
// Only an enum word of our letters, digits and underscores is returned.
func refusalReason(msg, data json.RawMessage) string {
	if fields, err := dataFields(data); err == nil {
		if word := enumWord(fields.ResponseValidationEnum); word != "" {
			return word
		}
	}
	var text string
	if len(msg) > 0 && json.Unmarshal(msg, &text) == nil {
		return enumWord(text)
	}
	return ""
}

// enumWord returns s only when it is one of the documented response validation
// enum words. Anything else, including a numeric personal code or an arbitrary
// uppercase string, becomes the generic refusal.
func enumWord(s string) string {
	switch s {
	case "OK_NO_DATA", "OK_NOT_ACCEPTED", "FORBIDDEN", "BAD_REQUEST",
		"INVALID_DATASET", "CANNOT_SERVE":
		return s
	}
	return ""
}

// refusedFine is the bad_request answer for a fine the portal refused.
func refusedFine(reason string) error {
	if reason == "" {
		return tara.Errf(tara.CodeBadRequest, "the portal refused this fine")
	}
	return tara.Errf(tara.CodeBadRequest, "the portal refused this fine: %s", reason)
}
