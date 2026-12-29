package ska

import (
	"fmt"
	"strings"
)

// Synthetic values for the leave, pension, applications and inbox tools. None
// of them is a real record or document.
const (
	fakeSKAAllowancePlanningPath   = "/auth/gateway/dashboard/portal/api/allowance-planning"
	fakeSKAPaternityLeavePath      = "/auth/gateway/familyallowance/portal/api/paternity-leave"
	fakeSKASeniorityPath           = "/auth/gateway/pension-seniority/portal/api/qualifying-periods/seniority-total"
	fakeSKAPensionDataPath         = "/auth/gateway/pension-application/portal/api/applicant/pension-data"
	fakeSKAFundedVisibilityPath    = "/auth/gateway/funded-pension-payments/portal/api/benefit/visibility"
	fakeSKAFundedPensionPath       = "/auth/gateway/funded-pension-payments/portal/api/benefit/list"
	fakeSKADisabilityAppsPath      = "/auth/gateway/disability-application/portal/api/applications"
	fakeSKADisabilityQualsPath     = "/auth/gateway/disability-application/portal/api/qualifications"
	fakeSKAPensionAppsPath         = "/auth/gateway/pension-application/portal/api/applications"
	fakeSKAAlimonyReportsPath      = "/auth/gateway/maintenance-allowance/portal/api/alimony-reports"
	fakeSKAEligibilityPath         = "/auth/gateway/maintenance-allowance/portal/api/alimony-reports/eligibility"
	fakeSKAInboxPath               = "/auth/gateway/client-inquiry/portal/api/inbox"
	fakeSKAMessageSubjectsPath     = "/auth/gateway/client-inquiry/portal/api/message-subjects"
	fakeSKAInboxNewPath            = "/auth/gateway/client-inquiry/portal/api/inbox/new"
	fakeSKAChildLeaveMetaPath      = "/auth/gateway/parental-benefit/portal/api/allowances/child-leave-allowance-plan-meta-info"
	fakeSKAChildLeaveAccountsPath  = "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-bank-accounts"
	fakeSKAChildLeaveEmployersPath = "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-employers"
	fakeSKAChildLeavePlanPath      = "/auth/gateway/parental-benefit/portal/api/allowances"
	fakeSKADocumentsIncomingPath   = "/auth/gateway/document-management/portal/api/documents/incoming"
	fakeSKADocumentsOtherPath      = "/auth/gateway/document-management/portal/api/documents/other"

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
      "dateOfBirth": "01.02.2026",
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
    "nested": {
      "holder": "SAFE HOLDER",
      "fileContent": "SYNTHETICFILEBODY",
      "url": "https://example.invalid/funded-link",
      "note": "SYNTHETICNOTE"
    },
    "link": "https://example.invalid/second-link",
    "data": "SYNTHETICDATA",
    "longBase64": "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2d3h5ejAxMjM0NTY3ODk=",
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
      "content": "SYNTHETICMESSAGEBODY",
      "file": "SYNTHETICFILE",
      "caption": "Metadata: received",
      "description": "data:text/plain,hello",
      "url": "https://example.invalid/message-link",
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
          "text": "qualification note keep this",
          "caption": "Metadata: received",
          "description": "data:image/png;base64,AAAA",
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
    "hidden_key": "hidden value",
    "iBAN": 123456789,
    "hRef": "/relative/document",
    "keyed": {
      "hidden_key": "key value"
    }
  }
]`

const fakeSKAAlimonyReportsJSON = `[
  {
    "id": "AR-1",
    "status": "SUBMITTED",
    "safe_note": "keep this alimony report",
    "hidden_key": "hidden report"
  }
]`

const fakeSKAEligibilityJSON = `{"eligible":true,"Dropped":"TOPSECRET"}`

const fakeSKAMessageSubjectsJSON = `[
  {
    "id": "SUBJ-1",
    "domain": "FAMILY",
    "name": {"et": "Peretoetus", "en": "Family benefit", "ru": "Семейное пособие"},
    "description": {"et": "Küsimus peretoetuse kohta", "en": "Question about a family benefit", "ru": "Вопрос о семейном пособии"},
    "Dropped": "TOPSECRET"
  },
  {
    "id": "SUBJ-2",
    "domain": "PENSION",
    "name": {"et": "Pension", "en": "Pension", "ru": "Пенсия"},
    "description": {"et": "Küsimus pensioni kohta", "en": "Question about a pension", "ru": "Вопрос о пенсии"},
    "url": "https://example.invalid/subject-link"
  },
  {
    "id": "SUBJ-3",
    "domain": "FAMILY",
    "name": {"et": "Lapsehoolduspuhkus", "en": "Parental leave", "ru": "Отпуск по уходу за ребенком"},
    "description": {"et": "Küsimus lapsehoolduspuhkuse kohta", "en": "Question about parental leave", "ru": "Вопрос об отпуске по уходу за ребенком"}
  }
]`

const fakeSKAMessageSubjectsMixedJSON = `[
  {
    "id": "SUBJ-1",
    "domain": "FAMILY",
    "name": {"et": "Peretoetus", "en": "Family benefit", "ru": "Семейное пособие"},
    "description": {"et": "Küsimus peretoetuse kohta", "en": "Question about a family benefit", "ru": "Вопрос о семейном пособии"},
    "Dropped": "TOPSECRET"
  },
  {
    "id": "SUBJ-4",
    "domain": "PENSION",
    "name": {"et": "Pension", "en": "Pension", "ru": "Пенсия"},
    "url": "https://example.invalid/subject-link"
  },
  {
    "id": "SUBJ-5",
    "domain": "PENSION",
    "name": {"et": "Tulevane pension", "en": "Future pension", "ru": "Будущая пенсия"}
  }
]`

const fakeSKAChildLeaveMetaJSON = `{
  "allowedPlanningRange": {"startOn": "2026-01-01", "endOn": "2026-12-31"},
  "disabledDates": ["2026-06-15", "2026-07-01"],
  "eligibilityEndDate": "2026-12-31",
  "plannedDays": 10,
  "unplannedDays": 120,
  "subjectFullName": "JURI MAASIKAS",
  "Dropped": "TOPSECRET"
}`

const fakeSKAChildLeaveAccountsJSON = `["EE001234567890123456", "EE009876543210987654"]`

const fakeSKAChildLeaveEmployersJSON = `[
  {"registryCode": "12345678", "name": "SYNTHETIC EMPLOYER ONE", "Dropped": "TOPSECRET"},
  {"registryCode": "87654321", "name": "SYNTHETIC EMPLOYER TWO"},
  {"registryCode": "11112222", "name": "SYNTHETIC EMPLOYER THREE", "address": "TOPSECRET"}
]`

var fakeSKAInquiries = []string{
	`{"id":"INQ-1","subject":"Synthetic inquiry one /secret/path Metadata: received","receivedAt":"2026-02-01T10:00:00","read":false,"body":"SYNTHETICINQUIRYBODY","url":"https://example.invalid/inquiry-link","iBAN":123456789,"hRef":"/relative/inquiry"}`,
	`{"id":"INQ-2","subject":"Synthetic inquiry two ZZ00 1234 5678 9012 3456 100,50€","receivedAt":"2026-02-02T11:00:00","read":true}`,
	`{"id":"INQ-3","subject":"Synthetic inquiry three details?token=TEST_MARKER","receivedAt":"2026-02-03T12:30:00","read":false}`,
}

func fakeSKAInboxPageJSON(page, size int) string {
	return fakeSKAInboxPageItemsJSON(fakeSKAInquiries, page, size)
}

func fakeSKAInboxPageItemsJSON(items []string, page, size int) string {
	content := "[]"
	if page >= 0 && size > 0 {
		start := page * size
		if start < len(items) {
			end := start + size
			if end > len(items) {
				end = len(items)
			}
			content = "[" + strings.Join(items[start:end], ",") + "]"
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
