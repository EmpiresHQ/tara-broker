package health

import (
	"context"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

var _ tara.CareSource = (*Service)(nil)

// decodePractitioner turns one validated practitioner answer into the family
// doctor observation the core stores. It is the single parser for the
// overview and profile observation callbacks and for ReadCare. A missing
// optional platform is unknown; an absent, wrong-typed or incomplete GP code
// or practice registration, a wrong-typed or malformed platform URL, or a
// missing optional field of the wrong type is refused. Contacts and every
// other field are ignored.
func decodePractitioner(value any) (tara.CareData, bool) {
	object, ok := value.(map[string]any)
	if !ok || object == nil {
		return tara.CareData{}, false
	}
	gpCode, ok := optionalCareString(object, "practitionerCode")
	if !ok {
		return tara.CareData{}, false
	}
	gpCode = strings.TrimSpace(gpCode)
	if gpCode == "" {
		return tara.CareData{}, false
	}
	gpName, ok := optionalCareString(object, "practitionerName")
	if !ok {
		return tara.CareData{}, false
	}
	gpList, ok := optionalCareString(object, "practitionerListName")
	if !ok {
		return tara.CareData{}, false
	}
	practiceName, ok := optionalCareString(object, "organizationName")
	if !ok {
		return tara.CareData{}, false
	}
	practiceReg, ok := optionalCareString(object, "organizationRegCode")
	if !ok || !validPracticeReg(practiceReg) {
		return tara.CareData{}, false
	}

	data := tara.CareData{
		GPCode:       gpCode,
		GPName:       strings.TrimSpace(gpName),
		GPList:       strings.TrimSpace(gpList),
		PracticeReg:  practiceReg,
		PracticeName: strings.TrimSpace(practiceName),
	}

	rawPlatform, present := object["platform"]
	if !present || rawPlatform == nil {
		return data, true
	}
	platform, ok := rawPlatform.(map[string]any)
	if !ok || platform == nil {
		return tara.CareData{}, false
	}
	code, ok := optionalCareString(platform, "code")
	if !ok {
		return tara.CareData{}, false
	}
	name, ok := optionalCareString(platform, "name")
	if !ok {
		return tara.CareData{}, false
	}
	rawURL, ok := optionalCareString(platform, "url")
	if !ok {
		return tara.CareData{}, false
	}
	host := ""
	if rawURL != "" {
		normalized, ok := tara.PlatformHost(rawURL)
		if !ok {
			return tara.CareData{}, false
		}
		host = normalized
	}
	data.PlatformCode = strings.TrimSpace(code)
	data.PlatformName = strings.TrimSpace(name)
	data.PlatformHost = host
	return data, true
}

// optionalCareString reads an optional string field. A missing key and a null
// value both mean the empty string; any other JSON type is refused.
func optionalCareString(object map[string]any, key string) (string, bool) {
	value, present := object[key]
	if !present || value == nil {
		return "", true
	}
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	return text, true
}

// validPracticeReg reports whether reg is exactly eight ASCII digits, leading
// zeroes preserved.
func validPracticeReg(reg string) bool {
	if len(reg) != 8 {
		return false
	}
	for i := 0; i < len(reg); i++ {
		if reg[i] < '0' || reg[i] > '9' {
			return false
		}
	}
	return true
}

// observePractitioner reports the observation of one validated practitioner
// answer through the scoped client. A malformed or incomplete answer reports
// nothing, and a report failure never changes the tool result: the core
// latches a storage failure itself.
func observePractitioner(op *tara.Op, value any) {
	if op == nil {
		return
	}
	data, ok := decodePractitioner(value)
	if !ok {
		return
	}
	_ = tara.ReportCare(op.Client, data)
}

// errAmbiguousAnswer refuses an answer that repeats a JSON object key: the
// portal's intended value cannot be known, so it is no evidence for history.
func errAmbiguousAnswer() error {
	return tara.Errf(tara.CodeUpstream, "ambiguous answer")
}

// ReadCare reads the practitioner of the verified subject through the same
// codec the overview and profile tools use. It performs exactly one GET of
// the practitioner endpoint and refuses a malformed, incomplete or ambiguous
// answer.
func (s *Service) ReadCare(ctx context.Context, op *tara.Op) (tara.CareData, error) {
	if err := service.CheckOp(op); err != nil {
		return tara.CareData{}, err
	}
	value, present, ambiguous, err := fetchResultRaw(ctx, op, "practitioner", nil)
	if err != nil {
		// The background worker classifies this sentinel through its guarded
		// refusal decision and reports a confirmed denial before closing the
		// operation client.
		return tara.CareData{}, err
	}
	if ambiguous {
		return tara.CareData{}, errAmbiguousAnswer()
	}
	if !present || !shapeObject.accepts(value) {
		return tara.CareData{}, errUnreadableAnswer()
	}
	data, ok := decodePractitioner(value)
	if !ok {
		return tara.CareData{}, errUnreadableAnswer()
	}
	return data, nil
}
