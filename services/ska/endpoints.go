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
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"

// sessionCookie is the one persisted portal cookie.
const sessionCookie = "SESSION"
