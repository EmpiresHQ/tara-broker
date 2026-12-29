package ska

import (
	"fmt"
	"strings"
)

// Synthetic values for the benefits and payments tools. None of them is a real
// record or a real account number.
const (
	fakeSKAAccount     = "EE001234567890123456"
	fakeSKABenefitID   = "11111111-2222-4333-8444-555555555555"
	fakeSKABenefitID2  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	fakeSKAPaymentID   = "22222222-3333-4444-8555-666666666661"
	fakeSKAPaymentID2  = "22222222-3333-4444-8555-666666666662"
	fakeSKAPaymentID3  = "22222222-3333-4444-8555-666666666663"
	fakeSKAMaskedValue = "****3456"
)

const fakeSKABenefitsListJSON = `[
  {
    "uuid": "11111111-2222-4333-8444-555555555555",
    "type": "FAMILY_BENEFIT",
    "typeGroup": "FAMILY",
    "domain": "PARENTAL",
    "status": "MAARATUD",
    "statusFrom": "2026-01-01",
    "startOn": "2026-01-01",
    "endOn": "2026-12-31",
    "amount": "120.50",
    "amountType": "GROSS",
    "currency": "EUR",
    "periodType": "IGAKUINE",
    "subjectPersons": [
      {"id": "48001010001", "fullName": "MARI MAASIKAS", "accountNumber": "EE001234567890123456"}
    ],
    "combinedOfferings": [],
    "migrated": false,
    "bankAccount": "EE001234567890123456",
    "Dropped": "TOPSECRET"
  },
  {
    "uuid": "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
    "type": "CHILD_BENEFIT",
    "typeGroup": "FAMILY",
    "domain": "PARENTAL",
    "status": "LOPETATUD",
    "startOn": "2025-01-01",
    "endOn": "2025-12-31",
    "amount": "80.00",
    "amountType": "NET",
    "currency": "EUR",
    "periodType": "YHEKORDNE",
    "subjectPersons": [
      {"id": "50001010002", "fullName": "JURI MAASIKAS"}
    ],
    "combinedOfferings": [],
    "migrated": true,
    "secretAccount": "EE001234567890123456"
  }
]`

const fakeSKABenefitDetailJSON = `{
  "uuid": "11111111-2222-4333-8444-555555555555",
  "type": "FAMILY_BENEFIT",
  "typeGroup": "FAMILY",
  "domain": "PARENTAL",
  "status": "PEATATUD",
  "statusFrom": "2026-01-01",
  "startOn": "2026-01-01",
  "endOn": "2026-12-31",
  "amount": "120.50",
  "amountType": "GROSS",
  "currency": "EUR",
  "periodType": "IGAKUINE",
  "subjectPersons": [
    {"id": "48001010001", "fullName": "MARI MAASIKAS", "accountNumber": "EE001234567890123456"}
  ],
  "combinedOfferings": [
    {"id": "offering-1", "offeringType": "PARENTAL", "statusChanged": "2026-01-02",
     "accountNumber": "EE001234567890123456", "Dropped": "TOPSECRET"}
  ],
  "migrated": false,
  "decisions": [
    {
      "decisionId": "decision-1",
      "decisionCode": "GRANT",
      "documentNumber": "DOC-1",
      "benefitCode": "FB",
      "startAt": "2026-01-01T00:00:00",
      "files": [
        {"id": "file-1", "fileName": "decision.pdf", "accountNumber": "EE001234567890123456"}
      ],
      "subDecisions": [
        {
          "decisionId": "decision-2",
          "decisionCode": "CHANGE",
          "documentNumber": "DOC-2",
          "benefitCode": "FB",
          "startAt": "2026-02-01T00:00:00",
          "files": [],
          "subDecisions": [],
          "accountNumber": "EE001234567890123456"
        }
      ],
      "accountNumber": "EE001234567890123456"
    }
  ],
  "payoutInfo": {
    "bank": "TEST BANK",
    "owner": "MARI MAASIKAS",
    "value": "EE001234567890123456",
    "unlistedAccount": "EE001234567890123456"
  },
  "accountNumber": "EE001234567890123456",
  "Dropped": "TOPSECRET"
}`

const fakeSKAPaymentDetailJSON = `{
  "id": "22222222-3333-4444-8555-666666666661",
  "payoutDate": "2026-02-15",
  "totalPayableAmount": 120.5,
  "canceled": false,
  "closingInfo": {"closed": false, "closingTime": null},
  "confirmedDate": "2026-02-10",
  "personName": "MARI MAASIKAS",
  "receiverId": 123456,
  "accountNumber": "EE001234567890123456",
  "payoutNoticeDetails": {
    "incomeTax": {
      "appliedTaxFreeAmount": 500,
      "benefitTotalBeforeIncomeTax": 120.5,
      "declaredTaxFreeAmount": 0,
      "incomeTaxRate": 0,
      "withheldIncomeTax": 0,
      "accountNumber": "EE001234567890123456"
    },
    "payoutChannel": {
      "bankBic": "TESTEEXX",
      "bankName": "TEST BANK",
      "ownerName": "MARI MAASIKAS",
      "payoutChannelReferenceValue": "EE001234567890123456",
      "payoutChannelType": "ELECTRONIC_PAYMENT",
      "accountNumber": "EE001234567890123456"
    },
    "payoutMonthlyTotals": [
      {
        "benefitPerDay": 10.5,
        "benefitType": "PARENTAL_BENEFIT",
        "calculationInfo": {
          "daysInMonth": 28,
          "eligibleDays": 20,
          "limitedReduction": false,
          "proportionate": true,
          "reductionApplied": false,
          "referenceAmount": 500,
          "year": 2026,
          "accountNumber": "EE001234567890123456"
        },
        "isDailyRateBenefit": true,
        "payableAmountAfterReduction": 105.0,
        "periods": [
          {"startOn": "2026-02-01", "endOn": "2026-02-20",
           "accountNumber": "EE001234567890123456"}
        ],
        "reportedIncome": 0,
        "subjectNames": ["MARI MAASIKAS"],
        "supportsIncomeReduction": false,
        "totalBenefit": 210.0,
        "totalDays": 20,
        "withheldReduction": 0,
        "accountNumber": "EE001234567890123456"
      }
    ],
    "unlistedAccount": "EE001234567890123456",
    "Dropped": "TOPSECRET"
  },
  "unlistedAccount": "EE001234567890123456"
}`

var fakeSKAPaymentItems = []string{
	`{"id":"22222222-3333-4444-8555-666666666661","payoutDate":"2026-02-15","payoutAmount":120.5,"confirmationDate":"2026-02-10","canceled":false,"closingInfo":{"closed":false,"closingTime":null},"receiverId":123456,"accountNumber":"EE001234567890123456"}`,
	`{"id":"22222222-3333-4444-8555-666666666662","payoutDate":"2026-02-01","payoutAmount":85,"confirmationDate":"2026-01-25","canceled":false,"closingInfo":{"closed":false,"closingTime":null},"receiverId":123456,"unlistedAccount":"EE001234567890123456"}`,
	`{"id":"22222222-3333-4444-8555-666666666663","payoutDate":"2026-01-15","payoutAmount":40.25,"confirmationDate":"2026-01-10","canceled":true,"closingInfo":{"closed":true,"closingTime":"2026-01-20T12:00:00"},"receiverId":123456}`,
}

func fakeSKAPaymentsPageJSON(page, size int) string {
	content := "[]"
	if page >= 0 && size > 0 {
		start := page * size
		if start < len(fakeSKAPaymentItems) {
			end := start + size
			if end > len(fakeSKAPaymentItems) {
				end = len(fakeSKAPaymentItems)
			}
			content = "[" + strings.Join(fakeSKAPaymentItems[start:end], ",") + "]"
		}
	}
	totalPages := 0
	if size > 0 {
		totalPages = (len(fakeSKAPaymentItems) + size - 1) / size
	}
	return fmt.Sprintf(`{"content":%s,"totalElements":%d,"totalPages":%d}`,
		content, len(fakeSKAPaymentItems), totalPages)
}
