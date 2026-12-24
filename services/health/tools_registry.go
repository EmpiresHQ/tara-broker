package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// servicesSchema is the hand-written input schema of the services tool.
	// The query is optional and no other key is accepted.
	servicesSchema = `{
		"type": "object",
		"properties": {
			"query": {
				"type": "string",
				"description": "A word or phrase to search the bookable services for, 3 to 64 characters; leave it out to list every service."
			},
			"offset": {
				"type": "integer",
				"description": "How many services to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	// providersSchema is the hand-written input schema of the providers tool.
	// The service code is required and no other key is accepted.
	providersSchema = `{
		"type": "object",
		"properties": {
			"service": {
				"type": "string",
				"description": "The code of a service from the services tool, for example AOF001."
			},
			"offset": {
				"type": "integer",
				"description": "How many providers to skip; 0 starts at the first."
			}
		},
		"required": ["service"],
		"additionalProperties": false
	}`
	// slotsSchema is the hand-written input schema of the slots tool. Every
	// property is described and no other key is accepted.
	slotsSchema = `{
		"type": "object",
		"properties": {
			"service": {
				"type": "string",
				"description": "The code of a service from the services tool, for example AOF001."
			},
			"referral_id": {
				"type": "string",
				"description": "The id of a referral from the referrals tool, in <root>_<extension> form; times that need a referral are bookable only when it is given."
			},
			"from": {
				"type": "string",
				"description": "The first day of the search window, in YYYY-MM-DD form; the default is today."
			},
			"to": {
				"type": "string",
				"description": "The last day of the search window, in YYYY-MM-DD form; the default is today plus 4 months."
			},
			"counties": {
				"type": "array",
				"items": {"type": "string"},
				"description": "Up to 20 county codes from the providers tool, 1 to 4 digits each."
			},
			"providers": {
				"type": "array",
				"items": {"type": "string"},
				"description": "Up to 20 provider registration codes from the providers tool, 8 digits each."
			},
			"include_paid": {
				"type": "boolean",
				"description": "Include paid times as well; the default is false, free of charge only."
			},
			"time_of_day": {
				"type": "string",
				"enum": ["any", "morning", "afternoon", "evening"],
				"description": "Part of the day to search in; the default is any."
			},
			"only_bookable": {
				"type": "boolean",
				"description": "Return only times that can be booked; the default is false."
			},
			"weekdays": {
				"type": "array",
				"items": {
					"type": "string",
					"enum": ["MONDAY", "TUESDAY", "WEDNESDAY", "THURSDAY", "FRIDAY", "SATURDAY", "SUNDAY"]
				},
				"description": "Up to 7 weekdays to search on; leave it out for every day."
			},
			"page": {
				"type": "integer",
				"description": "The page of results to read, from 1; the default is 1."
			}
		},
		"required": ["service"],
		"additionalProperties": false
	}`
	// slotsOutputSchema is the result of the slots tool: one page of free
	// times and what the portal says about the search as a whole.
	slotsOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "items": {"type": "object"}},
			"total": {"type": "integer"},
			"page": {"type": "integer"},
			"has_next": {"type": "boolean"},
			"result_type": {"type": "string"}
		},
		"required": ["items", "total", "page", "has_next", "result_type"]
	}`
	// slotsPageSize is the page size every slot search asks for.
	slotsPageSize = 100
	// slotsMaxWindowMonths is the longest window a slot search may cover.
	slotsMaxWindowMonths = 12
	// slotsDefaultWindowMonths is how far ahead the default search reaches.
	slotsDefaultWindowMonths = 4
	// slotsMaxFilterValues is how many counties or providers a search may name.
	slotsMaxFilterValues = 20
	// referralIDMaxBytes is the longest referral id a search may pass on.
	referralIDMaxBytes = 128
)

// The forms the registry arguments must have.
var (
	registryServiceCode  = regexp.MustCompile(`^[A-Z0-9]{3,12}$`)
	registryCountyCode   = regexp.MustCompile(`^[0-9]{1,4}$`)
	registryProviderCode = regexp.MustCompile(`^[0-9]{8}$`)
)

// servicesArgs are the arguments of the services tool. A pointer tells "no
// query given" from a query.
type servicesArgs struct {
	Query  *string `json:"query"`
	Offset *int    `json:"offset"`
}

// providersArgs are the arguments of the providers tool.
type providersArgs struct {
	Service string `json:"service"`
	Offset  *int   `json:"offset"`
}

// slotsArgs are the arguments of the slots tool. Pointers tell a missing value
// from a value that happens to be the zero value.
type slotsArgs struct {
	Service      string   `json:"service"`
	ReferralID   *string  `json:"referral_id"`
	From         *string  `json:"from"`
	To           *string  `json:"to"`
	Counties     []string `json:"counties"`
	Providers    []string `json:"providers"`
	IncludePaid  *bool    `json:"include_paid"`
	TimeOfDay    *string  `json:"time_of_day"`
	OnlyBookable *bool    `json:"only_bookable"`
	Weekdays     []string `json:"weekdays"`
	Page         *int     `json:"page"`
}

// servicesTool lists the specialities and services of the national registry.
func servicesTool() service.Tool {
	return service.Tool{
		Name: "services",
		Description: "Lists the specialities and services that can be booked through the national " +
			"registry, optionally matching a search word. The code of a service is the argument " +
			"of the providers and slots tools.",
		InputSchema:  json.RawMessage(servicesSchema),
		OutputSchema: json.RawMessage(listOutputSchema),
		Handler:      handleServices,
	}
}

// providersTool lists the providers and counties offering a service.
func providersTool() service.Tool {
	return service.Tool{
		Name: "providers",
		Description: "Lists the providers and counties that offer a bookable service in the national " +
			"registry. The county code and the provider registration code are arguments of the " +
			"slots tool.",
		InputSchema:  json.RawMessage(providersSchema),
		OutputSchema: json.RawMessage(listOutputSchema),
		Handler:      handleProviders,
	}
}

// slotsTool searches free appointment times in the national registry.
func slotsTool() service.Tool {
	return service.Tool{
		Name: "slots",
		Description: "Finds free appointment times in the national registry for a service, optionally " +
			"narrowed by county, provider, time of day and weekday. Times that need a referral are " +
			"bookable only when referral_id is given, the id of a referral from the referrals tool. " +
			"result_type other than ORIGINAL_QUERY means the portal widened the filter; " +
			"payor ORG is free and PAT is paid. This tool only searches.",
		InputSchema:  json.RawMessage(slotsSchema),
		OutputSchema: json.RawMessage(slotsOutputSchema),
		Handler:      handleSlots,
	}
}

// handleServices lists the bookable services of the national registry,
// optionally matching a search word. The portal's page double-encodes the
// search term, so the client is given the already percent-encoded value.
func handleServices(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in servicesArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	q := url.Values{
		"requestType": []string{"ALL"},
		"excludePaid": []string{"false"},
	}
	if in.Query != nil {
		term := strings.TrimSpace(*in.Query)
		if n := utf8.RuneCountInString(term); n < 3 || n > 64 {
			return nil, tara.Errf(tara.CodeBadRequest, "query must be 3 to 64 characters")
		}
		q.Set("searchTerm", strings.ReplaceAll(url.QueryEscape(term), "+", "%20"))
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if offset < 0 {
		// A negative offset can never be honoured: say so before the portal
		// is asked at all.
		return nil, errOffsetOutOfRange()
	}

	value, present, err := fetchResult(ctx, op, "digital-registry-services", q)
	if err != nil {
		return nil, err
	}
	answer, ok := value.(map[string]any)
	if !present || !ok {
		return nil, errUnreadableAnswer()
	}
	list, ok := answer["services"].([]any)
	if !ok {
		return nil, errUnreadableAnswer()
	}
	items := make([]any, len(list))
	for i, item := range list {
		items[i] = pick(item, "code", "name")
	}
	envelope, err := listResult(items, offset, listLimit)
	if err != nil {
		return nil, err
	}
	return envelope, nil
}

// handleProviders lists the providers and counties that offer a service.
func handleProviders(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in providersArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if !registryServiceCode.MatchString(in.Service) {
		return nil, errBadServiceCode()
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if offset < 0 {
		// A negative offset can never be honoured: say so before the portal
		// is asked at all.
		return nil, errOffsetOutOfRange()
	}
	value, present, err := fetchResult(ctx, op, "digital-registry-providers",
		url.Values{"serviceCodeContains": []string{in.Service}})
	if err != nil {
		return nil, err
	}
	list, ok := value.([]any)
	if !present || !ok {
		return nil, errUnreadableAnswer()
	}
	items := make([]any, len(list))
	for i, item := range list {
		projected, err := projectProvider(item)
		if err != nil {
			return nil, err
		}
		items[i] = projected
	}
	envelope, err := listResult(items, offset, listLimit)
	if err != nil {
		return nil, err
	}
	return envelope, nil
}

// projectProvider keeps the provider, the county and whether a referral is
// required of one service-provider-county answer. A missing or non-boolean
// referralRequired is an unreadable answer: treating it as false would tell an
// agent no referral is needed when the portal did not say so.
func projectProvider(item any) (any, error) {
	referralRequired, err := requiredBool(item, "service", "referralRequired")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"provider": map[string]any{
			"reg_code": stringAt(item, "provider", "regCode"),
			"name":     stringAt(item, "provider", "names", "et"),
		},
		"county": map[string]any{
			"code": stringAt(item, "county", "ehak"),
			"name": stringAt(item, "county", "names", "et"),
		},
		"referral_required": referralRequired,
	}, nil
}

// slotsFilter is the ten-key filter the portal's slot search requires. Every
// key is always sent, because the portal answers 400 to a filter that lacks
// timeRange, onlyBookableSlots or weekdays.
type slotsFilter struct {
	ProviderRegCodes  []string `json:"providerRegCodes"`
	PractitionerNames []string `json:"practitionerNames"`
	CountyCodes       []string `json:"countyCodes"`
	ServiceCode       string   `json:"serviceCode"`
	DateFrom          string   `json:"dateFrom"`
	DateTo            string   `json:"dateTo"`
	PayorCode         string   `json:"payorCode"`
	TimeRange         string   `json:"timeRange"`
	OnlyBookableSlots bool     `json:"onlyBookableSlots"`
	Weekdays          []string `json:"weekdays"`
}

// slotsPageable is the page the slot search asks for.
type slotsPageable struct {
	PageNumber int `json:"pageNumber"`
	PageSize   int `json:"pageSize"`
}

// slotsSearchBody is the body of one slot search. The person is in the body
// and not in a personal-code header.
type slotsSearchBody struct {
	PersonalCode string        `json:"personalCode"`
	ReferralID   *string       `json:"referralId,omitempty"`
	Filter       slotsFilter   `json:"filter"`
	Pageable     slotsPageable `json:"pageable"`
}

// slotsPagination is the pagination metadata of one slot answer. Pointers
// tell a missing or null field from a zero value.
type slotsPagination struct {
	HasNext    *bool `json:"hasNext"`
	PageNumber *int  `json:"pageNumber"`
	TotalSize  *int  `json:"totalSize"`
}

// slotsResponse is the answer to one slot search. Pointers tell a missing or
// null field from a zero value, so that an answer without pagination metadata
// is refused instead of read as page zero with no results.
type slotsResponse struct {
	Result     *[]any           `json:"result"`
	Pageable   *slotsPagination `json:"pageable"`
	ResultType *string          `json:"resultType"`
}

// handleSlots searches free appointment times for a service in the national
// registry. It only searches: no booking endpoint is declared.
func handleSlots(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in slotsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if !registryServiceCode.MatchString(in.Service) {
		return nil, errBadServiceCode()
	}
	var referralID *string
	if in.ReferralID != nil {
		if !validReferralID(*in.ReferralID) {
			return nil, errBadReferralID()
		}
		referralID = in.ReferralID
	}

	today := op.Now.Format(dateLayout)
	from := today
	if in.From != nil {
		if !isDate(*in.From) {
			return nil, tara.Errf(tara.CodeBadRequest, "from must be a date in YYYY-MM-DD form")
		}
		if *in.From < today {
			return nil, tara.Errf(tara.CodeBadRequest, "from must not be before today")
		}
		from = *in.From
	}
	to := addMonths(op.Now, slotsDefaultWindowMonths).Format(dateLayout)
	if in.To != nil {
		if !isDate(*in.To) {
			return nil, tara.Errf(tara.CodeBadRequest, "to must be a date in YYYY-MM-DD form")
		}
		to = *in.To
	}
	if to < from {
		return nil, tara.Errf(tara.CodeBadRequest, "to must not be before from")
	}
	fromDay, err := time.Parse(dateLayout, from)
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "from must be a date in YYYY-MM-DD form")
	}
	toDay, err := time.Parse(dateLayout, to)
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "to must be a date in YYYY-MM-DD form")
	}
	if toDay.After(addMonths(fromDay, slotsMaxWindowMonths)) {
		return nil, tara.Errf(tara.CodeBadRequest, "the window must be at most 12 months")
	}

	if len(in.Counties) > slotsMaxFilterValues {
		return nil, errBadCounties()
	}
	for _, code := range in.Counties {
		if !registryCountyCode.MatchString(code) {
			return nil, errBadCounties()
		}
	}
	if len(in.Providers) > slotsMaxFilterValues {
		return nil, errBadProviders()
	}
	for _, code := range in.Providers {
		if !registryProviderCode.MatchString(code) {
			return nil, errBadProviders()
		}
	}
	if len(in.Weekdays) > 7 {
		return nil, errBadWeekdays()
	}
	for _, day := range in.Weekdays {
		if !isWeekday(day) {
			return nil, errBadWeekdays()
		}
	}

	timeRange := "RANGE_ALL"
	if in.TimeOfDay != nil {
		switch *in.TimeOfDay {
		case "any":
			timeRange = "RANGE_ALL"
		case "morning":
			timeRange = "RANGE_7_12"
		case "afternoon":
			timeRange = "RANGE_12_17"
		case "evening":
			timeRange = "RANGE_17_22"
		default:
			return nil, tara.Errf(tara.CodeBadRequest,
				"time_of_day must be any, morning, afternoon or evening")
		}
	}

	payor := "ORG"
	if in.IncludePaid != nil && *in.IncludePaid {
		payor = "ALL"
	}
	onlyBookable := in.OnlyBookable != nil && *in.OnlyBookable
	page := 1
	if in.Page != nil {
		if *in.Page < 1 {
			return nil, tara.Errf(tara.CodeBadRequest, "page must be at least 1")
		}
		page = *in.Page
	}

	counties := in.Counties
	if counties == nil {
		counties = []string{}
	}
	providers := in.Providers
	if providers == nil {
		providers = []string{}
	}
	weekdays := in.Weekdays
	if weekdays == nil {
		weekdays = []string{}
	}
	body, err := json.Marshal(slotsSearchBody{
		PersonalCode: op.Subject.ID,
		ReferralID:   referralID,
		Filter: slotsFilter{
			ProviderRegCodes:  providers,
			PractitionerNames: []string{},
			CountyCodes:       counties,
			ServiceCode:       in.Service,
			DateFrom:          from,
			DateTo:            to,
			PayorCode:         payor,
			TimeRange:         timeRange,
			OnlyBookableSlots: onlyBookable,
			Weekdays:          weekdays,
		},
		Pageable: slotsPageable{PageNumber: page, PageSize: slotsPageSize},
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the search body")
	}

	answer, err := postSlots(ctx, op, body)
	if err != nil {
		return nil, err
	}
	if answer.Result == nil || answer.Pageable == nil || answer.ResultType == nil ||
		*answer.ResultType == "" || answer.Pageable.HasNext == nil ||
		answer.Pageable.PageNumber == nil || *answer.Pageable.PageNumber < 1 ||
		answer.Pageable.TotalSize == nil || *answer.Pageable.TotalSize < 0 {
		// Without valid pagination metadata and a result type the answer
		// cannot be reported as a page: a zero page would hide its items.
		return nil, errUnreadableAnswer()
	}
	items := make([]any, 0, len(*answer.Result))
	for _, item := range *answer.Result {
		projected, err := projectSlot(item)
		if err != nil {
			return nil, err
		}
		items = append(items, projected)
	}
	result := map[string]any{
		"items":       items,
		"total":       *answer.Pageable.TotalSize,
		"page":        *answer.Pageable.PageNumber,
		"has_next":    *answer.Pageable.HasNext,
		"result_type": *answer.ResultType,
	}
	size, err := jsonSize(result)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		// A page that does not fit keeps the items that do and says there is
		// more to read.
		result["has_next"] = true
		for len(items) > 0 && size > listLimit {
			items = items[:len(items)-1]
			result["items"] = items
			size, err = jsonSize(result)
			if err != nil {
				return nil, err
			}
		}
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return result, nil
}

// postSlots sends one slot search and decodes its answer. The request carries
// no personal-code header: the person is in the body. A 400 means the agent's
// filter was wrong, not that the portal is broken.
func postSlots(ctx context.Context, op *tara.Op, body []byte) (*slotsResponse, error) {
	resp, err := send(ctx, op.Client, tara.Request{
		Endpoint: "digital-registry-slots",
		Header: http.Header{
			"Accept":       []string{acceptRegistrySlots},
			"Content-Type": []string{contentTypeJSON},
		},
		Body: body,
	}, "the portal refused this search")
	if err != nil {
		return nil, err
	}
	var answer slotsResponse
	if err := service.DecodeOne(resp.Body, &answer); err != nil {
		return nil, err
	}
	return &answer, nil
}

// projectSlot keeps the id, the time, the practitioner, the provider, the
// place, the payor, the service and whether the time can be booked. The slot
// id is kept so that a booking can name it; the practitioner id is not kept.
// A missing or non-string id part or a missing or non-boolean isBookable is an
// unreadable answer: treating isBookable as false would hide a bookable time.
func projectSlot(item any) (any, error) {
	root, err := requiredString(item, "id", "root")
	if err != nil {
		return nil, err
	}
	extension, err := requiredString(item, "id", "extension")
	if err != nil {
		return nil, err
	}
	bookable, err := requiredBool(item, "isBookable")
	if err != nil {
		return nil, err
	}
	cost, _ := lookupPath(item, "payor", "cost")
	return map[string]any{
		"id":   root + "_" + extension,
		"time": stringAt(item, "effectiveTime"),
		"practitioner": joinName(
			stringAt(item, "practitioner", "givenName"),
			stringAt(item, "practitioner", "familyName"),
		),
		"provider": map[string]any{
			"reg_code": stringAt(item, "organization", "regCode"),
			"name":     stringAt(item, "organization", "name"),
		},
		"place":    stringAt(item, "location", "displayName"),
		"payor":    stringAt(item, "payor", "code"),
		"cost":     cost,
		"service":  stringAt(item, "service", "code"),
		"bookable": bookable,
	}, nil
}

// projectRegistryAppointment keeps the time, the practitioner, the place, the
// address, the service and the status of one registry appointment. The ids and
// the priority fields are not kept.
func projectRegistryAppointment(item any) any {
	return map[string]any{
		"time": stringAt(item, "effectiveTime"),
		"practitioner": joinName(
			stringAt(item, "performerNameGiven"),
			stringAt(item, "performerNameFamily"),
		),
		"place":   stringAt(item, "locationName"),
		"address": registryAddress(item),
		"service": stringAt(item, "serviceDefinition"),
		"status":  stringAt(item, "status"),
	}
}

// projectAppointment is projectRegistryAppointment plus what the classical list
// adds: the id that book returns, the payor and the amount. The personal code
// in patientId is not kept.
func projectAppointment(item any) any {
	out := projectRegistryAppointment(item).(map[string]any)
	out["id"] = appointmentID(item)
	out["payor"] = stringAt(item, "payorCode")
	amount, _ := lookupPath(item, "amount")
	out["amount"] = scalarOrNil(amount) // any other shape is not measured
	return out
}

// appointmentID is the "<root>_<extension>" id of one booked appointment, or ""
// when the item names none.
func appointmentID(item any) string {
	return joinPortalID(stringAt(item, "idRoot"), stringAt(item, "idExtension"))
}

// registryAddress joins the street line and the city, leaving out the parts
// that are null or empty.
func registryAddress(item any) string {
	parts := make([]string, 0, 2)
	if street := stringAt(item, "address", "streetAddressLine"); street != "" {
		parts = append(parts, street)
	}
	if city := stringAt(item, "address", "city"); city != "" {
		parts = append(parts, city)
	}
	return strings.Join(parts, ", ")
}

// joinName joins a given name and a family name with one space, leaving out
// whichever part is empty.
func joinName(given, family string) string {
	switch {
	case given == "":
		return family
	case family == "":
		return given
	default:
		return given + " " + family
	}
}

// lookupPath returns the value at a path of keys inside v, and whether the
// path is present.
func lookupPath(v any, keys ...string) (any, bool) {
	current := v
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		value, present := object[key]
		if !present {
			return nil, false
		}
		current = value
	}
	return current, true
}

// stringAt returns the string at a path of keys inside v, or "" when the path
// is missing or is not a string (null included).
func stringAt(v any, keys ...string) string {
	value, ok := lookupPath(v, keys...)
	if !ok {
		return ""
	}
	s, _ := value.(string)
	return s
}

// requiredBool returns the bool at a path of keys inside v. A path that is
// missing, null or not a bool is an unreadable answer.
func requiredBool(v any, keys ...string) (bool, error) {
	value, ok := lookupPath(v, keys...)
	if !ok {
		return false, errUnreadableAnswer()
	}
	b, ok := value.(bool)
	if !ok {
		return false, errUnreadableAnswer()
	}
	return b, nil
}

// requiredString returns the string at a path of keys inside v. A path that
// is missing, null or not a string is an unreadable answer.
func requiredString(v any, keys ...string) (string, error) {
	value, ok := lookupPath(v, keys...)
	if !ok {
		return "", errUnreadableAnswer()
	}
	s, ok := value.(string)
	if !ok {
		return "", errUnreadableAnswer()
	}
	return s, nil
}

// validReferralID reports whether s has the "<root>_<extension>" form of a
// referral id, with both parts non-empty, at most 128 bytes and no control
// characters.
func validReferralID(s string) bool {
	if len(s) > referralIDMaxBytes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	root, extension, found := strings.Cut(s, "_")
	return found && root != "" && extension != ""
}

// isWeekday reports whether s is one of the uppercase weekday names the slot
// search accepts.
func isWeekday(s string) bool {
	switch s {
	case "MONDAY", "TUESDAY", "WEDNESDAY", "THURSDAY", "FRIDAY", "SATURDAY", "SUNDAY":
		return true
	default:
		return false
	}
}

// errBadServiceCode is the answer to a service code outside the registry's
// form.
func errBadServiceCode() error {
	return tara.Errf(tara.CodeBadRequest, "service must be 3 to 12 capital letters or digits")
}

// errBadReferralID is the answer to a referral id outside the registry's form.
func errBadReferralID() error {
	return tara.Errf(tara.CodeBadRequest,
		"referral_id must be <root>_<extension>, at most 128 bytes and without control characters")
}

// errBadCounties is the answer to a county list that is too long or holds a
// code that is not one.
func errBadCounties() error {
	return tara.Errf(tara.CodeBadRequest, "counties must be up to 20 codes of 1 to 4 digits")
}

// errBadProviders is the answer to a provider list that is too long or holds a
// code that is not one.
func errBadProviders() error {
	return tara.Errf(tara.CodeBadRequest, "providers must be up to 20 codes of 8 digits")
}

// errBadWeekdays is the answer to a weekday list that is too long or names a
// day the portal does not know.
func errBadWeekdays() error {
	return tara.Errf(tara.CodeBadRequest, "weekdays must be up to 7 of MONDAY to SUNDAY")
}
