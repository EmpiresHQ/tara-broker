package eperearstikeskus

import "github.com/EmpiresHQ/tara-broker/tara"

// The portal's REST paths live below /egp_core. The three Smart-ID QR posts
// are login routes declared by the binding; the session context is the one
// service endpoint used in this task.
const (
	restPrefix = "/egp_core/rest"

	contextEndpoint = "session-context"
	contextPath     = restPrefix + "/get-session-context/"

	classificatorsPath = restPrefix + "/fetch-all-classificators/"
	generalRequestPath = restPrefix + "/general-request/"

	qrInitPath    = restPrefix + "/authenticate/smart-id/qr/init"
	qrRefreshPath = restPrefix + "/authenticate/smart-id/qr/refresh"
	qrStatusPath  = restPrefix + "/authenticate/smart-id/qr/status"
)

// endpoints is every service operation this plugin declares through the
// scoped client. The login routes belong to the binding, not to this list.
var endpoints = []tara.Endpoint{
	{
		Name:          contextEndpoint,
		Method:        "GET",
		Path:          contextPath,
		AgentReadable: true,
		SendOrigin:    true,
	},
}
