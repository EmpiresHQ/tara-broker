package perearst24

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	clinicsPath      = "/api/prm/patient/clinics"
	contactTypesPath = "/api/prm/patient/e-contact-types"

	clinicsLocale = "et"
	// maxExplicitTextBytes bounds one explicit MCP string argument, as
	// contracts section 7 requires for preserved text inputs.
	maxExplicitTextBytes = 8 * 1024

	clinicsDescription = "Lists the family doctor or nurse clinics the logged-in patient " +
		"is a member of, each with its allowed e-contact types and labels and its observed open flag."
	clinicsSchema = `{
		"type": "object",
		"properties": {
			"offset": {
				"type": "integer",
				"minimum": 0,
				"description": "How many member clinics to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	clinicsOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"id": {"type": "string"},
						"name": {"type": "string"},
						"open": {"type": "boolean"},
						"types": {
							"type": "array",
							"items": {
								"type": "object",
								"properties": {
									"id": {"type": "string"},
									"label": {"type": "string"}
								},
								"required": ["id", "label"]
							}
						}
					},
					"required": ["id", "name", "open", "types"]
				}
			},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"}
		},
		"required": ["items", "total", "offset", "complete"]
	}`

	// clinicsResultBudget leaves the contracts section 7 headroom below
	// tara.ResultLimit for one whole-record page.
	clinicsResultBudget = tara.ResultLimit - 2048
)

var (
	errClinicsAmbiguous   = tara.Errf(tara.CodeUpstream, "ambiguous answer")
	errClinicInconsistent = tara.Errf(tara.CodeUpstream, "inconsistent answer")
	errClinicItemTooLarge = tara.Errf(tara.CodeUpstream, "item too large")
)

// clinicsArgs is the closed argument object of the clinics tool.
type clinicsArgs struct {
	Offset *int `json:"offset"`
}

// clinicTypeItem is the public projection of one allowed contact type.
type clinicTypeItem struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// clinicItem is the public projection of one member clinic.
type clinicItem struct {
	ID    string           `json:"id"`
	Name  string           `json:"name"`
	Open  bool             `json:"open"`
	Types []clinicTypeItem `json:"types"`
}

// clinicsResult is the contracts section 7 whole-clinic list envelope.
type clinicsResult struct {
	Items      []clinicItem `json:"items"`
	Total      int          `json:"total"`
	Offset     int          `json:"offset"`
	Complete   bool         `json:"complete"`
	NextOffset *int         `json:"next_offset,omitempty"`
}

// memberClinic is one validated member:true clinic with its own types.
type memberClinic struct {
	ID    int64
	Name  string
	Open  bool
	Types []clinicType
}

// clinicType is one joined supported contact type.
type clinicType struct {
	ID    string
	Label string
}

// resolvedClinicType is one explicit member clinic and its permitted type.
type resolvedClinicType struct {
	Clinic memberClinic
	Type   clinicType
}

// portalClinic is one validated wire clinic entry, including non-members so
// the raw shape is checked strictly before filtering.
type portalClinic struct {
	ID     int64
	Name   string
	Open   bool
	Member bool
	Types  []string
}

// clinicPracticeCrosswalk maps one portal clinic identifier to its verified
// national practice registration code. It stays empty until E22-T9 measures an
// unambiguous mapping; a public clinic name alias is not evidence.
type clinicPracticeCrosswalk map[int64]string

// measuredClinicPractices returns the reviewed crosswalk. E22-T1 measured no
// registry-code mapping, so it is empty and no crosswalk is active in
// production.
func measuredClinicPractices() clinicPracticeCrosswalk { return nil }

// validPracticeRegistration reports whether reg is exactly eight ASCII digits,
// leading zeroes preserved.
func validPracticeRegistration(reg string) bool {
	if len(reg) != 8 {
		return false
	}
	for i := 0; i < len(reg); i++ {
		if reg[i] < '0' || reg[i] > '9' {
			return false
		}
	}
	return true
}

// verifiedPracticeRegistration returns the crosswalk entry of one clinic row
// only when it is a valid national practice registration code. An unmeasured,
// missing or malformed entry is no evidence.
func verifiedPracticeRegistration(crosswalk clinicPracticeCrosswalk, clinicID int64) string {
	if len(crosswalk) == 0 || clinicID <= 0 {
		return ""
	}
	reg, ok := crosswalk[clinicID]
	if !ok || !validPracticeRegistration(reg) {
		return ""
	}
	return reg
}

// reportClinicPractice reports the membership evidence of every fetched
// portal clinic row before the member list is filtered. A member row is member
// evidence; an explicit member:false row is former membership evidence of that
// local clinic key. The store links a local key only against a verified
// national practice registration and turns an explicit former membership of
// the already linked clinic into the stale hint. When several member clinics
// map to different verified practice registrations in one answer, the current
// practice is ambiguous, so no mapped registration is reported as
// current-practice evidence; only explicit nonmembership of a linked clinic
// can still hint. Unrelated nonmembers, missing rows and the open flag change
// nothing. A report failure never changes the clinics answer.
func reportClinicPractice(op *tara.Op, clinics []portalClinic, crosswalk clinicPracticeCrosswalk) {
	if op == nil || op.Client == nil {
		return
	}
	memberRegistrations := make(map[string]struct{})
	memberCount := 0
	for _, clinic := range clinics {
		if !clinic.Member || clinic.ID <= 0 {
			continue
		}
		memberCount++
		if reg := verifiedPracticeRegistration(crosswalk, clinic.ID); reg != "" {
			memberRegistrations[reg] = struct{}{}
		}
	}
	ambiguousMembership := memberCount > 1 || len(memberRegistrations) > 1
	for _, clinic := range clinics {
		if clinic.ID <= 0 {
			continue
		}
		membership := "former"
		reg := verifiedPracticeRegistration(crosswalk, clinic.ID)
		if clinic.Member {
			membership = "member"
			if ambiguousMembership {
				reg = ""
			}
		}
		_ = tara.ReportPractice(op.Client, tara.PracticeEvidence{
			PracticeReg:   reg,
			LocalPractice: strconv.FormatInt(clinic.ID, 10),
			Membership:    membership,
		})
	}
}

// memberClinicsWithCrosswalk is the crosswalk-injectable form of memberClinics
// used to exercise the verified positive mapping with synthetic evidence.
func (s *Service) memberClinicsWithCrosswalk(ctx context.Context, op *tara.Op, crosswalk clinicPracticeCrosswalk) ([]memberClinic, error) {
	user, err := s.verifiedToolOwner(ctx, op)
	if err != nil {
		return nil, err
	}
	clinics, err := fetchPortalClinics(ctx, op.Client, user.PersonID)
	if err != nil {
		return nil, err
	}
	reportClinicPractice(op, clinics, crosswalk)
	labels, err := fetchPortalContactTypes(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	out := make([]memberClinic, 0, len(clinics))
	for _, clinic := range clinics {
		if !clinic.Member {
			continue
		}
		types := make([]clinicType, 0, len(clinic.Types))
		for _, id := range clinic.Types {
			typ, ok := labels[id]
			if !ok {
				return nil, errClinicInconsistent
			}
			types = append(types, typ)
		}
		out = append(out, memberClinic{
			ID:    clinic.ID,
			Name:  clinic.Name,
			Open:  clinic.Open,
			Types: types,
		})
	}
	return out, nil
}

// handleClinicsWithCrosswalk is the crosswalk-injectable form of handleClinics.
func (s *Service) handleClinicsWithCrosswalk(ctx context.Context, op *tara.Op, args json.RawMessage, crosswalk clinicPracticeCrosswalk) (any, error) {
	var in clinicsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if offset < 0 {
		return nil, errInvalidToolArguments
	}
	clinics, err := s.memberClinicsWithCrosswalk(ctx, op, crosswalk)
	if err != nil {
		return nil, err
	}
	items := make([]clinicItem, 0, len(clinics))
	for _, clinic := range clinics {
		types := make([]clinicTypeItem, 0, len(clinic.Types))
		for _, typ := range clinic.Types {
			types = append(types, clinicTypeItem{ID: typ.ID, Label: typ.Label})
		}
		items = append(items, clinicItem{
			ID:    strconv.FormatInt(clinic.ID, 10),
			Name:  clinic.Name,
			Open:  clinic.Open,
			Types: types,
		})
	}
	result, err := buildClinicPage(items, offset)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

// clinicsTool is the tool declaration of clinics({}).
func (s *Service) clinicsTool() service.Tool {
	return service.Tool{
		Name:         "clinics",
		Description:  clinicsDescription,
		InputSchema:  json.RawMessage(clinicsSchema),
		OutputSchema: json.RawMessage(clinicsOutputSchema),
		Handler:      s.handleClinics,
	}
}

// handleClinics lists the verified owner's member clinics with their own
// allowed types and improved labels. It takes no arguments and makes the
// fresh config self check before any patient request.
func (s *Service) handleClinics(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	return s.handleClinicsWithCrosswalk(ctx, op, args, measuredClinicPractices())
}

// buildClinicPage selects the largest whole-clinic prefix from offset that
// fits the result budget. An incomplete page always carries next_offset; an
// offset past the total is refused and an offset equal to the total is an
// empty complete page.
func buildClinicPage(items []clinicItem, offset int) (clinicsResult, error) {
	total := len(items)
	if offset < 0 || offset > total {
		return clinicsResult{}, errOffsetOutOfRange
	}
	if offset == total {
		return clinicsResult{
			Items:    []clinicItem{},
			Total:    total,
			Offset:   offset,
			Complete: true,
		}, nil
	}
	for length := total - offset; length >= 1; length-- {
		next := offset + length
		complete := next == total
		var nextOffset *int
		if !complete {
			value := next
			nextOffset = &value
		}
		portion := append([]clinicItem(nil), items[offset:offset+length]...)
		candidate := clinicsResult{
			Items:      portion,
			Total:      total,
			Offset:     offset,
			Complete:   complete,
			NextOffset: nextOffset,
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return clinicsResult{}, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= clinicsResultBudget {
			return candidate, nil
		}
	}
	return clinicsResult{}, errClinicItemTooLarge
}

// resolveClinicType resolves one explicit member clinic and one of its own
// permitted e-contact types after a fresh self check. It never defaults to the
// first member clinic and preserves the observed open flag without inferring
// any policy from it.
func (s *Service) resolveClinicType(ctx context.Context, op *tara.Op, clinicID, typeID string) (resolvedClinicType, error) {
	if err := service.CheckOp(op); err != nil {
		return resolvedClinicType{}, err
	}
	id, err := parseContactID(clinicID)
	if err != nil {
		return resolvedClinicType{}, err
	}
	if !validTypeID(typeID) {
		return resolvedClinicType{}, errInvalidToolArguments
	}
	clinics, err := s.memberClinics(ctx, op)
	if err != nil {
		return resolvedClinicType{}, err
	}
	for _, clinic := range clinics {
		if clinic.ID != id {
			continue
		}
		for _, typ := range clinic.Types {
			if typ.ID == typeID {
				return resolvedClinicType{Clinic: clinic, Type: typ}, nil
			}
		}
		return resolvedClinicType{}, errMembershipDenied
	}
	return resolvedClinicType{}, errMembershipDenied
}

// memberClinics performs the fresh owner check, reads the owner-scoped clinics
// and contact types once, and joins each member clinic's own allowed types to
// the improved labels. Non-member clinics are excluded from the result.
func (s *Service) memberClinics(ctx context.Context, op *tara.Op) ([]memberClinic, error) {
	return s.memberClinicsWithCrosswalk(ctx, op, measuredClinicPractices())
}

// fetchPortalClinics reads GET /api/prm/patient/clinics?personId=&locale=et
// for the verified loggedInUser.personId. A 401 or 403 is a possibly expired
// session; every other non-2xx is a fixed upstream or resource failure.
func fetchPortalClinics(ctx context.Context, c tara.Client, personID int64) ([]portalClinic, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	if personID <= 0 {
		return nil, errUnreadableAnswer
	}
	query := url.Values{
		"personId": []string{strconv.FormatInt(personID, 10)},
		"locale":   []string{clinicsLocale},
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "clinics",
		Query:    query,
		Header:   portalJSONHeaders(),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	if err := portalReadStatus(resp.Status); err != nil {
		return nil, err
	}
	return parsePortalClinics(resp.Body)
}

// fetchPortalContactTypes reads GET /api/prm/patient/e-contact-types?locale=et
// and returns the improved labels keyed by exact type id.
func fetchPortalContactTypes(ctx context.Context, c tara.Client) (map[string]clinicType, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	query := url.Values{"locale": []string{clinicsLocale}}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "e-contact-types",
		Query:    query,
		Header:   portalJSONHeaders(),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	if err := portalReadStatus(resp.Status); err != nil {
		return nil, err
	}
	return parsePortalContactTypes(resp.Body)
}

// portalReadStatus applies the shared non-2xx status table of the patient
// clinic reads.
func portalReadStatus(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return tara.ErrMaybeExpired
	case status == http.StatusNotFound:
		return errContactNotFound
	case status == http.StatusTooManyRequests:
		return tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

// parsePortalClinics decodes {clinics:[...]} strictly. Duplicate keys,
// duplicate ids, missing fields, wrong JSON types and malformed flags are
// refused as fixed local errors; no portal text enters an error.
func parsePortalClinics(body []byte) ([]portalClinic, error) {
	if hasDuplicateJSONKeys(body) {
		return nil, errClinicsAmbiguous
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return nil, errUnreadableAnswer
	}
	raw, ok := top["clinics"]
	if !ok || isJSONNull(raw) {
		return nil, errUnreadableAnswer
	}
	entries, ok := decodeJSONArray(raw)
	if !ok {
		return nil, errUnreadableAnswer
	}
	out := make([]portalClinic, 0, len(entries))
	seen := make(map[int64]bool, len(entries))
	for _, entry := range entries {
		clinic, err := parsePortalClinic(entry)
		if err != nil {
			return nil, err
		}
		if seen[clinic.ID] {
			return nil, errClinicInconsistent
		}
		seen[clinic.ID] = true
		out = append(out, clinic)
	}
	return out, nil
}

func parsePortalClinic(raw json.RawMessage) (portalClinic, error) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	var clinic portalClinic
	id, ok := requiredJSONInteger(doc, "id")
	if !ok || id <= 0 {
		return portalClinic{}, errUnreadableAnswer
	}
	clinic.ID = id
	name, ok := requiredJSONString(doc, "name")
	if !ok || !validPortalText(name) {
		return portalClinic{}, errUnreadableAnswer
	}
	clinic.Name = name
	slug, ok := requiredJSONString(doc, "slug")
	if !ok || !validPortalText(slug) {
		return portalClinic{}, errUnreadableAnswer
	}
	openRaw, ok := doc["open"]
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	open, ok := decodeJSONBool(openRaw)
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	clinic.Open = open
	memberRaw, ok := doc["member"]
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	member, ok := decodeJSONBool(memberRaw)
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	clinic.Member = member
	websitesRaw, ok := doc["websites"]
	if !ok || isJSONNull(websitesRaw) {
		return portalClinic{}, errUnreadableAnswer
	}
	websites, ok := decodeJSONArray(websitesRaw)
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	for _, website := range websites {
		if _, ok := decodeJSONString(website); !ok {
			return portalClinic{}, errUnreadableAnswer
		}
	}
	typesRaw, ok := doc["eContactTypes"]
	if !ok || isJSONNull(typesRaw) {
		return portalClinic{}, errUnreadableAnswer
	}
	typeEntries, ok := decodeJSONArray(typesRaw)
	if !ok {
		return portalClinic{}, errUnreadableAnswer
	}
	clinic.Types = make([]string, 0, len(typeEntries))
	seenTypes := make(map[string]bool, len(typeEntries))
	for _, typeRaw := range typeEntries {
		typeID, ok := decodeJSONString(typeRaw)
		if !ok || !validTypeID(typeID) {
			return portalClinic{}, errUnreadableAnswer
		}
		if seenTypes[typeID] {
			return portalClinic{}, errClinicInconsistent
		}
		seenTypes[typeID] = true
		clinic.Types = append(clinic.Types, typeID)
	}
	return clinic, nil
}

// parsePortalContactTypes decodes {eContactTypesImproved:[{id,label}]} strictly
// and keys the validated labels by exact type id.
func parsePortalContactTypes(body []byte) (map[string]clinicType, error) {
	if hasDuplicateJSONKeys(body) {
		return nil, errClinicsAmbiguous
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return nil, errUnreadableAnswer
	}
	raw, ok := top["eContactTypesImproved"]
	if !ok || isJSONNull(raw) {
		return nil, errUnreadableAnswer
	}
	entries, ok := decodeJSONArray(raw)
	if !ok {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]clinicType, len(entries))
	for _, entry := range entries {
		doc, ok := decodeJSONObject(entry)
		if !ok {
			return nil, errUnreadableAnswer
		}
		id, ok := requiredJSONString(doc, "id")
		if !ok || !validTypeID(id) {
			return nil, errUnreadableAnswer
		}
		label, ok := requiredJSONString(doc, "label")
		if !ok || !validPortalText(label) {
			return nil, errUnreadableAnswer
		}
		if _, duplicate := out[id]; duplicate {
			return nil, errClinicInconsistent
		}
		out[id] = clinicType{ID: id, Label: label}
	}
	return out, nil
}

// validTypeID reports whether an explicit or portal type identifier is
// nonempty, bounded, valid UTF-8, without surrounding whitespace or control
// characters. The text itself is preserved for exact matching.
func validTypeID(value string) bool {
	if value == "" || len(value) > maxExplicitTextBytes || !utf8.ValidString(value) {
		return false
	}
	if strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validPortalText reports whether a portal-supplied display name or label is
// nonblank, valid UTF-8 and free of control characters. It is kept verbatim.
func validPortalText(value string) bool {
	if strings.TrimSpace(value) == "" || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
