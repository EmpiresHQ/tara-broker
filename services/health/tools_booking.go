package health

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The booking requests of the digital registry (docs/plan/E24-registry-booking.md).
const (
	bookTool          = "book"
	createHeldName    = "dr-create-held"
	createName        = "dr-create"
	patientLookupName = "patient-lookup"

	payorState   = "ORG"
	payorPatient = "PAT"
	estonianCode = "+372"

	// bookingHeld is the bookingStatusCode of a successful hold.
	bookingHeld = "HELD"
)

const bookSchema = `{
	"type": "object",
	"properties": {
		"slot_id": {"type": "string", "description": "The id of a time from the slots tool, unchanged."},
		"service": {"type": "string", "description": "The service code of that time, for example AOF001."},
		"payor": {"type": "string", "enum": ["ORG", "PAT"], "description": "The payor of that time: ORG is free, PAT is paid."},
		"referral_id": {"type": "string", "description": "The id of the referral from the referrals tool, for an ORG time that needs one."}
	},
	"required": ["slot_id", "service", "payor"],
	"additionalProperties": false
}`

type bookArgs struct {
	SlotID     string  `json:"slot_id"`
	Service    string  `json:"service"`
	Payor      string  `json:"payor"`
	ReferralID *string `json:"referral_id"`
}

type portalID struct {
	Root      string `json:"root"`
	Extension string `json:"extension"`
}

type bookTelecom struct {
	MobileCountryCode string `json:"mobileCountryCode"`
	MobileNumber      string `json:"mobileNumber"`
	Mailto            string `json:"mailto"`
}

// bookBody is the body of both booking calls; only create carries telecom.
type bookBody struct {
	PersonalCode string       `json:"personalCode"`
	SlotID       portalID     `json:"slotId"`
	ServiceCode  string       `json:"serviceCode"`
	PayorCode    string       `json:"payorCode"`
	ReferralID   *portalID    `json:"referralId,omitempty"`
	Telecom      *bookTelecom `json:"telecom,omitempty"`
}

var (
	bookNumberForm = regexp.MustCompile(`^[0-9]{7,8}$`)

	errBookNoEmail = tara.Errf(tara.CodeBadRequest, "set the booking e-mail on the dashboard's Login details page")
	errBookNoPhone = tara.Errf(tara.CodeBadRequest, "set the booking phone on the dashboard's Login details page")
	errBookPhone   = tara.Errf(tara.CodeBadRequest, "the booking phone must be an Estonian number starting with +372")
	errBookTaken   = tara.Errf(tara.CodeBadRequest, "the time is taken, search again")
	errBookNotHeld = tara.Errf(tara.CodeUpstream, "the time could not be held; nothing was booked")
	errBookUnknown = tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.BookingUnknownMessage)
)

func bookingTool() service.Tool {
	return service.Tool{
		Name: bookTool,
		Description: "Books one appointment time from the slots tool for the person the call is made as. " +
			"Tell the owner the time, place, doctor and price and book only after they agree. " +
			"After it, tell the owner the clinic's terms from the result. Never repeat a failed booking: " +
			"check the appointments tool first.",
		InputSchema:  json.RawMessage(bookSchema),
		OutputSchema: json.RawMessage(`{"type":"object"}`),
		Write:        true,
		Handler:      handleBook,
	}
}

func splitPortalID(s string) (portalID, bool) {
	if !validReferralID(s) {
		return portalID{}, false
	}
	root, extension, _ := strings.Cut(s, "_")
	return portalID{Root: root, Extension: extension}, true
}

// handleBook holds one time and confirms it. Each request is sent at most
// once: a failed hold ends before the confirmation, and a confirmation without
// a readable success is reported as unknown.
func handleBook(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	var in bookArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	slot, ok := splitPortalID(in.SlotID)
	if !ok {
		return nil, tara.Errf(tara.CodeBadRequest, "slot_id must be the id of a time from the slots tool")
	}
	if !registryServiceCode.MatchString(in.Service) {
		return nil, errBadServiceCode()
	}
	body := bookBody{PersonalCode: op.Subject.ID, SlotID: slot, ServiceCode: in.Service, PayorCode: in.Payor}
	switch in.Payor {
	case payorState:
		if in.ReferralID != nil {
			referral, ok := splitPortalID(*in.ReferralID)
			if !ok {
				return nil, errBadReferralID()
			}
			body.ReferralID = &referral
		}
	case payorPatient:
		if in.ReferralID != nil {
			return nil, tara.Errf(tara.CodeBadRequest, "a paid time takes no referral_id")
		}
	default:
		return nil, tara.Errf(tara.CodeBadRequest, "payor must be ORG or PAT")
	}
	telecom, err := bookingContact(ctx, op)
	if err != nil {
		return nil, err
	}

	held, err := postBooking(ctx, op, createHeldName, body)
	if err != nil {
		return nil, errBookNotHeld
	}
	hold := decodeBooking(held)
	if hold == nil || stringAt(hold, "result", "bookingStatusCode") != bookingHeld {
		switch portalErrorCode(held.Body) {
		case "ORCA_520", "FREE_SLOT_NOT_FOUND":
			return nil, errBookTaken
		}
		return nil, errBookNotHeld
	}

	body.Telecom = &telecom
	created, err := postBooking(ctx, op, createName, body)
	if err != nil {
		return nil, errBookUnknown
	}
	// The hold carries the same id, so an answer that names any status is not
	// the measured confirmation, which names only the id.
	answer := decodeBooking(created)
	id := portalIDAt(answer, "result", "id")
	status, _ := lookupPath(answer, "result", "bookingStatusCode")
	if id == "" || status != nil {
		return nil, errBookUnknown
	}
	return bookingReceipt(ctx, op, id, hold), nil
}

// bookingReceipt describes a confirmed booking. The confirmation names only the
// id, so the rest comes from the hold and from the appointments list. The
// booking exists whatever happens here: nothing in it may return an error.
func bookingReceipt(ctx context.Context, op *tara.Op, id string, hold any) service.Booking {
	receipt := service.Booking{
		Status:     "booked",
		ID:         id,
		Time:       stringAt(hold, "result", "bookingDateTime"),
		Incomplete: true,
	}
	street, city := stringAt(hold, "result", "location", "streetAddressLine"), stringAt(hold, "result", "location", "city")
	receipt.Address = registryAddress(map[string]any{"address": map[string]any{"streetAddressLine": street, "city": city}})
	description, _ := lookupPath(hold, "result", "description")
	receipt.Terms = localizedTexts(description)
	receipt.Payment = bookingPayment(hold)

	if value, _, err := fetchResult(ctx, op, "appointments", nil); err == nil {
		list, _ := value.([]any)
		for _, item := range list {
			if appointmentID(item) != id {
				continue
			}
			receipt.Practitioner = joinName(stringAt(item, "performerNameGiven"), stringAt(item, "performerNameFamily"))
			receipt.Place = stringAt(item, "locationName")
			receipt.Service = stringAt(item, "serviceDefinition")
			if at := stringAt(item, "effectiveTime"); at != "" {
				receipt.Time = at
			}
			if address := registryAddress(item); address != "" {
				receipt.Address = address
			}
			receipt.Incomplete = receipt.Time == "" || receipt.Practitioner == "" || receipt.Place == ""
			break
		}
	}
	// A receipt the core would refuse as too large must not hide the booking.
	if size, err := jsonSize(receipt); err != nil || size > listLimit {
		return service.Booking{Status: receipt.Status, ID: id, Incomplete: true}
	}
	return receipt
}

// bookingPayment is what the hold says about paying, or nil. Only text, numbers
// and texts by language are kept: other shapes are not measured and could name
// a person, so not_shown only tells the owner to look on the portal.
func bookingPayment(hold any) map[string]any {
	payment := map[string]any{}
	var notShown []string
	for _, field := range [][2]string{
		{"amount", "amount"}, {"referenceNumber", "reference_number"},
		{"paymentInstructions", "instructions"}, {"bankAccountsInfo", "bank_accounts"},
	} {
		value, _ := lookupPath(hold, "result", field[0])
		if list, ok := value.([]any); ok && len(list) == 0 && field[1] == "bank_accounts" {
			continue // the clinic gave none
		}
		if texts := localizedTexts(value); texts != nil {
			payment[field[1]] = texts
		} else if plain := scalarOrNil(value); plain != nil {
			payment[field[1]] = plain
		} else if value != nil {
			notShown = append(notShown, field[1])
		}
	}
	if notShown != nil {
		payment["not_shown"] = notShown
	}
	if len(payment) == 0 {
		return nil
	}
	return payment
}

// localizedTexts returns the filled languages of a portal text, or nil.
func localizedTexts(v any) map[string]string {
	var texts map[string]string
	for _, language := range []string{"et", "en", "ru", "defaultValue"} {
		if text := stringAt(v, language); strings.TrimSpace(text) != "" {
			if texts == nil {
				texts = map[string]string{}
			}
			texts[language] = text
		}
	}
	return texts
}

// scalarOrNil returns a string, number or bool as it is and nil for the rest.
func scalarOrNil(v any) any {
	switch v.(type) {
	case map[string]any, []any:
		return nil
	}
	return v
}

// decodeBooking returns the JSON object of a 2xx answer, or nil.
func decodeBooking(resp *tara.Response) any {
	if resp.Status < 200 || resp.Status >= 300 {
		return nil
	}
	var answer map[string]any
	if service.DecodeOne(resp.Body, &answer) != nil || answer == nil {
		return nil
	}
	return answer
}

// portalIDAt returns the "<root>_<extension>" of the id object at a path, or ""
// when either part is missing.
func portalIDAt(v any, keys ...string) string {
	id, _ := lookupPath(v, keys...)
	return joinPortalID(stringAt(id, "root"), stringAt(id, "extension"))
}

func joinPortalID(root, extension string) string {
	if root == "" || extension == "" {
		return ""
	}
	return root + "_" + extension
}

func postBooking(ctx context.Context, op *tara.Op, endpoint string, body bookBody) (*tara.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "could not build the request")
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: endpoint,
		Header:   http.Header{"Accept": {acceptAny}, "Content-Type": {contentTypeJSON}},
		Body:     raw,
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	return resp, nil
}

// bookingContact takes the phone and e-mail from the portal profile and fills
// what is missing there from the dashboard. No error repeats a value.
func bookingContact(ctx context.Context, op *tara.Op) (bookTelecom, error) {
	var answer struct {
		Result struct {
			Contacts []struct {
				Type  string `json:"type"`
				Value string `json:"value"`
			} `json:"contacts"`
		} `json:"result"`
	}
	if err := fetch(ctx, op, patientLookupName, nil, nil, &answer); err != nil {
		return bookTelecom{}, err
	}
	var phone, email string
	for _, c := range answer.Result.Contacts {
		switch value := strings.TrimSpace(c.Value); {
		case c.Type == "PHONE" && phone == "":
			phone = value
		case c.Type == "EMAIL" && email == "":
			email = value
		}
	}
	if phone == "" {
		phone = op.Contact.Phone
	}
	if email == "" {
		email = op.Contact.Email
	}
	if email == "" {
		return bookTelecom{}, errBookNoEmail
	}
	if phone == "" {
		return bookTelecom{}, errBookNoPhone
	}
	number, ok := strings.CutPrefix(strings.ReplaceAll(phone, " ", ""), estonianCode)
	if !ok || !bookNumberForm.MatchString(number) {
		return bookTelecom{}, errBookPhone
	}
	return bookTelecom{MobileCountryCode: estonianCode, MobileNumber: number, Mailto: email}, nil
}

// portalErrorCode returns the machine code of an error body, or "". It is only
// compared with known codes and never leaves this package.
func portalErrorCode(body []byte) string {
	var answer any
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	return stringAt(answer, "code")
}
