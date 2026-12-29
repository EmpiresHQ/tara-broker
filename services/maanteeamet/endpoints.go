package maanteeamet

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make. The main page is the
// only declared route: the core refuses redirects, so the plugin reads
// /pages/main.jsf directly instead of /main.jsf.
var endpoints = []tara.Endpoint{
	{
		Name:          "main",
		Method:        "GET",
		Path:          "/pages/main.jsf",
		AgentReadable: true,
	},
}

// acceptHTML is the Accept header sent for the main HTML page.
const acceptHTML = "text/html"
