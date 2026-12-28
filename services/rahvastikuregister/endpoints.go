package rahvastikuregister

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make: the account check
// used for login, liveness and whoami, and the session renewal. Writes and
// the data reads belong to their own later tasks.
var endpoints = []tara.Endpoint{
	{Name: "account", Method: "GET", Path: "/api/account", AgentReadable: true},
	{Name: "renew", Method: "POST", Path: "/jwt/applyrefreshtoken", StateChanging: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
