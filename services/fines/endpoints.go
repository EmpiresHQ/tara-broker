package fines

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as
// docs/plan/E11-fines.md lists them. Nothing else is reachable: remember,
// downloads, checks and the bank links are left out on purpose.
//
// user is the session check the service itself calls; it also refreshes the
// session, which is why it is state-changing. The two PUT endpoints are the
// labelled E11 acknowledgement exception the owner decided on: opening a fine
// confirms it. OnlyTool narrows them to the fine tool, and the fine tool alone
// carries the matching fixed Effect. Ordinary reads stay unrestricted reads.
var endpoints = []tara.Endpoint{
	{Name: "user", Method: "GET", Path: "/api/user", StateChanging: true},
	{Name: "fines", Method: "GET", Path: "/api/trahviteated", AgentReadable: true},
	{Name: "fine", Method: "GET", Path: "/api/trahviteade/{nr}", AgentReadable: true},
	{Name: "received", Method: "PUT", Path: "/api/trahvkattesaadud", AgentReadable: true, OnlyTool: "fine"},
	{Name: "noted", Method: "PUT", Path: "/api/trahvjoustunud", AgentReadable: true, OnlyTool: "fine"},
}

// acceptJSON is the Accept and Content-Type the portal's page sends.
const acceptJSON = "application/json"
