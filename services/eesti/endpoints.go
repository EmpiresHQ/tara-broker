package eesti

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as the tables
// of docs/plan/E12-eesti.md list them.
var endpoints = []tara.Endpoint{
	{Name: "userinfo", Method: "GET", Path: "/timur/jwt/userinfo", AgentReadable: true},
	{Name: "extend", Method: "GET", Path: "/timur/jwt/extend-jwt-session", StateChanging: true},
	{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
	{Name: "usages", Method: "GET", Path: "/andmejalgija/api/v1/usages", Query: []string{"dataSystemCodes"}, AgentReadable: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
