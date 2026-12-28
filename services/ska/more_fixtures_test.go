package ska

import (
	"fmt"
	"strings"
)

// Synthetic values for the leave, pension, applications and inbox tools. None
// of them is a real record, account number or document.
const (
	fakeSKAAllowancePlanningPath = "/auth/gateway/dashboard/portal/api/allowance-planning"
	fakeSKAPaternityLeavePath    = "/auth/gateway/familyallowance/portal/api/paternity-leave"
	fakeSKASeniorityPath         = "/auth/gateway/pension-seniority/portal/api/qualifying-periods/seniority-total"
	fakeSKAPensionDataPath       = "/auth/gateway/pension-application/portal/api/applicant/pension-data"
	fakeSKAFundedVisibilityPath  = "/auth/gateway/funded-pension-payments/portal/api/benefit/visibility"
	fakeSKAFundedPensionPath     = "/auth/gateway/funded-pension-payments/portal/api/benefit/list"
	fakeSKADisabilityAppsPath    = "/auth/gateway/disability-application/portal/api/applications"
	fakeSKADisabilityQualsPath   = "/auth/gateway/disability-application/portal/api/qualifications"
	fakeSKAPensionAppsPath       = "/auth/gateway/pension-application/portal/api/applications"
	fakeSKAAlimonyReportsPath    = "/auth/gateway/maintenance-allowance/portal/api/alimony-reports"
	fakeSKAEligibilityPath       = "/auth/gateway/maintenance-allowance/portal/api/alimony-reports/eligibility"
	fakeSKAInboxPath             = "/auth/gateway/client-inquiry/portal/api/inbox"
	fakeSKADocumentsIncomingPath = "/auth/gateway/document-management/portal/api/documents/incoming"
	fakeSKADocumentsOtherPath    = "/auth/gateway/document-management/portal/api/documents/other"

	fakeSKADocLink  = "https://example.invalid/document-link"
	fakeSKADocBody  = "SYNTHETICDOCBODY"
	fakeSKADocTitle = "SYNTHETIC DOCUMENT TITLE"
)

const fakeSKAAllowancePlanningJSON = `{
  "customerPlanningAllowed": true,
  "allowancePlans": [
    {
      "type": "CHILD_LEAVE",
      "child": {
        "id": "50001010002",
        "name": "JURI MAASIKAS",
        "iBAN": 123456789,
        "hRef": "/relative/document",
        "Dropped": "TOPSECRET"
      },
      "unusedDays": 120,
      "lastPlannableDate": "2026-12-31",
      "monthlyAmount": 1000.5,
      "monthlyRate": 1.5,
      "period": {"startOn": "2026-01-01", "endOn": "2026-12-31"},
      "subjects": [{"id": "50001010002", "name": "SUBJECTSECRET"}],
      "Dropped": "TOPSECRET"
    }
  ],
  "Dropped": "TOPSECRET"
}`

const fakeSKAPaternityLeaveJSON = `{
  "births": [
    {
      "id": 9001,
      "allowanceType": "PATERNITY_LEAVE",
      "dateOfBirth": "2026-02-01",
      "plannedDays": 10,
      "unplannedDays": 20,
      "planningAllowed": true,
      "subjects": ["SUBJECTSECRET"],
      "iBAN": 123456789,
      "hRef": "/relative/document",
      "Dropped": "TOPSECRET"
    }
  ],
  "Dropped": "TOPSECRET"
}`

const fakeSKASeniorityJSON = `{"years":20,"months":3,"days":12,"Dropped":"TOPSECRET"}`

const fakeSKAPensionDataJSON = `{"pensionDate":"2027-01-01","pensionGranted":false,"Dropped":"TOPSECRET"}`

const fakeSKAFundedVisibilityJSON = `true`

const fakeSKAFundedPensionJSON = `[
  {
    "id": "FP-1",
    "period": "2026-01",
    "amount": 100,
    "status": "PAID",
    "safe_note": "keep this funded note",
    "accountNumber": "EE001234567890123456",
    "nested": {
      "iban": "EE009999999999999999",
      "holder": "SAFE HOLDER",
      "fileContent": "SYNTHETICFILEBODY",
      "url": "https://example.invalid/funded-link",
      "note": "pay EE001234567890123456 now"
    },
    "link": "https://example.invalid/second-link",
    "data": "SYNTHETICDATA",
    "longBase64": "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2d3h5ejAxMjM0NTY3ODk=",
    "IBANEE001234567890123456": "funded key leak 1",
    "gb00 test 1234 5678 9012 34": "funded key leak 2",
    "EE00 1234 5678 9012 3456 100 EUR": "funded key leak 3",
    "iBAN": 123456789,
    "hRef": "/relative/funded"
  },
  {"id": "FP-2", "period": "2026-02", "amount": 50, "status": "PENDING"}
]`

const fakeSKADisabilityAppsJSON = `[
  {"id": "DA-1", "status": "IN_PROGRESS", "safe_note": "keep this disability application"}
]`

const fakeSKADisabilityQualsJSON = `{
  "messages": [
    {
      "id": "MSG-1",
      "title": "Safe qualification message",
      "account": "EE001234567890123456",
      "content": "SYNTHETICMESSAGEBODY",
      "file": "SYNTHETICFILE",
      "caption": "Metadata: received",
      "description": "data:text/plain,hello",
      "url": "https://example.invalid/message-link",
      "IBANEE001234567890123456": "message key leak 1",
      "gb00 test 1234 5678 9012 34": "message key leak 2",
      "EE00 1234 5678 9012 3456 100 EUR": "message key leak 3",
      "iBAN": 123456789,
      "hRef": "/relative/message"
    },
    "https://example.invalid/plain-link",
    {"id": "MSG-2", "title": "Keep this second message"}
  ],
  "qualifications": [
    {
      "applicationCode": "DIS-1",
      "applicationSystemSource": "SKA",
      "messages": [
        {
          "text": "qualification note EE00\u00a01234\u00a05678\u00a09012\u00a03456 keep this",
          "caption": "Metadata: received",
          "description": "data:image/png;base64,AAAA",
          "iban": "EE001234567890123456",
          "data": "SYNTHETICDATA"
        }
      ],
      "validUntil": "2027-01-01",
      "iBAN": 123456789,
      "hRef": "/relative/qualification",
      "Dropped": "TOPSECRET"
    }
  ],
  "Dropped": "TOPSECRET"
}`

const fakeSKAPensionAppsJSON = `[
  {
    "id": "PA-1",
    "status": "SUBMITTED",
    "safe_note": "keep this pension application",
    "profile": "safe profile",
    "userProfile": "safe user profile",
    "metadata": "safe metadata field",
    "accountNumber": "EE001234567890123456",
    "iBAN": 123456789,
    "hRef": "/relative/document",
    "PDFFile": "PDFSHORTFILE",
    "PDFData": "PDFSHORTDATA",
    "PDFLink": "relative-link-path",
    "BANKACCOUNT": 123456789,
    "nested": {
      "iban": "EE009999999999999999",
      "holder": "SAFE HOLDER",
      "fileContent": "SYNTHETICFILEBODY",
      "url": "https://example.invalid/pension-link",
      "note": "pay EE00 1234 5678 9012 3456 now"
    },
    "keyed": {
      "IBANEE001234567890123456": "account key value",
      "gb00 test 1234 5678 9012 34": "link key value",
      "EE00 1234 5678 9012 3456 100 EUR": "grouped account key value",
      "iBAN": "field key value",
      "hRef": "/relative/key-link",
      "inner": {
        "EE00\u00a01234\u00a05678\u00a09012\u00a03456": "deep account key value",
        "safe_deep": "safe deep value"
      },
      "safe_key": "safe key value"
    }
  }
]`

const fakeSKAAlimonyReportsJSON = `[
  {
    "id": "AR-1",
    "status": "SUBMITTED",
    "safe_note": "keep this alimony report",
    "accountNumber": "EE001234567890123456",
    "link": "https://example.invalid/alimony-link"
  }
]`

const fakeSKAEligibilityJSON = `{"eligible":true,"Dropped":"TOPSECRET"}`

var fakeSKAInquiries = []string{
	`{"id":"INQ-1","subject":"Synthetic inquiry one IBANEE001234567890123456 /secret/path data:text/plain,secret Metadata: received","receivedAt":"2026-02-01T10:00:00","read":false,"body":"SYNTHETICINQUIRYBODY","url":"https://example.invalid/inquiry-link","iBAN":123456789,"hRef":"/relative/inquiry"}`,
	`{"id":"INQ-2","subject":"Synthetic inquiry two about gb00 test 1234 5678 9012 34","receivedAt":"2026-02-02T11:00:00","read":true}`,
	`{"id":"INQ-3","subject":"Synthetic inquiry three EE00 1234 5678 9012 3456 100 EUR","receivedAt":"2026-02-03T12:30:00","read":false}`,
}

func fakeSKAInboxPageJSON(page, size int) string {
	content := "[]"
	if page >= 0 && size > 0 {
		start := page * size
		if start < len(fakeSKAInquiries) {
			end := start + size
			if end > len(fakeSKAInquiries) {
				end = len(fakeSKAInquiries)
			}
			content = "[" + strings.Join(fakeSKAInquiries[start:end], ",") + "]"
		}
	}
	return fmt.Sprintf(`{"unreadCount":2,"items":%s}`, content)
}

func fakeSKADocumentsPageJSON(kind string, page, size int) string {
	total := 1
	if kind == "incoming" {
		total = 4
	}
	content := "[]"
	if page >= 0 && size > 0 && page*size < total {
		content = `[{"id":"DOC-1","title":"` + fakeSKADocTitle +
			`","url":"` + fakeSKADocLink + `","body":"` + fakeSKADocBody + `"}]`
	}
	totalPages := 0
	if size > 0 {
		totalPages = (total + size - 1) / size
	}
	return fmt.Sprintf(`{"content":%s,"totalElements":%d,"totalPages":%d}`,
		content, total, totalPages)
}
