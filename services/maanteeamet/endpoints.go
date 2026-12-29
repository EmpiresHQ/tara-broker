package maanteeamet

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make. Reading is limited to
// the main page, its three navigation POSTs and the three declared GET pages.
var endpoints = []tara.Endpoint{
	{
		Name:          "main",
		Method:        "GET",
		Path:          "/pages/main.jsf",
		AgentReadable: true,
	},
	{
		Name:          "navigate",
		Method:        "POST",
		Path:          "/pages/main.jsf",
		AgentReadable: true,
		ValidateBody:  validateNavigationBody,
	},
	{
		Name:          "documents",
		Method:        "GET",
		Path:          "/pages/juht/minudokumendid/dokumendid.jsf",
		AgentReadable: true,
	},
	{
		Name:          "vehicles",
		Method:        "GET",
		Path:          "/pages/soiduk/minusoidukid/minuSoidukid.jsf",
		AgentReadable: true,
	},
	{
		Name:          "state_fees",
		Method:        "GET",
		Path:          "/pages/juht/riigiloivud/riigiloivudeVaatamine.jsf",
		AgentReadable: true,
	},
}

// acceptHTML is the Accept header sent for HTML pages.
const acceptHTML = "text/html"
