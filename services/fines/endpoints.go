package fines

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as
// docs/plan/E11-fines.md lists them. Nothing else is reachable: remember,
// downloads, checks and the bank links are left out on purpose.
//
// user is the session check the service itself calls; it also refreshes the
// session, which is why it is state-changing. The two PUT endpoints confirm a
// fine as received or noted and are deliberately ordinary agent-readable
// endpoints: the owner decided that opening a fine confirms it.
var endpoints = []tara.Endpoint{
	{Name: "user", Method: "GET", Path: "/api/user", StateChanging: true},
	{Name: "fines", Method: "GET", Path: "/api/trahviteated", AgentReadable: true},
	{Name: "fine", Method: "GET", Path: "/api/trahviteade/{nr}", AgentReadable: true},
	{Name: "received", Method: "PUT", Path: "/api/trahvkattesaadud", AgentReadable: true},
	{Name: "noted", Method: "PUT", Path: "/api/trahvjoustunud", AgentReadable: true},
}

// acceptJSON is the Accept and Content-Type the portal's page sends.
const acceptJSON = "application/json"
