package eperearstikeskus

import "github.com/EmpiresHQ/tara-broker/tara"

// The portal's REST paths live below /egp_core. The three Smart-ID QR posts
// are login routes declared by the binding; the service endpoints are the
// session context, the code tables, the canonical FETCH operation and the
// named SAVE operation for a new question.
const (
	restPrefix = "/egp_core/rest"

	contextEndpoint = "session-context"
	contextPath     = restPrefix + "/get-session-context/"

	classificatorsEndpoint = "classificators"
	classificatorsPath     = restPrefix + "/fetch-all-classificators/"
	fetchEndpoint          = "fetch"
	questionEndpoint       = "question"
	generalRequestPath     = restPrefix + "/general-request/"

	qrInitPath    = restPrefix + "/authenticate/smart-id/qr/init"
	qrRefreshPath = restPrefix + "/authenticate/smart-id/qr/refresh"
	qrStatusPath  = restPrefix + "/authenticate/smart-id/qr/status"

	cardChallengePath = restPrefix + "/authenticate/id-card/challenge"
	cardAuthPath      = restPrefix + "/authenticate/id-card/auth"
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
	{
		Name:          classificatorsEndpoint,
		Method:        "POST",
		Path:          classificatorsPath,
		AgentReadable: true,
		SendOrigin:    true,
		ValidateBody:  validateClassificatorsBody,
	},
	{
		Name:          fetchEndpoint,
		Method:        "POST",
		Path:          generalRequestPath,
		AgentReadable: true,
		SendOrigin:    true,
		ValidateBody:  validateFetchBody,
	},
	{
		Name:           questionEndpoint,
		Method:         "POST",
		Path:           generalRequestPath,
		StateChanging:  true,
		AgentWriteTool: questionToolName,
		SendOrigin:     true,
		ValidateBody:   validateQuestionBody,
	},
}
