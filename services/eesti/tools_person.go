package eesti

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	personDescription = "Reads your personal data from the population register: name, personal code, " +
		"address, birth date, citizenship, contacts and children."
	documentsDescription = "Lists your identity documents and driving licences with their validity " +
		"and how many days they remain valid."
	vehiclesDescription = "Lists the vehicles registered to you in the traffic register, with their " +
		"details and whether they are reported stolen or in transfer."
	realEstateDescription = "Lists the real estate properties registered to you in the land register, " +
		"with their cadastres and links."
	healthInsuranceDescription = "Reports your health insurance: the family doctor, the European health " +
		"insurance card, dental and prosthetics benefits, health certificates, work ability and the " +
		"payout account."
	notaryDescription    = "Lists your notarial transactions from the notary register."
	sickLeaveDescription = "Lists your sick leave certificates for a period, by default the last 365 days."
	taxDebtDescription   = "Whether the Tax and Customs Board records a tax debt on the date; " +
		"`answer.message` is the board's own sentence."
	// defaultSickLeaveDays is the period sick_leave reads when no dates are given.
	defaultSickLeaveDays = 365
)

// The output schemas. Missing or null fields are left out, so nothing is
// required.
const (
	personOutputSchema = `{
		"type": "object",
		"properties": {
			"first_name": {"type": "string"},
			"last_name": {"type": "string"},
			"personal_code": {"type": "string"},
			"address": {"type": "string"},
			"birth_date": {"type": "string"},
			"citizenship": {"type": "string"},
			"email": {"type": "string"},
			"phone": {"type": "string"},
			"children": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"first_name": {"type": "string"},
						"last_name": {"type": "string"},
						"personal_code": {"type": "string"}
					}
				}
			}
		}
	}`
	documentsOutputSchema = `{
		"type": "object",
		"properties": {
			"documents": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"type": {"type": "string"},
						"type_text": {"type": "string"},
						"number": {"type": "string"},
						"valid_from": {"type": "string"},
						"valid_to": {"type": "string"},
						"status": {"type": "string"},
						"status_text": {"type": "string"},
						"expires_in_days": {"type": "integer"}
					}
				}
			},
			"driving_licences": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"number": {"type": "string"},
						"categories": {},
						"valid_from": {"type": "string"},
						"valid_to": {"type": "string"},
						"status": {"type": "string"},
						"status_text": {"type": "string"},
						"expires_in_days": {"type": "integer"}
					}
				}
			}
		},
		"required": ["documents", "driving_licences"]
	}`
	vehiclesOutputSchema = `{
		"type": "object",
		"properties": {
			"vehicles": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"plate": {"type": "string"},
						"brand": {"type": "string"},
						"model": {"type": "string"},
						"colour": {"type": "string"},
						"year": {"type": "integer"},
						"category": {"type": "string"},
						"category_text": {"type": "string"},
						"body": {"type": "string"},
						"engine": {"type": "string"},
						"engine_capacity": {},
						"engine_power": {},
						"ownership": {"type": "string"},
						"ownership_text": {"type": "string"},
						"owner": {"type": "string"},
						"address": {"type": "string"},
						"stolen": {"type": "boolean"},
						"in_transfer": {"type": "boolean"}
					}
				}
			}
		},
		"required": ["vehicles"]
	}`
	realEstateOutputSchema = `{
		"type": "object",
		"properties": {
			"properties": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"number": {"type": "integer"},
						"cadastres": {
							"type": "array",
							"items": {
								"type": "object",
								"properties": {
									"number": {"type": "string"},
									"address": {"type": "string"}
								}
							}
						},
						"link": {"type": "string"}
					}
				}
			}
		},
		"required": ["properties"]
	}`
	healthInsuranceOutputSchema = `{
		"type": "object",
		"properties": {
			"insured": {"type": "boolean"},
			"insured_text": {"type": "string"},
			"family_doctor": {"type": "string"},
			"family_doctor_code": {"type": "string"},
			"european_card": {"type": "object"},
			"dental_benefit": {"type": "object"},
			"prosthetics_benefit": {"type": "object"},
			"payout_account": {"type": "object"},
			"health_certificates": {"type": "array", "items": {"type": "object"}},
			"work_ability": {"type": "object"},
			"unavailable": {"type": "array", "items": {"type": "string"}}
		},
		"required": ["unavailable"]
	}`
	notaryOutputSchema = `{
		"type": "object",
		"properties": {
			"transactions": {"type": "array", "items": {}}
		},
		"required": ["transactions"]
	}`
	sickLeaveInputSchema = `{
		"type": "object",
		"properties": {
			"from": {
				"type": "string",
				"description": "First date of the period, YYYY-MM-DD; default 365 days before today."
			},
			"to": {
				"type": "string",
				"description": "Last date of the period, YYYY-MM-DD; default today."
			}
		},
		"additionalProperties": false
	}`
	sickLeaveOutputSchema = `{
		"type": "object",
		"properties": {
			"certificates": {"type": "array", "items": {}}
		},
		"required": ["certificates"]
	}`
	taxDebtInputSchema = `{
		"type": "object",
		"properties": {
			"date": {
				"type": "string",
				"description": "Date to check, YYYY-MM-DD; default today."
			}
		},
		"additionalProperties": false
	}`
	taxDebtOutputSchema = `{
		"type": "object",
		"properties": {
			"answer": {
				"type": "object",
				"properties": {
					"code": {"type": "string"},
					"message": {"type": "string"}
				}
			},
			"query": {
				"type": "object",
				"properties": {
					"code": {"type": "string"},
					"time": {"type": "string"}
				}
			}
		}
	}`
)

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	errUnreadablePerson        = tara.Errf(tara.CodeUpstream, "unreadable person")
	errUnreadableDocuments     = tara.Errf(tara.CodeUpstream, "unreadable documents")
	errUnreadableLicences      = tara.Errf(tara.CodeUpstream, "unreadable driving licences")
	errUnreadableVehicles      = tara.Errf(tara.CodeUpstream, "unreadable vehicles")
	errUnreadableProperties    = tara.Errf(tara.CodeUpstream, "unreadable properties")
	errUnreadableInsurance     = tara.Errf(tara.CodeUpstream, "unreadable insurance")
	errUnreadableBenefit       = tara.Errf(tara.CodeUpstream, "unreadable benefit")
	errUnreadablePayoutAccount = tara.Errf(tara.CodeUpstream, "unreadable payout account")
	errUnreadableCertificates  = tara.Errf(tara.CodeUpstream, "unreadable health certificates")
	errUnreadableWorkAbility   = tara.Errf(tara.CodeUpstream, "unreadable work ability")
	errUnreadableNotary        = tara.Errf(tara.CodeUpstream, "unreadable notary transactions")
	errUnreadableSickLeave     = tara.Errf(tara.CodeUpstream, "unreadable sick leave")
	errUnreadableTaxDebt       = tara.Errf(tara.CodeUpstream, "unreadable tax debt")
)

// personTools returns the tools of the personal page, in a fixed order.
func (s *Service) personTools() []service.Tool {
	return []service.Tool{
		{
			Name:         "person",
			Description:  personDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(personOutputSchema),
			Handler:      s.handlePerson,
		},
		{
			Name:         "documents",
			Description:  documentsDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(documentsOutputSchema),
			Handler:      s.handleDocuments,
		},
		{
			Name:         "vehicles",
			Description:  vehiclesDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(vehiclesOutputSchema),
			Handler:      s.handleVehicles,
		},
		{
			Name:         "real_estate",
			Description:  realEstateDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(realEstateOutputSchema),
			Handler:      s.handleRealEstate,
		},
		{
			Name:         "health_insurance",
			Description:  healthInsuranceDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(healthInsuranceOutputSchema),
			Handler:      s.handleHealthInsurance,
		},
		{
			Name:         "notary",
			Description:  notaryDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(notaryOutputSchema),
			Handler:      s.handleNotary,
		},
		{
			Name:         "sick_leave",
			Description:  sickLeaveDescription,
			InputSchema:  json.RawMessage(sickLeaveInputSchema),
			OutputSchema: json.RawMessage(sickLeaveOutputSchema),
			Handler:      s.handleSickLeave,
		},
		{
			Name:         "tax_debt",
			Description:  taxDebtDescription,
			InputSchema:  json.RawMessage(taxDebtInputSchema),
			OutputSchema: json.RawMessage(taxDebtOutputSchema),
			Handler:      s.handleTaxDebt,
		},
	}
}

// personGet performs a GET on a personal-page endpoint. A transport error is
// passed on unchanged.
func personGet(ctx context.Context, c tara.Client, endpoint string, query url.Values) (*tara.Response, error) {
	if c == nil {
		return nil, errNoClient
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
		Query:    query,
		Header:   http.Header{"Accept": []string{acceptJSON}},
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	return resp, nil
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// parseRawObject decodes a JSON object answer without touching its values.
func parseRawObject(body []byte, unreadable error) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, unreadable
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, unreadable
	}
	return obj, nil
}

// parseRawArray decodes a JSON array answer without touching its elements.
func parseRawArray(body []byte, unreadable error) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, unreadable
	}
	var list []json.RawMessage
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return nil, unreadable
	}
	return list, nil
}

// rawArrayAnswer validates that body is a JSON array and returns it unchanged.
func rawArrayAnswer(body []byte, unreadable error) (json.RawMessage, error) {
	if _, err := parseRawArray(body, unreadable); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(body)), nil
}

// objectMember returns one object member of src. A missing or null member is
// not present; a member that is not an object is unreadable.
func objectMember(src map[string]json.RawMessage, key string, unreadable error) (map[string]json.RawMessage, bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNull(raw) {
		return nil, false, nil
	}
	obj, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, false, err
	}
	return obj, true, nil
}

// copyField copies src[from] to out[to] when present and not null. The value
// is kept unchanged.
func copyField(out map[string]any, src map[string]json.RawMessage, from, to string) {
	raw, ok := src[from]
	if !ok || isJSONNull(raw) {
		return
	}
	out[to] = raw
}

// arrayMember returns the elements of one array member of src. A missing or
// null member is not present; a member that is not an array is unreadable.
func arrayMember(src map[string]json.RawMessage, key string, unreadable error) ([]json.RawMessage, bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNull(raw) {
		return nil, false, nil
	}
	list, err := parseRawArray(raw, unreadable)
	if err != nil {
		return nil, false, err
	}
	return list, true, nil
}

// projectArray decodes an array answer and projects every element of it.
func projectArray(body []byte, unreadable error, project func(map[string]json.RawMessage) (map[string]any, error)) ([]any, error) {
	list, err := parseRawArray(body, unreadable)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(list))
	for _, element := range list {
		obj, err := parseRawObject(element, unreadable)
		if err != nil {
			return nil, err
		}
		projected, err := project(obj)
		if err != nil {
			return nil, err
		}
		out = append(out, projected)
	}
	return out, nil
}

// opNow is the clock the operation runs at.
func opNow(op *tara.Op) time.Time {
	if op.Now.IsZero() {
		return tara.RealClock{}.Now()
	}
	return op.Now
}

// tallinnToday is the calendar date of now in Europe/Tallinn.
func tallinnToday(now time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(tallinnZone)
	if err != nil {
		return time.Time{}, errTimeZone
	}
	return dateOnly(now.In(loc)), nil
}

// portalDate parses one YYYY-MM-DD portal date value.
func portalDate(raw json.RawMessage) (time.Time, bool) {
	if isJSONNull(raw) {
		return time.Time{}, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, false
	}
	if len(s) < len(dateLayout) {
		return time.Time{}, false
	}
	when, err := time.Parse(dateLayout, s[:len(dateLayout)])
	if err != nil {
		return time.Time{}, false
	}
	return dateOnly(when), true
}

// expiresInDays counts the days from today to src[key], negative when the date
// has passed. It reports false when the key is missing, null or unparseable.
func expiresInDays(src map[string]json.RawMessage, key string, today time.Time) (int, bool) {
	raw, ok := src[key]
	if !ok {
		return 0, false
	}
	when, ok := portalDate(raw)
	if !ok {
		return 0, false
	}
	return int(when.Sub(today) / (24 * time.Hour)), true
}

// handlePerson reads the population register entry of the session.
func (s *Service) handlePerson(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := personGet(ctx, op.Client, "person", nil)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	src, err := parseRawObject(resp.Body, errUnreadablePerson)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any)
	copyField(out, src, "firstName", "first_name")
	copyField(out, src, "lastName", "last_name")
	copyField(out, src, "personalCode", "personal_code")
	copyField(out, src, "address", "address")
	copyField(out, src, "birthDate", "birth_date")
	copyField(out, src, "citizenship", "citizenship")
	copyField(out, src, "email", "email")
	copyField(out, src, "phone", "phone")
	children, present, err := arrayMember(src, "children", errUnreadablePerson)
	if err != nil {
		return nil, err
	}
	if present {
		projected := make([]any, 0, len(children))
		for _, element := range children {
			child, err := parseRawObject(element, errUnreadablePerson)
			if err != nil {
				return nil, err
			}
			item := make(map[string]any)
			copyField(item, child, "firstName", "first_name")
			copyField(item, child, "lastName", "last_name")
			copyField(item, child, "personalCode", "personal_code")
			projected = append(projected, item)
		}
		out["children"] = projected
	}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// handleDocuments reads the identity documents and driving licences.
func (s *Service) handleDocuments(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	today, err := tallinnToday(opNow(op))
	if err != nil {
		return nil, err
	}

	docsResp, err := personGet(ctx, op.Client, "documents", nil)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(docsResp.Status); err != nil {
		return nil, err
	}
	documents, err := projectArray(docsResp.Body, errUnreadableDocuments,
		func(src map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			copyField(item, src, "typeCode", "type")
			copyField(item, src, "typeText", "type_text")
			copyField(item, src, "documentNumber", "number")
			copyField(item, src, "validFrom", "valid_from")
			copyField(item, src, "validTo", "valid_to")
			copyField(item, src, "statusCode", "status")
			copyField(item, src, "statusText", "status_text")
			if days, ok := expiresInDays(src, "validTo", today); ok {
				item["expires_in_days"] = days
			}
			return item, nil
		})
	if err != nil {
		return nil, err
	}

	licResp, err := personGet(ctx, op.Client, "licences", nil)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(licResp.Status); err != nil {
		return nil, err
	}
	licences, err := projectArray(licResp.Body, errUnreadableLicences,
		func(src map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			copyField(item, src, "licenseNumber", "number")
			copyField(item, src, "category", "categories")
			copyField(item, src, "validFrom", "valid_from")
			copyField(item, src, "validTo", "valid_to")
			copyField(item, src, "statusCode", "status")
			copyField(item, src, "statusText", "status_text")
			if days, ok := expiresInDays(src, "validTo", today); ok {
				item["expires_in_days"] = days
			}
			return item, nil
		})
	if err != nil {
		return nil, err
	}

	out := map[string]any{
		"documents":        documents,
		"driving_licences": licences,
	}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// flagMember projects one "1" flag of a vehicle as a boolean.
func flagMember(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	raw, ok := src[from]
	if !ok || isJSONNull(raw) {
		return nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return unreadable
	}
	out[to] = value == "1"
	return nil
}

// handleVehicles reads the vehicles of the traffic register.
func (s *Service) handleVehicles(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := personGet(ctx, op.Client, "vehicles", url.Values{"size": []string{"100"}})
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	vehicles, err := projectArray(resp.Body, errUnreadableVehicles,
		func(src map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			copyField(item, src, "registryNumber", "plate")
			copyField(item, src, "vehicleBrand", "brand")
			copyField(item, src, "vehicleModel", "model")
			copyField(item, src, "vehicleColor", "colour")
			copyField(item, src, "buildYear", "year")
			copyField(item, src, "vehicleCategory", "category")
			copyField(item, src, "vehicleCategoryText", "category_text")
			copyField(item, src, "bodyType", "body")
			copyField(item, src, "engineType", "engine")
			copyField(item, src, "engineCapacity", "engine_capacity")
			copyField(item, src, "enginePower", "engine_power")
			copyField(item, src, "ownershipCode", "ownership")
			copyField(item, src, "ownershipText", "ownership_text")
			copyField(item, src, "ownerName", "owner")
			copyField(item, src, "address", "address")
			if err := flagMember(item, src, "stolen", "stolen", errUnreadableVehicles); err != nil {
				return nil, err
			}
			if err := flagMember(item, src, "transfer", "in_transfer", errUnreadableVehicles); err != nil {
				return nil, err
			}
			return item, nil
		})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"vehicles": vehicles}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// handleRealEstate reads the properties of the land register.
func (s *Service) handleRealEstate(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := personGet(ctx, op.Client, "properties", url.Values{"size": []string{"100"}})
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	properties, err := projectArray(resp.Body, errUnreadableProperties,
		func(src map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			copyField(item, src, "propertyNumber", "number")
			copyField(item, src, "link", "link")
			cadastres, present, err := arrayMember(src, "cadastres", errUnreadableProperties)
			if err != nil {
				return nil, err
			}
			if present {
				projected := make([]any, 0, len(cadastres))
				for _, element := range cadastres {
					cadastre, err := parseRawObject(element, errUnreadableProperties)
					if err != nil {
						return nil, err
					}
					entry := make(map[string]any)
					copyField(entry, cadastre, "number", "number")
					copyField(entry, cadastre, "address", "address")
					projected = append(projected, entry)
				}
				item["cadastres"] = projected
			}
			return item, nil
		})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"properties": properties}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// projectBenefit projects a dental or prosthetics benefit answer.
func projectBenefit(src map[string]json.RawMessage, unreadable error) (map[string]any, error) {
	out := make(map[string]any)
	copyField(out, src, "benefitTypeCode", "type")
	remaining, hasRemaining, err := objectMember(src, "remainingAmount", unreadable)
	if err != nil {
		return nil, err
	}
	total, hasTotal, err := objectMember(src, "totalAmount", unreadable)
	if err != nil {
		return nil, err
	}
	if hasRemaining {
		copyField(out, remaining, "amount", "remaining")
		copyField(out, remaining, "currency", "currency")
	}
	if hasTotal {
		copyField(out, total, "amount", "total")
		if _, present := out["currency"]; !present {
			copyField(out, total, "currency", "currency")
		}
	}
	copyField(out, src, "startDate", "from")
	copyField(out, src, "endDate", "to")
	return out, nil
}

// handleHealthInsurance reads the seven parts of the health insurance answer.
// A part that answers a status other than 200, 401 or 403 is left out and
// named in unavailable; an unreadable answer fails the whole tool.
func (s *Service) handleHealthInsurance(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	out := make(map[string]any)
	unavailable := make([]string, 0)

	fetch := func(endpoint string) ([]byte, bool, error) {
		resp, err := personGet(ctx, op.Client, endpoint, nil)
		if err != nil {
			return nil, false, err
		}
		switch resp.Status {
		case http.StatusOK:
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, false, tara.ErrMaybeExpired
		case http.StatusBadRequest:
			return nil, false, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
		default:
			unavailable = append(unavailable, endpoint)
			return nil, false, nil
		}
		return resp.Body, true, nil
	}

	body, ok, err := fetch("insurance")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadableInsurance)
		if err != nil {
			return nil, err
		}
		copyField(out, src, "insured", "insured")
		copyField(out, src, "insuredText", "insured_text")
		copyField(out, src, "doctorName", "family_doctor")
		copyField(out, src, "doctorCode", "family_doctor_code")
	}

	body, ok, err = fetch("ehic")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadableInsurance)
		if err != nil {
			return nil, err
		}
		card := make(map[string]any)
		copyField(card, src, "documentNumber", "number")
		copyField(card, src, "statusCode", "status")
		copyField(card, src, "statusText", "status_text")
		copyField(card, src, "validFrom", "valid_from")
		copyField(card, src, "validTo", "valid_to")
		out["european_card"] = card
	}

	body, ok, err = fetch("dental")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadableBenefit)
		if err != nil {
			return nil, err
		}
		benefit, err := projectBenefit(src, errUnreadableBenefit)
		if err != nil {
			return nil, err
		}
		out["dental_benefit"] = benefit
	}

	body, ok, err = fetch("prosthetics")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadableBenefit)
		if err != nil {
			return nil, err
		}
		benefit, err := projectBenefit(src, errUnreadableBenefit)
		if err != nil {
			return nil, err
		}
		out["prosthetics_benefit"] = benefit
	}

	body, ok, err = fetch("payout_account")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadablePayoutAccount)
		if err != nil {
			return nil, err
		}
		account := make(map[string]any)
		copyField(account, src, "typeCode", "type")
		copyField(account, src, "accountNumber", "account_number")
		out["payout_account"] = account
	}

	body, ok, err = fetch("health_certificates")
	if err != nil {
		return nil, err
	}
	if ok {
		certificates, err := projectArray(body, errUnreadableCertificates,
			func(src map[string]json.RawMessage) (map[string]any, error) {
				item := make(map[string]any)
				copyField(item, src, "typeText", "type_text")
				copyField(item, src, "decisionTypeText", "decision_text")
				copyField(item, src, "statusCode", "status")
				copyField(item, src, "statusText", "status_text")
				copyField(item, src, "validFrom", "valid_from")
				copyField(item, src, "validTo", "valid_to")
				copyField(item, src, "restrictionTexts", "restrictions")
				return item, nil
			})
		if err != nil {
			return nil, err
		}
		out["health_certificates"] = certificates
	}

	body, ok, err = fetch("work_ability")
	if err != nil {
		return nil, err
	}
	if ok {
		src, err := parseRawObject(body, errUnreadableWorkAbility)
		if err != nil {
			return nil, err
		}
		work := make(map[string]any)
		copyField(work, src, "abilityScope", "scope")
		copyField(work, src, "abilityPeriodStartDate", "from")
		copyField(work, src, "abilityPeriodEndDate", "to")
		copyField(work, src, "untilPensionAge", "until_pension_age")
		copyField(work, src, "partialOrAbsentAbility", "partial_or_absent")
		out["work_ability"] = work
	}

	out["unavailable"] = unavailable
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// handleNotary reads the notarial transactions unchanged.
func (s *Service) handleNotary(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := personGet(ctx, op.Client, "notary", nil)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	transactions, err := rawArrayAnswer(resp.Body, errUnreadableNotary)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"transactions": transactions}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// sickLeaveArgs are the arguments of the sick_leave tool. From and To are
// pointers so that an explicitly supplied empty string is refused instead of
// falling back to the default.
type sickLeaveArgs struct {
	From *string `json:"from"`
	To   *string `json:"to"`
}

// handleSickLeave reads the sick leave certificates unchanged.
func (s *Service) handleSickLeave(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in sickLeaveArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	today, err := tallinnToday(opNow(op))
	if err != nil {
		return nil, err
	}
	from := today.AddDate(0, 0, -defaultSickLeaveDays)
	to := today
	if in.From != nil {
		from, err = parseDate("from", *in.From)
		if err != nil {
			return nil, err
		}
	}
	if in.To != nil {
		to, err = parseDate("to", *in.To)
		if err != nil {
			return nil, err
		}
	}
	if from.After(to) {
		return nil, tara.Errf(tara.CodeBadRequest, "from is after to")
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	query := url.Values{
		"fromDate": []string{from.Format(dateLayout)},
		"toDate":   []string{to.Format(dateLayout)},
		"size":     []string{"100"},
	}
	resp, err := personGet(ctx, op.Client, "sick_leave", query)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	certificates, err := rawArrayAnswer(resp.Body, errUnreadableSickLeave)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"certificates": certificates}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// taxDebtArgs are the arguments of the tax_debt tool.
type taxDebtArgs struct {
	Date *string `json:"date"`
}

// handleTaxDebt reads the tax debt answer of one date.
func (s *Service) handleTaxDebt(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in taxDebtArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	today, err := tallinnToday(opNow(op))
	if err != nil {
		return nil, err
	}
	date := today.Format(dateLayout)
	if in.Date != nil {
		parsed, err := parseDate("date", *in.Date)
		if err != nil {
			return nil, err
		}
		date = parsed.Format(dateLayout)
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := personGet(ctx, op.Client, "tax_debt", url.Values{"date": []string{date}})
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	src, err := parseRawObject(resp.Body, errUnreadableTaxDebt)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any)
	keha, hasKeha, err := objectMember(src, "keha", errUnreadableTaxDebt)
	if err != nil {
		return nil, err
	}
	if hasKeha {
		answer := make(map[string]any)
		copyField(answer, keha, "kood", "code")
		copyField(answer, keha, "teade", "message")
		out["answer"] = answer
	}
	paring, hasParing, err := objectMember(src, "paring", errUnreadableTaxDebt)
	if err != nil {
		return nil, err
	}
	if hasParing {
		query := make(map[string]any)
		copyField(query, paring, "kood", "code")
		copyField(query, paring, "millal", "time")
		out["query"] = query
	}
	if err := checkSize(out); err != nil {
		return nil, err
	}
	return out, nil
}
