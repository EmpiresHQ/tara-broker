package health

import "github.com/EmpiresHQ/tara-broker/tara"

// endpoints is every request this plugin will ever make, exactly as the tables
// of docs/plan/E4-health.md list them. Nothing that is not here is reachable:
// bank accounts, consents, health-data-access, related persons, patient lookup
// and the booking endpoints of the digital registry are left out on purpose.
var endpoints = []tara.Endpoint{
	{Name: "token-info", Method: "GET", Path: "/sso/token-info"},
	{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
	{Name: "current-user", Method: "GET", Path: "/api/auth/current-user", AgentReadable: true},
	{Name: "switch", Method: "PUT", Path: "/api/auth/current-user", StateChanging: true, SendOrigin: true},
	{
		Name: "representatives", Method: "GET", Path: "/api/auth/representatives",
		Query: []string{"type"},
	},
	{Name: "appointments", Method: "GET", Path: "/api/appointments", AgentReadable: true},
	{Name: "referrals", Method: "GET", Path: "/api/referrals", AgentReadable: true},
	{
		Name: "prescriptions", Method: "GET", Path: "/api/prescriptions",
		Query: []string{"startDate", "endDate", "requestTypes"}, AgentReadable: true,
	},
	{
		Name: "health-history", Method: "GET", Path: "/api/health-history",
		Query: []string{"startFrom", "dateTo"}, AgentReadable: true,
	},
	{
		Name: "health-history-item", Method: "GET", Path: "/api/health-history/{id}",
		AgentReadable: true,
	},
	{Name: "immunizations", Method: "GET", Path: "/api/immunizations", AgentReadable: true},
	{
		Name: "immunization-recommendations", Method: "GET",
		Path: "/api/immunizations/recommendations", AgentReadable: true,
	},
	{
		Name: "dental-benefit", Method: "GET", Path: "/api/benefits/dental-benefit",
		AgentReadable: true,
	},
	{
		Name: "dental-prosthesis-benefit", Method: "GET",
		Path: "/api/benefits/dental-prosthesis-benefit", AgentReadable: true,
	},
	{Name: "blood-type", Method: "GET", Path: "/api/dashboard/blood-type", AgentReadable: true},
	{Name: "quicklinks", Method: "GET", Path: "/api/dashboard/quicklinks", AgentReadable: true},
	{
		Name: "practitioner", Method: "GET", Path: "/api/settings/practitioner",
		AgentReadable: true,
	},
	{
		Name: "contact-details", Method: "GET", Path: "/api/settings/contact-details",
		AgentReadable: true,
	},
	{
		Name: "ehic", Method: "GET",
		Path: "/api/settings/european-health-insurance-card", AgentReadable: true,
	},
	{Name: "work-incapacity", Method: "GET", Path: "/api/work-incapacity", AgentReadable: true},
	{
		Name: "work-ability", Method: "GET", Path: "/api/work-ability",
		Query: []string{"startDate"}, AgentReadable: true,
	},
	{Name: "dental", Method: "GET", Path: "/api/dental", AgentReadable: true},
	{Name: "dental-visits", Method: "GET", Path: "/api/dental/visit", AgentReadable: true},
	{
		Name: "health-certificate", Method: "GET",
		Path: "/api/health-certificates/{id}", AgentReadable: true,
	},
	{
		Name: "digital-registry-services", Method: "GET",
		Path:          "/api/digital-registry/services",
		Query:         []string{"requestType", "excludePaid", "searchTerm"},
		AgentReadable: true,
	},
	{
		Name: "digital-registry-providers", Method: "GET",
		Path:  "/api/digital-registry/service-provider-county",
		Query: []string{"serviceCodeContains"}, AgentReadable: true,
	},
	{
		Name: "digital-registry-slots", Method: "POST",
		Path: "/api/digital-registry/slots/search", AgentReadable: true, SendOrigin: true,
	},
	{
		Name: "digital-registry-appointments", Method: "GET",
		Path:  "/api/digital-registry/appointments",
		Query: []string{"dateFrom", "dateTo"}, AgentReadable: true,
	},
	{
		Name: patientLookupName, Method: "GET", Path: "/api/settings/patients/lookup",
		AgentReadable: true, OnlyTool: bookTool,
	},
	{
		Name: createHeldName, Method: "POST", Path: "/api/digital-registry/dr-appointments/create-held",
		StateChanging: true, AgentWriteTool: bookTool, SendOrigin: true,
	},
	{
		Name: createName, Method: "POST", Path: "/api/digital-registry/dr-appointments/create",
		StateChanging: true, AgentWriteTool: bookTool, SendOrigin: true,
	},
	{
		Name: cancelName, Method: "POST", Path: "/api/digital-registry/appointments/cancel",
		StateChanging: true, AgentWriteTool: cancelTool, SendOrigin: true,
	},
}

// Vendor media types. The portal negotiates strictly: a wrong Accept header is
// answered 406, so every endpoint is called with exactly the type the portal
// documents for it.
const (
	acceptAny                    = "*/*"
	acceptPrescriptions          = "application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8"
	acceptProsthesisBenefit      = "application/vnd.health-portal.benefits.dental-prosthesis-benefit+json;version=1.0"
	acceptPractitioner           = "application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8"
	acceptWorkIncapacity         = "application/vnd.health-portal.work.incapacity.list+json; version=2.0; charset=utf-8"
	acceptWorkAbility            = "application/vnd.health-portal.work.ability.list+json; version=2.0; charset=utf-8"
	acceptHealthCertificate      = "application/vnd.health-portal.health-certificate.details+json;version=1.0;charset=utf-8"
	acceptRegistryServices       = "application/vnd.health-portal.digital-registry.service.list+json; version=2.0; charset=utf-8"
	acceptRegistrySlots          = "application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8"
	acceptRegistryAppointments   = "application/vnd.health-portal.digital-registry.appointments-history+json; version=1.0; charset=utf-8"
	contentTypeSwitchCurrentUser = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"
	contentTypeJSON              = "application/json"
)

// acceptHeaders is the Accept header each endpoint is called with.
var acceptHeaders = map[string]string{
	"token-info":                    acceptAny,
	"refresh":                       acceptAny,
	"current-user":                  acceptAny,
	"switch":                        acceptAny,
	"representatives":               acceptAny,
	"appointments":                  acceptAny,
	"referrals":                     acceptAny,
	"prescriptions":                 acceptPrescriptions,
	"health-history":                acceptAny,
	"health-history-item":           acceptAny, // the record tool passes its own, per kind
	"immunizations":                 acceptAny,
	"immunization-recommendations":  acceptAny,
	"dental-benefit":                acceptAny,
	"dental-prosthesis-benefit":     acceptProsthesisBenefit,
	"blood-type":                    acceptAny,
	"quicklinks":                    acceptAny,
	"practitioner":                  acceptPractitioner,
	"contact-details":               acceptAny,
	"ehic":                          acceptAny,
	"work-incapacity":               acceptWorkIncapacity,
	"work-ability":                  acceptWorkAbility,
	"dental":                        acceptAny,
	"dental-visits":                 acceptAny,
	"health-certificate":            acceptHealthCertificate,
	"digital-registry-services":     acceptRegistryServices,
	"digital-registry-providers":    acceptAny,
	"digital-registry-slots":        acceptRegistrySlots,
	"digital-registry-appointments": acceptRegistryAppointments,
	patientLookupName:               acceptAny,
	createHeldName:                  acceptAny,
	createName:                      acceptAny,
	cancelName:                      acceptAny,
}
