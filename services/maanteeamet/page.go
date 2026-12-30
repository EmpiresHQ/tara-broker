package maanteeamet

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// pageKind is what one main page says about the session.
type pageKind uint8

const (
	pageLoggedOut pageKind = iota + 1
	pageLoggedIn
)

// parsedPage is the strict result of one logged-in page: only the person's
// own code and name leave the parser. Company names in the role list and
// contact data are never read into a result.
type parsedPage struct {
	kind  pageKind
	actor tara.Actor
}

// parsePage reads the main HTML page strictly. A logged-in page must carry
// the Väljun button, the greeting "Tere, <name>!", the selected person's name
// and 11-digit code, and an active role name equal to that person's name
// ignoring letter case. A company or other active role is refused. A page
// without a recognizable logged-in or logged-out marker is not understood. A
// logged-out page carries SISENEN and no Väljun.
func parsePage(body []byte) (parsedPage, error) {
	return parseIdentityPage(body, true)
}

// parseContentPage reads a logged-in content page. Content pages carry the
// same role and identity places as the main page, without the greeting.
func parseContentPage(body []byte) (parsedPage, error) {
	return parseIdentityPage(body, false)
}

func parseIdentityPage(body []byte, requireGreeting bool) (parsedPage, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return parsedPage{}, errUnreadableAnswer
	}
	loggedIn := hasLabel(root, "Väljun")
	loggedOut := hasLabel(root, "SISENEN")
	switch {
	case loggedIn && !loggedOut:
	case loggedOut && !loggedIn:
		return parsedPage{kind: pageLoggedOut}, nil
	default:
		return parsedPage{}, errUnreadableAnswer
	}

	name, code, active, err := personIdentity(root)
	if err != nil {
		return parsedPage{}, err
	}
	if !strings.EqualFold(active, name) {
		return parsedPage{}, errWrongRole
	}
	if requireGreeting && !hasGreeting(root, name) {
		return parsedPage{}, errUnreadableAnswer
	}
	return parsedPage{
		kind: pageLoggedIn,
		actor: tara.Actor{
			ID:       code,
			Name:     name,
			Kind:     "person",
			Relation: "SELF",
		},
	}, nil
}

// personIdentity reads the active role from form#header and the person from
// form#rollivalik, or from the contact dialog when the role form is absent.
func personIdentity(root *html.Node) (name, code, active string, err error) {
	forms := findElements(root, func(n *html.Node) bool {
		return isTag(n, "form") && attrValue(n, "id") == "header"
	})
	var activeNames []string
	for _, form := range forms {
		roles := findElements(form, func(n *html.Node) bool {
			return isTag(n, "p") && hasClass(n, "role")
		})
		for _, role := range roles {
			for child := role.FirstChild; child != nil; child = child.NextSibling {
				if isTag(child, "span") && hasClass(child, "name") {
					activeNames = append(activeNames, normalizeText(textOf(child)))
				}
			}
		}
	}
	if len(activeNames) != 1 || activeNames[0] == "" {
		return "", "", "", errUnreadableAnswer
	}
	active = activeNames[0]

	roleForms := findElements(root, func(n *html.Node) bool {
		return isTag(n, "form") && attrValue(n, "id") == "rollivalik"
	})
	// Transpordiamet omits the role-selection form when the person has no
	// legal-entity representation right, so there is no role to choose.
	// In that case, identify the logged-in person from the contact dialog.
	// When the form is present, retain the selected-person validation below.
	if len(roleForms) == 0 {
		name, code, err := contactIdentity(root)
		return name, code, active, err
	}
	var selected []*html.Node
	for _, form := range roleForms {
		selected = append(selected, findElements(form, func(n *html.Node) bool {
			return isTag(n, "div") && hasClass(n, "select-role") && hasClass(n, "icon-success")
		})...)
	}
	if len(selected) != 1 {
		return "", "", "", errUnreadableAnswer
	}
	card := selected[0]

	var headings []*html.Node
	for child := card.FirstChild; child != nil; child = child.NextSibling {
		if isTag(child, "h2") {
			headings = append(headings, child)
		}
	}
	if len(headings) != 1 {
		return "", "", "", errUnreadableAnswer
	}
	var links []*html.Node
	for child := headings[0].FirstChild; child != nil; child = child.NextSibling {
		if isTag(child, "a") {
			links = append(links, child)
		}
	}
	if len(links) != 1 {
		return "", "", "", errUnreadableAnswer
	}
	name = normalizeText(textOf(links[0]))
	if name == "" {
		return "", "", "", errUnreadableAnswer
	}

	var codes []*html.Node
	for child := card.FirstChild; child != nil; child = child.NextSibling {
		if isTag(child, "p") {
			codes = append(codes, child)
		}
	}
	if len(codes) != 1 {
		return "", "", "", errUnreadableAnswer
	}
	code = normalizeText(textOf(codes[0]))
	if !validPersonalCode(code) {
		return "", "", "", errUnreadableAnswer
	}
	return name, code, active, nil
}

func contactIdentity(root *html.Node) (string, string, error) {
	dialogs := findElements(root, func(n *html.Node) bool { return attrValue(n, "id") == "kontaktDialog" })
	if len(dialogs) != 1 {
		return "", "", errUnreadableAnswer
	}
	headings := findElements(dialogs[0], func(n *html.Node) bool {
		return isTag(n, "h2") && n.Parent != nil && isTag(n.Parent, "form")
	})
	if len(headings) != 1 {
		return "", "", errUnreadableAnswer
	}
	heading := normalizeText(textOf(headings[0]))
	separator := strings.LastIndexAny(heading, " ,")
	if separator < 0 {
		return "", "", errUnreadableAnswer
	}
	name := strings.TrimSpace(strings.TrimSuffix(heading[:separator], ","))
	code := heading[separator+1:]
	if strings.HasPrefix(code, "(") && strings.HasSuffix(code, ")") {
		code = code[1 : len(code)-1]
	}
	if name == "" || !validPersonalCode(code) {
		return "", "", errUnreadableAnswer
	}
	return name, code, nil
}

// validPersonalCode requires exactly eleven ASCII digits, without an EE prefix.
func validPersonalCode(code string) bool {
	if len(code) != 11 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// hasGreeting reports whether a heading renders "Tere, <name>!" for name.
func hasGreeting(root *html.Node, name string) bool {
	want := normalizeText("Tere, " + name + "!")
	headings := findElements(root, func(n *html.Node) bool {
		switch n.Data {
		case "h1", "h2", "h3", "h4", "h5", "h6":
			return true
		}
		return false
	})
	for _, h := range headings {
		if strings.EqualFold(normalizeText(textOf(h)), want) {
			return true
		}
	}
	return false
}

// hasLabel reports whether a visible actionable control renders label as its
// text or submit-button value. Hidden inputs, hidden ancestors and unrelated
// text do not count as controls.
func hasLabel(root *html.Node, label string) bool {
	found := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found || n == nil {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "template":
				return
			}
			if hiddenNode(n) {
				return
			}
			if actionableControl(n) {
				if isTag(n, "input") {
					if normalizeText(attrValue(n, "value")) == label {
						found = true
						return
					}
				} else if normalizeText(textOf(n)) == label {
					found = true
					return
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
			if found {
				return
			}
		}
	}
	walk(root)
	return found
}

// actionableControl recognises visible button, link and button-role controls,
// including submit inputs. Text inputs and arbitrary elements never carry a
// login or logout label.
func actionableControl(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	switch n.Data {
	case "button":
		return true
	case "input":
		switch strings.ToLower(strings.TrimSpace(attrValue(n, "type"))) {
		case "submit", "button", "reset", "image":
			return true
		}
		return false
	case "a":
		return hasAttr(n, "href")
	}
	for _, token := range strings.Fields(strings.ToLower(attrValue(n, "role"))) {
		if token == "button" || token == "link" {
			return true
		}
	}
	return false
}

// hiddenNode reports whether n or an ancestor is hidden from view. It also
// excludes hidden input elements, which never act as visible controls.
func hiddenNode(n *html.Node) bool {
	for cur := n; cur != nil; cur = cur.Parent {
		if cur.Type != html.ElementNode {
			continue
		}
		if hasAttr(cur, "hidden") || strings.EqualFold(strings.TrimSpace(attrValue(cur, "aria-hidden")), "true") {
			return true
		}
		if isTag(cur, "input") && strings.EqualFold(strings.TrimSpace(attrValue(cur, "type")), "hidden") {
			return true
		}
		if styleHides(attrValue(cur, "style")) {
			return true
		}
		for _, token := range strings.Fields(strings.ToLower(attrValue(cur, "class"))) {
			if token == "hidden" || token == "d-none" || token == "invisible" {
				return true
			}
		}
	}
	return false
}

func styleHides(style string) bool {
	s := strings.ToLower(style)
	s = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "").Replace(s)
	return strings.Contains(s, "display:none") || strings.Contains(s, "visibility:hidden")
}

func hasAttr(n *html.Node, key string) bool {
	if n == nil {
		return false
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

// textOf collects the text below n, skipping script and style content and
// never collecting comment nodes.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil {
			return
		}
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			return
		}
		if node.Type == html.ElementNode {
			switch node.Data {
			case "script", "style", "noscript", "template":
				return
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return b.String()
}

// normalizeText collapses whitespace runs to single spaces and trims ends.
func normalizeText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func attrValue(n *html.Node, key string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func isTag(n *html.Node, tag string) bool {
	return n != nil && n.Type == html.ElementNode && n.Data == tag
}

func hasClass(n *html.Node, class string) bool {
	for _, token := range strings.Fields(attrValue(n, "class")) {
		if token == class {
			return true
		}
	}
	return false
}

// findElements returns every element below root (including root) that matches.
func findElements(root *html.Node, match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n == nil {
			return
		}
		if n.Type == html.ElementNode && match(n) {
			out = append(out, n)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	return out
}
