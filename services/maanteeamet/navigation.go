package maanteeamet

import (
	"bytes"
	"context"
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"

	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	menuDocumentsText = "Minu dokumendid »"
	menuVehiclesText  = "Minu sõidukid »"
	menuFeesText      = "Minu riigilõivud »"
	viewStateField    = "javax.faces.ViewState"
	sourceField       = "javax.faces.source"
	ajaxField         = "javax.faces.partial.ajax"
	executeField      = "javax.faces.partial.execute"
	xmlHTTPValue      = "XMLHttpRequest"
)

type menuEntry struct {
	text     string
	endpoint string
	path     string
}

var menuEntries = []menuEntry{
	{text: menuDocumentsText, endpoint: "documents", path: "/pages/juht/minudokumendid/dokumendid.jsf"},
	{text: menuVehiclesText, endpoint: "vehicles", path: "/pages/soiduk/minusoidukid/minuSoidukid.jsf"},
	{text: menuFeesText, endpoint: "state_fees", path: "/pages/juht/riigiloivud/riigiloivudeVaatamine.jsf"},
}

var errNavigation = tara.Errf(tara.CodeUpstream, "unexpected navigation redirect")

func menuForEndpoint(endpoint string) menuEntry {
	for _, entry := range menuEntries {
		if entry.endpoint == endpoint {
			return entry
		}
	}
	return menuEntry{}
}

// readThroughMenu verifies the main page against the operation's person, sends
// the exact menu POST, validates the XML redirect and reads the declared page.
func (s *Service) readThroughMenu(ctx context.Context, op *tara.Op, entry menuEntry) ([]byte, error) {
	body, page, err := s.readMain(ctx, op.Client, readTool)
	if err != nil {
		return nil, err
	}
	if !sameActor(page.actor, op.Subject) {
		return nil, errWrongRole
	}
	if err := tara.ReportSelf(op.Client, page.actor, ""); err != nil {
		return nil, err
	}
	form, err := buildNavigationForm(body, entry)
	if err != nil {
		return nil, err
	}
	header := http.Header{
		"Accept":           []string{"text/xml"},
		"Content-Type":     []string{"application/x-www-form-urlencoded"},
		"X-Requested-With": []string{xmlHTTPValue},
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "navigate",
		Header:   header,
		Body:     []byte(form.Encode()),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	if err := toolStatusError(resp.Status); err != nil {
		return nil, err
	}
	if err := validateNavigationReply(resp.Body, s.origin, entry.path); err != nil {
		return nil, err
	}
	target, err := op.Client.Do(ctx, tara.Request{
		Endpoint: entry.endpoint,
		Header:   http.Header{"Accept": []string{acceptHTML}},
	})
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, errNoResponse
	}
	if err := toolStatusError(target.Status); err != nil {
		return nil, err
	}
	content, err := parseContentPage(target.Body)
	if err != nil {
		return nil, err
	}
	if content.kind == pageLoggedOut {
		return nil, tara.ErrExpired
	}
	if !sameActor(content.actor, op.Subject) {
		return nil, errWrongRole
	}
	return target.Body, nil
}

func toolStatusError(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return tara.ErrMaybeExpired
	case http.StatusNotFound:
		return tara.Errf(tara.CodeResourceDenied, "not found")
	case http.StatusTooManyRequests:
		return tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

// validateNavigationBody is the core's body check for the navigation POST.
func validateNavigationBody(body []byte) error {
	values, err := url.ParseQuery(string(body))
	if err != nil || len(values) == 0 {
		return errUnreadableAnswer
	}
	for name, vals := range values {
		if name == "" || len(vals) != 1 {
			return errUnreadableAnswer
		}
	}
	source := values.Get(sourceField)
	if !validFieldName(source) || source == viewStateField || source == sourceField ||
		source == ajaxField || source == executeField {
		return errUnreadableAnswer
	}
	if values.Get(ajaxField) != "true" || values.Get(executeField) != "@all" ||
		values.Get(source) != source || values.Get(viewStateField) == "" {
		return errUnreadableAnswer
	}
	return nil
}

// buildNavigationForm finds exactly one menu entry by its exact text and
// builds the JSF form POST from that link's form and onClick source id.
func buildNavigationForm(body []byte, entry menuEntry) (url.Values, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, errUnreadableAnswer
	}
	var links []*html.Node
	for _, n := range findElements(root, func(n *html.Node) bool {
		return isTag(n, "a") && normalizeText(textOf(n)) == entry.text
	}) {
		links = append(links, n)
	}
	if len(links) != 1 {
		return nil, errUnreadableAnswer
	}
	link := links[0]
	source, ok := primeFacesSource(attrValue(link, "onclick"))
	if !ok || attrValue(link, "id") != source {
		return nil, errUnreadableAnswer
	}
	var form *html.Node
	for p := link.Parent; p != nil; p = p.Parent {
		if isTag(p, "form") {
			form = p
			break
		}
	}
	if form == nil {
		return nil, errUnreadableAnswer
	}
	hidden := make(map[string]string)
	for _, input := range findElements(form, func(n *html.Node) bool {
		return isTag(n, "input") && strings.EqualFold(strings.TrimSpace(attrValue(n, "type")), "hidden")
	}) {
		name := attrValue(input, "name")
		if !validFieldName(name) || name == source || name == sourceField || name == ajaxField ||
			name == executeField {
			return nil, errUnreadableAnswer
		}
		if _, dup := hidden[name]; dup {
			return nil, errUnreadableAnswer
		}
		hidden[name] = attrValue(input, "value")
	}
	if hidden[viewStateField] == "" {
		return nil, errUnreadableAnswer
	}
	values := url.Values{}
	for name, value := range hidden {
		values.Set(name, value)
	}
	values.Set(source, source)
	values.Set(sourceField, source)
	values.Set(ajaxField, "true")
	values.Set(executeField, "@all")
	return values, nil
}

func primeFacesSource(onclick string) (string, bool) {
	call := strings.Index(onclick, "PrimeFaces.ab(")
	if call < 0 || strings.Contains(onclick[call+1:], "PrimeFaces.ab") {
		return "", false
	}
	brace := strings.Index(onclick[call:], "{")
	if brace < 0 {
		return "", false
	}
	obj, ok := balancedJS(onclick, call+brace, '{', '}')
	if !ok {
		return "", false
	}
	fields, ok := parseJSObject(obj)
	if !ok {
		return "", false
	}
	values, ok := jsStringFieldValues(fields, "s")
	if !ok || len(values) != 1 {
		return "", false
	}
	source := values[0]
	if !validFieldName(source) || source == viewStateField || source == sourceField ||
		source == ajaxField || source == executeField {
		return "", false
	}
	return source, true
}

func validFieldName(name string) bool {
	if name == "" || len(name) > 512 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x21 || name[i] >= 0x7f {
			return false
		}
	}
	return true
}

type partialResponse struct {
	XMLName   xml.Name `xml:"partial-response"`
	Redirects []struct {
		URL string `xml:"url,attr"`
	} `xml:"redirect"`
}

func validateNavigationReply(body []byte, origin, expectedPath string) error {
	var doc partialResponse
	if err := xml.Unmarshal(body, &doc); err != nil {
		return errUnreadableAnswer
	}
	if len(doc.Redirects) != 1 {
		return errUnreadableAnswer
	}
	raw := doc.Redirects[0].URL
	switch raw {
	case expectedPath, origin + expectedPath,
		expectedPath + "?lang=et", origin + expectedPath + "?lang=et":
		return nil
	}
	return errNavigation
}
