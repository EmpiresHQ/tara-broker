package eesti

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as the tables
// of docs/plan/E12-eesti.md list them.
var endpoints = []tara.Endpoint{
	{Name: "userinfo", Method: "GET", Path: "/timur/jwt/userinfo", AgentReadable: true},
	{Name: "extend", Method: "GET", Path: "/timur/jwt/extend-jwt-session", StateChanging: true},
	{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
	{Name: "usages", Method: "GET", Path: "/andmejalgija/api/v1/usages", Query: []string{"dataSystemCodes"}, AgentReadable: true},
	{Name: "person", Method: "GET", Path: "/api/xroad/v3/rr/kodanik/info", AgentReadable: true},
	{Name: "documents", Method: "GET", Path: "/api/xroad/v3/politsei_ja_piirivalveamet/kodanik/dokumentide_loetelu", AgentReadable: true},
	{Name: "licences", Method: "GET", Path: "/api/xroad/v2/liiklusregister/kodanik/juhilubade_loetelu", AgentReadable: true},
	{Name: "vehicles", Method: "GET", Path: "/api/xroad/v2/liiklusregister/kodanik/soidukite_loetelu", Query: []string{"size"}, AgentReadable: true},
	{Name: "properties", Method: "GET", Path: "/api/xroad/v2/kinnistusraamat/kodanik/kinnistud_loetelu", Query: []string{"size"}, AgentReadable: true},
	{Name: "insurance", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/info", AgentReadable: true},
	{Name: "ehic", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/euroopa_ravikindlustuskaart", AgentReadable: true},
	{Name: "dental", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/hambaravi_jaak", AgentReadable: true},
	{Name: "prosthetics", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/proteesiravi_jaak", AgentReadable: true},
	{Name: "payout_account", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/konto", AgentReadable: true},
	{Name: "health_certificates", Method: "GET", Path: "/api/xroad/v2/digilugu/kodanik/tervisetoendid", AgentReadable: true},
	{Name: "work_ability", Method: "GET", Path: "/api/xroad/v1/tkis/kodanik/tvhtoend", AgentReadable: true},
	{Name: "notary", Method: "GET", Path: "/api/xroad/v2/notar/kodanik/tehingute_loetelu", AgentReadable: true},
	{Name: "sick_leave", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/tvl_loetelu", Query: []string{"fromDate", "toDate", "size"}, AgentReadable: true},
	{Name: "tax_debt", Method: "GET", Path: "/api/xroad/v1/vpt", Query: []string{"date"}, AgentReadable: true},
}

// acceptJSON is the Accept header every request of this plugin sends.
const acceptJSON = "application/json"
