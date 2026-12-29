package ska

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make. Reads use userinfo;
// extend is the same route with userActive=true and renews the session.
var endpoints = []tara.Endpoint{
	{Name: "userinfo", Method: "GET", Path: "/auth/session/userinfo", AgentReadable: true},
	{
		Name:          "extend",
		Method:        "GET",
		Path:          "/auth/session/userinfo",
		Query:         []string{"userActive"},
		StateChanging: true,
	},
	{
		Name:          "benefits",
		Method:        "GET",
		Path:          "/auth/gateway/benefit/portal/api/benefits",
		AgentReadable: true,
		OnlyTool:      "benefits",
	},
	{
		Name:          "benefit",
		Method:        "GET",
		Path:          "/auth/gateway/benefit/portal/api/benefits/{id}",
		AgentReadable: true,
		OnlyTool:      "benefits",
	},
	{
		Name:          "payments",
		Method:        "GET",
		Path:          "/auth/gateway/parental-benefit/portal/api/payout-notice/all",
		Query:         []string{"page", "size", "sort"},
		AgentReadable: true,
		OnlyTool:      "payments",
	},
	{
		Name:          "payment",
		Method:        "GET",
		Path:          "/auth/gateway/parental-benefit/portal/api/payout-notice/{id}",
		AgentReadable: true,
		OnlyTool:      "payments",
	},
	{
		Name:          "allowance_planning",
		Method:        "GET",
		Path:          "/auth/gateway/dashboard/portal/api/allowance-planning",
		AgentReadable: true,
		OnlyTool:      "leave_days",
	},
	{
		Name:          "child_leave_planning",
		Method:        "GET",
		Path:          "/auth/gateway/dashboard/portal/api/allowance-planning",
		AgentReadable: true,
		OnlyTool:      "plan_child_leave",
	},
	{
		Name:          "child_leave_meta",
		Method:        "GET",
		Path:          "/auth/gateway/parental-benefit/portal/api/allowances/child-leave-allowance-plan-meta-info",
		Query:         []string{"subjectId"},
		AgentReadable: true,
		OnlyTool:      "plan_child_leave",
	},
	{
		Name:          "child_leave_accounts",
		Method:        "GET",
		Path:          "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-bank-accounts",
		AgentReadable: true,
		OnlyTool:      "plan_child_leave",
	},
	{
		Name:          "child_leave_employers",
		Method:        "GET",
		Path:          "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-employers",
		Query:         []string{"receiverId"},
		AgentReadable: true,
		OnlyTool:      "plan_child_leave",
	},
	{
		Name:           "child_leave_plan",
		Method:         "POST",
		Path:           "/auth/gateway/parental-benefit/portal/api/allowances",
		StateChanging:  true,
		AgentWriteTool: "plan_child_leave",
		AcceptAny2xx:   true,
		ValidateBody:   validatePlanChildLeaveBody,
	},
	{
		Name:          "paternity_leave",
		Method:        "GET",
		Path:          "/auth/gateway/familyallowance/portal/api/paternity-leave",
		AgentReadable: true,
		OnlyTool:      "leave_days",
	},
	{
		Name:          "seniority",
		Method:        "GET",
		Path:          "/auth/gateway/pension-seniority/portal/api/qualifying-periods/seniority-total",
		AgentReadable: true,
		OnlyTool:      "pension",
	},
	{
		Name:          "pension_data",
		Method:        "GET",
		Path:          "/auth/gateway/pension-application/portal/api/applicant/pension-data",
		AgentReadable: true,
		OnlyTool:      "pension",
	},
	{
		Name:          "funded_visibility",
		Method:        "GET",
		Path:          "/auth/gateway/funded-pension-payments/portal/api/benefit/visibility",
		AgentReadable: true,
		OnlyTool:      "pension",
	},
	{
		Name:          "funded_pension",
		Method:        "GET",
		Path:          "/auth/gateway/funded-pension-payments/portal/api/benefit/list",
		AgentReadable: true,
		OnlyTool:      "pension",
	},
	{
		Name:          "disability_applications",
		Method:        "GET",
		Path:          "/auth/gateway/disability-application/portal/api/applications",
		AgentReadable: true,
		OnlyTool:      "applications",
	},
	{
		Name:          "disability_qualifications",
		Method:        "GET",
		Path:          "/auth/gateway/disability-application/portal/api/qualifications",
		AgentReadable: true,
		OnlyTool:      "applications",
	},
	{
		Name:          "pension_applications",
		Method:        "GET",
		Path:          "/auth/gateway/pension-application/portal/api/applications",
		AgentReadable: true,
		OnlyTool:      "applications",
	},
	{
		Name:          "alimony_reports",
		Method:        "GET",
		Path:          "/auth/gateway/maintenance-allowance/portal/api/alimony-reports",
		AgentReadable: true,
		OnlyTool:      "applications",
	},
	{
		Name:          "maintenance_eligibility",
		Method:        "GET",
		Path:          "/auth/gateway/maintenance-allowance/portal/api/alimony-reports/eligibility",
		AgentReadable: true,
		OnlyTool:      "applications",
	},
	{
		Name:          "inbox",
		Method:        "GET",
		Path:          "/auth/gateway/client-inquiry/portal/api/inbox",
		Query:         []string{"page", "size"},
		AgentReadable: true,
		OnlyTool:      "inbox",
	},
	{
		Name:          "inquiry_inbox",
		Method:        "GET",
		Path:          "/auth/gateway/client-inquiry/portal/api/inbox",
		Query:         []string{"page", "size"},
		AgentReadable: true,
		OnlyTool:      "send_inquiry",
	},
	{
		Name:          "message_subjects",
		Method:        "GET",
		Path:          "/auth/gateway/client-inquiry/portal/api/message-subjects",
		AgentReadable: true,
		OnlyTool:      "send_inquiry",
	},
	{
		Name:              "inquiry_new",
		Method:            "POST",
		Path:              "/auth/gateway/client-inquiry/portal/api/inbox/new",
		StateChanging:     true,
		AgentWriteTool:    "send_inquiry",
		AcceptAny2xx:      true,
		MultipartJSONPart: "message",
		ValidateBody:      validateNewInquiryBody,
	},
	{
		Name:              "inquiry_reply",
		Method:            "POST",
		Path:              "/auth/gateway/client-inquiry/portal/api/inbox/{id}/reply",
		StateChanging:     true,
		AgentWriteTool:    "send_inquiry",
		AcceptAny2xx:      true,
		MultipartJSONPart: "reply",
		ValidateBody:      validateReplyInquiryBody,
	},
	{
		Name:          "documents_incoming",
		Method:        "GET",
		Path:          "/auth/gateway/document-management/portal/api/documents/incoming",
		Query:         []string{"page", "size"},
		AgentReadable: true,
		OnlyTool:      "inbox",
	},
	{
		Name:          "documents_other",
		Method:        "GET",
		Path:          "/auth/gateway/document-management/portal/api/documents/other",
		Query:         []string{"page", "size"},
		AgentReadable: true,
		OnlyTool:      "inbox",
	},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"

// sessionCookie is the required portal session cookie.
const sessionCookie = "SESSION"

// csrfCookie is the optional portal CSRF cookie; only named writes use it.
const csrfCookie = "XSRF-TOKEN"

// csrfHeader is the core-filled header of a named write.
const csrfHeader = "X-XSRF-TOKEN"
