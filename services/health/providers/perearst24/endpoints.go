package perearst24

import "github.com/EmpiresHQ/tara-broker/tara"

// configPath is the portal's config and session check path.
const configPath = "/api/config"

// contactsPath is the patient conversation list below /api/prm/patient.
const contactsPath = "/api/prm/patient/e-contacts"

// timelinePath is one verified conversation's timeline. The only path
// argument is the verified member conversation id.
const timelinePath = contactsPath + "/{id}/timeline"

// The two send_message write routes: an open conversation uses info and a
// completed conversation uses reopen. Both carry the verified conversation id
// as their only path argument and the exact info body.
const (
	infoEndpoint   = "info"
	reopenEndpoint = "reopen"
	infoPath       = contactsPath + "/{id}/info"
	reopenPath     = contactsPath + "/{id}/reopen"
)

// endpoints is every request this plugin makes through the scoped client.
// POST /api/login/extend is deliberately absent: what it buys was never
// measured (E22-T1), and the session policy is Passive. The two named writes
// belong only to the send_message tool and each validates its exact body.
var endpoints = []tara.Endpoint{
	{Name: "config", Method: "GET", Path: configPath, AgentReadable: true, SendOrigin: true},
	{
		Name: "e-contacts", Method: "GET", Path: contactsPath,
		Query: []string{"size", "page"}, AgentReadable: true, SendOrigin: true,
	},
	{
		Name: "timeline", Method: "GET", Path: timelinePath,
		AgentReadable: true, SendOrigin: true,
	},
	{
		Name: "clinics", Method: "GET", Path: clinicsPath,
		Query: []string{"personId", "locale"}, AgentReadable: true, SendOrigin: true,
	},
	{
		Name: "e-contact-types", Method: "GET", Path: contactTypesPath,
		Query: []string{"locale"}, AgentReadable: true, SendOrigin: true,
	},
	{
		Name: infoEndpoint, Method: "POST", Path: infoPath,
		StateChanging: true, AgentWriteTool: "send_message", SendOrigin: true,
		ValidateBody: validateInfoWriteBody,
	},
	{
		Name: reopenEndpoint, Method: "POST", Path: reopenPath,
		StateChanging: true, AgentWriteTool: "send_message", SendOrigin: true,
		ValidateBody: validateInfoWriteBody,
	},
}
