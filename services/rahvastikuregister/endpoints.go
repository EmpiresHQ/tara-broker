package rahvastikuregister

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make: the account check
// used for login, liveness and whoami, the data tools, the two previewed
// writes and the session renewal.
var endpoints = []tara.Endpoint{
	{Name: "account", Method: "GET", Path: "/api/account", AgentReadable: true},
	{Name: "applicant_people", Method: "GET", Path: "/api/personaldata/applicant-people", AgentReadable: true, OnlyTool: "person"},
	{Name: "person_data", Method: "GET", Path: "/api/personaldata/data/{code}", AgentReadable: true, OnlyTool: "person"},
	{Name: "properties", Method: "GET", Path: "/api/property/all", AgentReadable: true, OnlyTool: "properties"},
	{Name: "applications", Method: "GET", Path: "/api/application/all", AgentReadable: true, OnlyTool: "applications"},
	{Name: "notices", Method: "GET", Path: "/api/notifications/get", Query: []string{"page", "pageSize", "filter"}, AgentReadable: true, OnlyTool: "notices"},
	{Name: "data_use", Method: "GET", Path: "/api/data-tracker", AgentReadable: true, OnlyTool: "data_use"},
	{Name: "restrictions", Method: "GET", Path: "/api/access-restriction/all", AgentReadable: true, OnlyTool: "restrictions"},
	{Name: "restriction_applicants", Method: "GET", Path: "/api/personaldata/applicant-people", AgentReadable: true, OnlyTool: "set_restriction"},
	{Name: "restriction_list", Method: "GET", Path: "/api/access-restriction/all", AgentReadable: true, OnlyTool: "set_restriction"},
	{Name: "restriction_set", Method: "POST", Path: "/api/access-restriction/lae", StateChanging: true, AgentWriteTool: "set_restriction", AcceptAny2xx: true},
	{Name: "residence_applications", Method: "GET", Path: "/api/application/all", AgentReadable: true, OnlyTool: "answer_residence_consent"},
	{Name: "residence_detail", Method: "GET", Path: "/api/application/residence/{id}", AgentReadable: true, OnlyTool: "answer_residence_consent"},
	{Name: "residence_confirm", Method: "PUT", Path: "/api/application/residence/confirm/{id}", StateChanging: true, AgentWriteTool: "answer_residence_consent", AcceptAny2xx: true, ValidateBody: validateResidenceConfirmBody},
	{Name: "residence_cancel", Method: "DELETE", Path: "/api/application/residence/cancel/{id}", StateChanging: true, AgentWriteTool: "answer_residence_consent", AcceptAny2xx: true},
	{Name: "renew", Method: "POST", Path: "/jwt/applyrefreshtoken", StateChanging: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
