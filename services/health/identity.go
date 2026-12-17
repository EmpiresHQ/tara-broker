package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// representativeRoot is the OID root of person identifiers in the portal. The
// switch body needs it around the personal code.
const representativeRoot = "1.3.6.1.4.1.28284.6.2.2.1"

// representativeTypes is the list the portal is asked for: everyone this
// session may act for.
const representativeTypes = "TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER"

// oid is how the portal names a person: a root and an extension, the extension
// being the personal code.
type oid struct {
	Root      string `json:"root"`
	Extension string `json:"extension"`
}

// Current reads who the session resolves to right now. It is called several
// times per operation, so it stays one cheap request: current-user needs no
// personal code, because it is the answer that names the person.
func (s *Service) Current(ctx context.Context, c tara.Client) (tara.Actor, error) {
	body, err := get(ctx, c, "current-user", nil, nil, "")
	if err != nil {
		return tara.Actor{}, err
	}
	var user struct {
		IDCode              string   `json:"idCode"`
		Name                string   `json:"name"`
		RepresentationTypes []string `json:"representationTypes"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		return tara.Actor{}, tara.Errf(tara.CodeUpstream, "unreadable current user")
	}
	if user.IDCode == "" {
		return tara.Actor{}, tara.Errf(tara.CodeUpstream, "current user has no code")
	}
	// The core records verified subject sightings through its guarded actor
	// path. A plugin must not stage self evidence here: a switch read-back may
	// name a represented patient labelled SELF or with an empty relation, and
	// that must stay a distinct identity rather than a conflicting self report.
	return tara.Actor{
		ID:       user.IDCode,
		Name:     user.Name,
		Kind:     "person",
		Relation: firstOf(user.RepresentationTypes),
	}, nil
}

// Switch asks the portal to resolve the session to id. The portal keeps the
// active person server-side for the whole session, so the outcome of anything
// but a clear answer is ambiguous.
func (s *Service) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	if c == nil {
		// Nothing can be sent and nothing is known about the session: report it
		// the way contracts section 6 requires, ambiguous with the error.
		return tara.SwitchAmbiguous, errNoClient
	}
	if id == "" {
		// The portal answers 400 to a body without an extension, so this would
		// be our own malformed request. Do not send it.
		return tara.SwitchProtocol, nil
	}
	payload := struct {
		ID oid `json:"id"`
	}{ID: oid{Root: representativeRoot, Extension: id}}
	body, err := json.Marshal(payload)
	if err != nil {
		return tara.SwitchAmbiguous, errNoBody
	}

	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "switch",
		Header: http.Header{
			"Accept":       []string{acceptHeaders["switch"]},
			"Content-Type": []string{contentTypeSwitchCurrentUser},
		},
		Body: body,
	})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp == nil {
		return tara.SwitchAmbiguous, errNoResponse
	}
	switch status := resp.Status; {
	case status >= 200 && status < 300:
		return tara.SwitchApplied, nil
	case status == http.StatusNotFound:
		// The portal refuses a person this session may not act for with 404,
		// not with 403.
		return tara.SwitchDenied, nil
	case status == http.StatusBadRequest, status == http.StatusNotAcceptable,
		status == http.StatusUnsupportedMediaType:
		return tara.SwitchProtocol, nil
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		// The core checks for this error before it calls the outcome ambiguous.
		return tara.SwitchAmbiguous, tara.ErrMaybeExpired
	default:
		return tara.SwitchAmbiguous, tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

// ListActors returns the identities the principal may act as, itself first.
func (s *Service) ListActors(ctx context.Context, c tara.Client) ([]tara.Actor, error) {
	principal, err := s.Current(ctx, c)
	if err != nil {
		return nil, err
	}
	q := url.Values{"type": []string{representativeTypes}}
	body, err := get(ctx, c, "representatives", nil, q, principal.ID)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Result []struct {
			ID         oid      `json:"id"`
			GivenName  string   `json:"givenName"`
			FamilyName string   `json:"familyName"`
			IDCode     string   `json:"idCode"`
			Types      []string `json:"types"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "unreadable representatives")
	}

	actors := make([]tara.Actor, 0, len(answer.Result)+1)
	// The principal is the identity the session logged in as, whatever the
	// portal's current-user answer says its relation is.
	principal.Relation = "SELF"
	actors = append(actors, principal)
	for _, person := range answer.Result {
		id := person.IDCode
		if id == "" {
			// The fallback extension is a personal code only when the portal
			// names it with the verified person OID root. Foreign roots and
			// empty extensions are not identities we may cache or learn.
			if person.ID.Root != representativeRoot || person.ID.Extension == "" {
				continue
			}
			id = person.ID.Extension
		}
		actors = append(actors, tara.Actor{
			ID:       id,
			Name:     person.GivenName + " " + person.FamilyName,
			Kind:     "person",
			Relation: firstOf(person.Types),
		})
	}
	return actors, nil
}

// firstOf returns the first element of values, or "".
func firstOf(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
