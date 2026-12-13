package health

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// Vendor media types. The portal is strict: most /api endpoints answer 406
// unless they get exactly the type their controller produces.
const (
	acceptPrescriptions = PrescriptionAccept
	acceptWorkIncap     = "application/vnd.health-portal.work.incapacity.list+json; version=2.0; charset=utf-8"
	acceptWorkAbility   = "application/vnd.health-portal.work.ability.list+json; version=2.0; charset=utf-8"
	acceptCertificate   = "application/vnd.health-portal.health-certificate.details+json;version=1.0;charset=utf-8"
	acceptConsents      = "application/vnd.health-portal.settings.consent.list+json;version=1.0;charset=utf-8"
	acceptEpicrisis     = "application/vnd.health-portal.health-history.details.epicrisis+json;version=1.0;charset=utf-8"
	acceptExamination   = "application/vnd.health-portal.health-history.details.examination-report+json; version=1.0;charset=utf-8"
	acceptAmbulance     = "application/vnd.health-portal.health-history.details.ambulance-card+json;version=1.0;charset=utf-8"
	acceptPractitioner  = "application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8"
)

// ImmunizationHistory is /api/immunizations — the vaccinations actually given.
func (c *Client) ImmunizationHistory(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/immunizations")
}

// WorkIncapacity is /api/work-incapacity — sick-leave certificates.
func (c *Client) WorkIncapacity(ctx context.Context) (json.RawMessage, error) {
	return c.GetAccept(ctx, "/api/work-incapacity", acceptWorkIncap)
}

// WorkAbility is /api/work-ability — capacity assessments since a date.
func (c *Client) WorkAbility(ctx context.Context, from time.Time) (json.RawMessage, error) {
	q := url.Values{"startDate": {from.Format("2006-01-02")}}
	return c.GetAccept(ctx, "/api/work-ability?"+q.Encode(), acceptWorkAbility)
}

// Dental is /api/dental — dental visits.
func (c *Client) Dental(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/dental")
}

// DentalVisits is /api/dental/visit.
func (c *Client) DentalVisits(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/dental/visit")
}

// Certificate is /api/health-certificates/<id> — one certificate in full.
func (c *Client) Certificate(ctx context.Context, id string) (json.RawMessage, error) {
	return c.GetAccept(ctx, "/api/health-certificates/"+url.PathEscape(id), acceptCertificate)
}

// RecordKind selects the media type of a health-history detail record.
type RecordKind string

const (
	// RecordExamination is an imaging/lab report ("uuringud").
	RecordExamination RecordKind = "examination"
	// RecordAmbulance is an ambulance card ("kiirabi").
	RecordAmbulance RecordKind = "ambulance"
	// RecordEpicrisis is an outpatient reception summary ("vastuvõtt").
	RecordEpicrisis RecordKind = "epicrisis"
)

// Record fetches one health-history entry. id is the base64 document id the
// SPA puts in the URL (/tervise-ajalugu/...).
func (c *Client) Record(ctx context.Context, id string, kind RecordKind) (json.RawMessage, error) {
	accept := acceptExamination
	switch kind {
	case RecordAmbulance:
		accept = acceptAmbulance
	case RecordEpicrisis:
		accept = acceptEpicrisis
	case RecordExamination, "":
	default:
		return nil, fmt.Errorf("unknown record kind %q (examination|ambulance|epicrisis)", kind)
	}
	return c.GetAccept(ctx, "/api/health-history/"+id, accept)
}

// HealthHistoryDetail is kept as an alias for readability at call sites.
func (c *Client) HealthHistoryDetail(ctx context.Context, id string, kind RecordKind) (json.RawMessage, error) {
	return c.Record(ctx, id, kind)
}

// --- settings / profile ---

// ContactDetails is /api/settings/contact-details.
func (c *Client) ContactDetails(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/contact-details")
}

// BankAccounts is /api/settings/bank-accounts.
func (c *Client) BankAccounts(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/bank-accounts")
}

// EuropeanHealthInsuranceCard is /api/settings/european-health-insurance-card.
func (c *Client) EuropeanHealthInsuranceCard(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/european-health-insurance-card")
}

// VoluntaryInsurance is /api/settings/voluntary-insurance.
func (c *Client) VoluntaryInsurance(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/voluntary-insurance")
}

// RelatedPersons is /api/settings/related-persons.
func (c *Client) RelatedPersons(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/related-persons")
}

// Consents is /api/settings/consents — donor, research, etc.
func (c *Client) Consents(ctx context.Context) (json.RawMessage, error) {
	return c.GetAccept(ctx, "/api/settings/consents", acceptConsents)
}

// Representatives is /api/auth/representatives.
func (c *Client) Representatives(ctx context.Context) (json.RawMessage, error) {
	q := url.Values{"type": {"TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER"}}
	return c.Get(ctx, "/api/auth/representatives?"+q.Encode())
}

// PractitionerAccessStatus is /api/settings/practitioner-access/status.
func (c *Client) PractitionerAccessStatus(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/practitioner-access/status")
}

// PractitionerDetails is the same endpoint as Practitioner but pinned to the
// media type the portal documents for it.
func (c *Client) PractitionerDetails(ctx context.Context) (json.RawMessage, error) {
	return c.GetAccept(ctx, "/api/settings/practitioner", acceptPractitioner)
}

// FamilyMedicalCenterServices searches the digital registry for clinics.
func (c *Client) FamilyMedicalCenterServices(ctx context.Context, term string) (json.RawMessage, error) {
	q := url.Values{"searchTerm": {term}}
	return c.Get(ctx, "/api/digital-registry/family-medical-center-services?"+q.Encode())
}

// QuickLinks is /api/dashboard/quicklinks — what the dashboard shows as cards.
func (c *Client) QuickLinks(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/dashboard/quicklinks")
}
