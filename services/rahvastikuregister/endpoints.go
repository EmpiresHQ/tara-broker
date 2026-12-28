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
	{Name: "renew", Method: "POST", Path: "/jwt/applyrefreshtoken", StateChanging: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
