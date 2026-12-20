package perearst24

import "github.com/EmpiresHQ/tara-broker/tara"

// configPath is the portal's config and session check path.
const configPath = "/api/config"

// endpoints is every request this plugin makes through the scoped client. The
// session check GET /api/config is the only T7a request; patient endpoints
// arrive with their tools. POST /api/login/extend is deliberately absent:
// what it buys was never measured (E22-T1), and the session policy is Passive.
var endpoints = []tara.Endpoint{
	{Name: "config", Method: "GET", Path: configPath, SendOrigin: true},
}
