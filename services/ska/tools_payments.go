package ska

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultPaymentLimit = 10
	maxPaymentLimit     = 25
	maxPaymentPages     = 64
	paymentSort         = "payoutDate,desc"
)

const (
	paymentsInputSchema = `{
		"type": "object",
		"properties": {
			"id": {
				"type": "string",
				"description": "Payout notice UUID from the list; leave it out to list payments."
			},
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 25,
				"description": "Payments per page, 1 to 25; the default is 10."
			},
			"offset": {
				"type": "integer",
				"minimum": 0,
				"description": "How many payments to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	paymentsOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "items": {"type": "object"}},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"},
			"id": {"type": "string"},
			"payout_date": {"type": "string"},
			"payout_amount": {},
			"confirmation_date": {"type": "string"},
			"canceled": {"type": "boolean"},
			"closing_info": {"type": "object"},
			"receiver_id": {},
			"total_payable_amount": {},
			"payout_notice_details": {"type": "object"},
			"confirmed_date": {"type": ["string", "null"]},
			"person_name": {"type": ["string", "null"]}
		}
	}`
	paymentsDescription = "Lists Sotsiaalkindlustusamet family benefit payments newest first, or with " +
		"a payout notice UUID from the list returns how one payment was calculated, including income tax, " +
		"payout channel and monthly totals. Account numbers are masked."
)

// paymentArgs are the closed arguments of the payments tool.
type paymentArgs struct {
	ID     *string `json:"id"`
	Limit  *int    `json:"limit"`
	Offset *int    `json:"offset"`
}

func (s *Service) handlePayments(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in paymentArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	limit := defaultPaymentLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if limit < 1 || limit > maxPaymentLimit {
		return nil, errInvalidArguments
	}
	if offset < 0 {
		return nil, errOffsetOutOfRange
	}
	if in.ID != nil {
		if in.Limit != nil || in.Offset != nil {
			return nil, errInvalidArguments
		}
		id := *in.ID
		if !validPaymentID(id) {
			return nil, errInvalidArguments
		}
		var raw map[string]json.RawMessage
		if err := fetchJSON(ctx, op.Client, "payment", map[string]string{"id": id}, nil, &raw); err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, errUnreadableAnswer
		}
		res, err := projectPaymentDetail(raw)
		if err != nil {
			return nil, err
		}
		if err := service.CheckSize(res); err != nil {
			return nil, err
		}
		return res, nil
	}

	rawItems, total, err := fetchPaymentItems(ctx, op.Client, offset, limit)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(rawItems))
	for _, element := range rawItems {
		raw, err := decodeJSONObject(element)
		if err != nil {
			return nil, err
		}
		item, err := projectPaymentNotice(raw)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return fitPaymentEnvelope(items, total, offset, listLimit)
}

// fetchPaymentPage reads one zero-based page of payout notices with the
// required payoutDate,desc sort and validates the Spring page envelope.
func fetchPaymentPage(ctx context.Context, c tara.Client, page, size int) ([]json.RawMessage, int, int, error) {
	q := url.Values{
		"page": []string{strconv.Itoa(page)},
		"size": []string{strconv.Itoa(size)},
		"sort": []string{paymentSort},
	}
	var doc map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "payments", nil, q, &doc); err != nil {
		return nil, 0, 0, err
	}
	if doc == nil {
		return nil, 0, 0, errUnreadableAnswer
	}
	rawContent, ok := doc["content"]
	if !ok {
		return nil, 0, 0, errUnreadableAnswer
	}
	content, err := decodeJSONArray(rawContent)
	if err != nil {
		return nil, 0, 0, errUnreadableAnswer
	}
	totalElements, err := decodeCount(doc["totalElements"])
	if err != nil {
		return nil, 0, 0, err
	}
	totalPages, err := decodeCount(doc["totalPages"])
	if err != nil {
		return nil, 0, 0, err
	}
	if page < 0 || size < 1 {
		return nil, 0, 0, errUnreadableAnswer
	}
	expectedPages := 0
	if totalElements > 0 {
		expectedPages = (totalElements-1)/size + 1
	}
	if totalPages != expectedPages {
		return nil, 0, 0, errUnreadableAnswer
	}
	expectedContent := 0
	if page < expectedPages {
		expectedContent = size
		if remaining := totalElements - page*size; remaining < expectedContent {
			expectedContent = remaining
		}
	}
	if len(content) != expectedContent {
		return nil, 0, 0, errUnreadableAnswer
	}
	return content, totalElements, totalPages, nil
}

// fetchPaymentItems collects up to limit whole notices starting at offset,
// stitching portal pages when offset is not aligned to a page boundary.
func fetchPaymentItems(ctx context.Context, c tara.Client, offset, limit int) ([]json.RawMessage, int, error) {
	pageSize := limit
	startPage := offset / pageSize
	skip := offset % pageSize
	total := -1
	var collected []json.RawMessage
	for fetched := 0; len(collected) < limit; fetched++ {
		if fetched >= maxPaymentPages {
			return nil, 0, errDataItemTooLarge
		}
		page := startPage + fetched
		content, pageTotal, totalPages, err := fetchPaymentPage(ctx, c, page, pageSize)
		if err != nil {
			return nil, 0, err
		}
		if total < 0 {
			total = pageTotal
			if offset > total {
				return nil, 0, errOffsetOutOfRange
			}
		} else if pageTotal != total {
			return nil, 0, errUnreadableAnswer
		}
		if fetched == 0 && skip > 0 {
			if skip >= len(content) {
				skip -= len(content)
				content = nil
			} else {
				content = content[skip:]
				skip = 0
			}
		}
		for _, item := range content {
			if len(collected) >= limit {
				break
			}
			collected = append(collected, item)
		}
		if len(collected) >= limit || offset+len(collected) >= total {
			break
		}
		if len(content) == 0 || page+1 >= totalPages {
			break
		}
	}
	if total < 0 {
		total = 0
	}
	if offset > total {
		return nil, 0, errOffsetOutOfRange
	}
	want := total - offset
	if want > limit {
		want = limit
	}
	if len(collected) < want {
		return nil, 0, errUnreadableAnswer
	}
	return collected, total, nil
}

// fitPaymentEnvelope builds the list envelope from the notices already
// fetched for offset, using the portal's total for continuation.
func fitPaymentEnvelope(items []any, total, offset, maxBytes int) (map[string]any, error) {
	if offset > total {
		return nil, errOffsetOutOfRange
	}
	if offset == total {
		return listEnvelope(nil, total, offset), nil
	}
	if len(items) == 0 {
		return nil, errUnreadableAnswer
	}
	for length := len(items); length >= 1; length-- {
		candidate := listEnvelope(items[:length], total, offset)
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= maxBytes {
			return candidate, nil
		}
	}
	return nil, errDataItemTooLarge
}

// projectPaymentNotice keeps only the listed fields of one payout list item.
func projectPaymentNotice(src map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, src,
		leafField{from: "id", to: "id", kind: leafPaymentID},
		leafField{from: "payoutDate", to: "payout_date", kind: leafNonEmptyString},
		leafField{from: "payoutAmount", to: "payout_amount", kind: leafNumber},
		leafField{from: "confirmationDate", to: "confirmation_date", kind: leafString, nullable: true},
		leafField{from: "canceled", to: "canceled", kind: leafBool},
		leafField{from: "receiverId", to: "receiver_id", kind: leafID},
	); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, src, "closingInfo", "closing_info", false, projectClosingInfo); err != nil {
		return nil, err
	}
	return out, nil
}

func projectClosingInfo(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	err := copyLeafFields(out, obj,
		leafField{from: "closed", to: "closed", kind: leafBool},
		leafField{from: "closingTime", to: "closing_time", kind: leafString, nullable: true},
	)
	return out, err
}

// projectPaymentDetail keeps the calculation fields of one payout notice and
// masks the payout account in the passed-through payout channel.
func projectPaymentDetail(src map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, src,
		leafField{from: "id", to: "id", kind: leafPaymentID},
		leafField{from: "payoutDate", to: "payout_date", kind: leafNonEmptyString},
		leafField{from: "totalPayableAmount", to: "total_payable_amount", kind: leafNumber},
		leafField{from: "canceled", to: "canceled", kind: leafBool},
		leafField{from: "confirmedDate", to: "confirmed_date", kind: leafString, nullable: true},
		leafField{from: "personName", to: "person_name", kind: leafString, nullable: true},
		leafField{from: "receiverId", to: "receiver_id", kind: leafID},
	); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, src, "closingInfo", "closing_info", false, projectClosingInfo); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, src, "payoutNoticeDetails", "payout_notice_details", false,
		projectPayoutNoticeDetails); err != nil {
		return nil, err
	}
	return out, nil
}

func projectPayoutNoticeDetails(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := projectObjectField(out, obj, "incomeTax", "income_tax", false, projectIncomeTax); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, obj, "payoutChannel", "payout_channel", false, projectPayoutChannel); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, obj, "payoutMonthlyTotals", "payout_monthly_totals", false,
		projectMonthlyTotal); err != nil {
		return nil, err
	}
	return out, nil
}

func projectIncomeTax(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	err := copyLeafFields(out, obj,
		leafField{from: "appliedTaxFreeAmount", to: "applied_tax_free_amount", kind: leafNumber, nullable: true},
		leafField{from: "benefitTotalBeforeIncomeTax", to: "benefit_total_before_income_tax", kind: leafNumber, nullable: true},
		leafField{from: "declaredTaxFreeAmount", to: "declared_tax_free_amount", kind: leafNumber, nullable: true},
		leafField{from: "incomeTaxRate", to: "income_tax_rate", kind: leafNumber, nullable: true},
		leafField{from: "withheldIncomeTax", to: "withheld_income_tax", kind: leafNumber, nullable: true},
	)
	return out, err
}

func projectPayoutChannel(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, obj,
		leafField{from: "bankBic", to: "bank_bic", kind: leafString, nullable: true},
		leafField{from: "bankName", to: "bank_name", kind: leafString, nullable: true},
		leafField{from: "ownerName", to: "owner_name", kind: leafString, nullable: true},
		leafField{from: "payoutChannelType", to: "payout_channel_type", kind: leafString, nullable: true},
	); err != nil {
		return nil, err
	}
	if err := maskAccountField(out, obj, "payoutChannelReferenceValue", "payout_channel_reference_value", true); err != nil {
		return nil, err
	}
	return out, nil
}

func projectMonthlyTotal(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, obj,
		leafField{from: "benefitPerDay", to: "benefit_per_day", kind: leafNumber},
		leafField{from: "benefitType", to: "benefit_type", kind: leafNonEmptyString},
		leafField{from: "isDailyRateBenefit", to: "is_daily_rate_benefit", kind: leafBool},
		leafField{from: "payableAmountAfterReduction", to: "payable_amount_after_reduction", kind: leafNumber},
		leafField{from: "reportedIncome", to: "reported_income", kind: leafNumber},
		leafField{from: "subjectNames", to: "subject_names", kind: leafStringList},
		leafField{from: "supportsIncomeReduction", to: "supports_income_reduction", kind: leafBool},
		leafField{from: "totalBenefit", to: "total_benefit", kind: leafNumber},
		leafField{from: "totalDays", to: "total_days", kind: leafNumber},
		leafField{from: "withheldReduction", to: "withheld_reduction", kind: leafNumber},
	); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, obj, "calculationInfo", "calculation_info", false,
		projectCalculationInfo); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, obj, "periods", "periods", false,
		func(period map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			err := copyLeafFields(item, period,
				leafField{from: "startOn", to: "start_on", kind: leafNonEmptyString},
				leafField{from: "endOn", to: "end_on", kind: leafString, nullable: true},
			)
			return item, err
		}); err != nil {
		return nil, err
	}
	return out, nil
}

func projectCalculationInfo(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	err := copyLeafFields(out, obj,
		leafField{from: "daysInMonth", to: "days_in_month", kind: leafNonNegativeInt},
		leafField{from: "eligibleDays", to: "eligible_days", kind: leafNonNegativeInt},
		leafField{from: "limitedReduction", to: "limited_reduction", kind: leafBool},
		leafField{from: "proportionate", to: "proportionate", kind: leafBool},
		leafField{from: "reductionApplied", to: "reduction_applied", kind: leafBool},
		leafField{from: "referenceAmount", to: "reference_amount", kind: leafNumber},
		leafField{from: "year", to: "year", kind: leafNonNegativeInt},
	)
	return out, err
}

// paymentsTool is the tool declaration of payments({id?, limit?, offset?}).
func (s *Service) paymentsTool() service.Tool {
	return service.Tool{
		Name:         "payments",
		Description:  paymentsDescription,
		InputSchema:  json.RawMessage(paymentsInputSchema),
		OutputSchema: json.RawMessage(paymentsOutputSchema),
		Handler:      s.handlePayments,
	}
}
