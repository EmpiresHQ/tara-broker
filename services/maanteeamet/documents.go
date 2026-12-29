package maanteeamet

import (
	"strings"

	"golang.org/x/net/html"
)

type licenceCategory struct {
	Category     string `json:"category"`
	DateOrText   string `json:"date_or_text"`
	Text         string `json:"text"`
	Restrictions string `json:"restrictions"`
}

type licenceNote struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

type documentRecord struct {
	Kind       string            `json:"kind"`
	Number     string            `json:"number"`
	Authority  string            `json:"authority"`
	BirthDate  string            `json:"birth_date"`
	ValidFrom  string            `json:"valid_from"`
	ValidUntil string            `json:"valid_until"`
	Category   string            `json:"category"`
	State      string            `json:"state"`
	Categories []licenceCategory `json:"categories"`
	Notes      []licenceNote     `json:"notes"`
}

type documentsResult struct {
	Documents []documentRecord `json:"documents"`
}

var documentLabels = []string{
	"Sünniaeg:",
	"Kehtivuse algus:",
	"Kehtivuse lõpp:",
	"Kategooria:",
}

func parseDocuments(body []byte) (documentsResult, error) {
	root, err := parseHTML(body)
	if err != nil {
		return documentsResult{}, err
	}
	assets := findElements(root, func(n *html.Node) bool {
		return isTag(n, "div") && hasClass(n, "asset")
	})
	if len(assets) == 0 {
		return documentsResult{}, errUnreadableAnswer
	}
	docs := make([]documentRecord, 0, len(assets))
	for _, asset := range assets {
		headings := findElements(asset, func(n *html.Node) bool { return isTag(n, "h2") })
		if len(headings) != 1 {
			return documentsResult{}, errUnreadableAnswer
		}
		kind := normalizeText(textOf(headings[0]))
		if kind == "" {
			return documentsResult{}, errUnreadableAnswer
		}
		details := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "div") && hasClass(n, "asset-details")
		})
		if len(details) != 1 {
			return documentsResult{}, errUnreadableAnswer
		}
		var plain []string
		for c := details[0].FirstChild; c != nil; c = c.NextSibling {
			if !isTag(c, "p") {
				continue
			}
			text := normalizeText(textOf(c))
			if text == "" {
				return documentsResult{}, errUnreadableAnswer
			}
			if !startsWithLabel(text, documentLabels) {
				plain = append(plain, text)
			}
		}
		if len(plain) != 2 {
			return documentsResult{}, errUnreadableAnswer
		}
		rows, err := labelledRows(details[0], documentLabels)
		if err != nil {
			return documentsResult{}, err
		}
		for _, label := range documentLabels {
			if rows[label] == "" {
				return documentsResult{}, errUnreadableAnswer
			}
		}
		birth, from, until := rows["Sünniaeg:"], rows["Kehtivuse algus:"], rows["Kehtivuse lõpp:"]
		if !validDateDayFirst(birth) || !validDateDayFirst(from) || !validDateDayFirst(until) {
			return documentsResult{}, errUnreadableAnswer
		}
		stateNodes := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "ul") && hasClass(n, "asset-info")
		})
		if len(stateNodes) != 1 {
			return documentsResult{}, errUnreadableAnswer
		}
		state := normalizeText(textOf(stateNodes[0]))
		if state == "" {
			return documentsResult{}, errUnreadableAnswer
		}
		// The heading is the document kind; a nested h2 in the asset is not allowed.
		catContainers := findElements(asset, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.HasSuffix(attrValue(n, "id"), ":kategooriad")
		})
		if len(catContainers) != 1 {
			return documentsResult{}, errUnreadableAnswer
		}
		categories, notes, err := parseCategoryRows(catContainers[0])
		if err != nil {
			return documentsResult{}, err
		}
		docs = append(docs, documentRecord{
			Kind:       kind,
			Number:     plain[0],
			Authority:  plain[1],
			BirthDate:  birth,
			ValidFrom:  from,
			ValidUntil: until,
			Category:   rows["Kategooria:"],
			State:      state,
			Categories: categories,
			Notes:      notes,
		})
	}
	return documentsResult{Documents: docs}, nil
}

func parseCategoryRows(container *html.Node) ([]licenceCategory, []licenceNote, error) {
	var tables []*html.Node
	if isTag(container, "table") {
		tables = []*html.Node{container}
	} else {
		tables = findElements(container, func(n *html.Node) bool { return isTag(n, "table") })
	}
	if len(tables) != 1 {
		return nil, nil, errUnreadableAnswer
	}
	table := tables[0]
	var rows []*html.Node
	for _, tr := range findElements(table, func(n *html.Node) bool { return isTag(n, "tr") }) {
		if !hasAncestorTag(tr, "tfoot") {
			rows = append(rows, tr)
		}
	}
	if len(rows) == 0 {
		return nil, nil, errUnreadableAnswer
	}
	feet := findElements(table, func(n *html.Node) bool { return isTag(n, "tfoot") })
	if len(feet) != 1 {
		return nil, nil, errUnreadableAnswer
	}
	footRows := findElements(feet[0], func(n *html.Node) bool { return isTag(n, "tr") })
	if len(footRows) != 2 {
		return nil, nil, errUnreadableAnswer
	}
	notes := make([]licenceNote, 0)
	for _, tr := range footRows {
		cells := directCells(tr)
		if len(cells) != 2 {
			return nil, nil, errUnreadableAnswer
		}
		for _, c := range cells {
			if !isTag(c, "td") && !isTag(c, "th") {
				return nil, nil, errUnreadableAnswer
			}
		}
		label := normalizeText(textOf(cells[0]))
		if !validNoteLabel(label) {
			return nil, nil, errUnreadableAnswer
		}
		text := normalizeText(textOf(cells[1]))
		if text != "" {
			notes = append(notes, licenceNote{Label: label, Text: text})
		}
	}
	out := make([]licenceCategory, 0)
	for _, tr := range rows {
		cells := directCells(tr)
		if len(cells) != 4 {
			return nil, nil, errUnreadableAnswer
		}
		header := hasAncestorTag(tr, "thead")
		cellTag := "td"
		if header {
			cellTag = "th"
		}
		for _, c := range cells {
			if !isTag(c, cellTag) {
				return nil, nil, errUnreadableAnswer
			}
		}
		if header {
			continue
		}
		out = append(out, licenceCategory{
			Category:     normalizeText(textOf(cells[0])),
			DateOrText:   normalizeText(textOf(cells[1])),
			Text:         normalizeText(textOf(cells[2])),
			Restrictions: normalizeText(textOf(cells[3])),
		})
	}
	return out, notes, nil
}

// validNoteLabel accepts a footer field label such as "10.".
func validNoteLabel(label string) bool {
	if !strings.HasSuffix(label, ".") {
		return false
	}
	digits := strings.TrimSuffix(label, ".")
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
