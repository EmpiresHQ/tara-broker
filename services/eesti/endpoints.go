package eesti

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as the tables
// of docs/plan/E12-eesti.md list them.
var endpoints = []tara.Endpoint{
	{Name: "userinfo", Method: "GET", Path: "/timur/jwt/userinfo"},
	{Name: "extend", Method: "GET", Path: "/timur/jwt/extend-jwt-session", StateChanging: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
