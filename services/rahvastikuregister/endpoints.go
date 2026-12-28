package rahvastikuregister

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make: the account check
// used for login, liveness and whoami, the read-only data tools and the
// session renewal. Writes belong to their own later tasks.
var endpoints = []tara.Endpoint{
	{Name: "account", Method: "GET", Path: "/api/account", AgentReadable: true},
	{Name: "applicant_people", Method: "GET", Path: "/api/personaldata/applicant-people", AgentReadable: true, OnlyTool: "person"},
	{Name: "person_data", Method: "GET", Path: "/api/personaldata/data/{code}", AgentReadable: true, OnlyTool: "person"},
	{Name: "properties", Method: "GET", Path: "/api/property/all", AgentReadable: true, OnlyTool: "properties"},
	{Name: "applications", Method: "GET", Path: "/api/application/all", AgentReadable: true, OnlyTool: "applications"},
	{Name: "notices", Method: "GET", Path: "/api/notifications/get", Query: []string{"page", "pageSize", "filter"}, AgentReadable: true, OnlyTool: "notices"},
	{Name: "data_use", Method: "GET", Path: "/api/data-tracker", AgentReadable: true, OnlyTool: "data_use"},
	{Name: "restrictions", Method: "GET", Path: "/api/access-restriction/all", AgentReadable: true, OnlyTool: "restrictions"},
	{Name: "renew", Method: "POST", Path: "/jwt/applyrefreshtoken", StateChanging: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
