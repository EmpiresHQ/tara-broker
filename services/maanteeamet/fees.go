package maanteeamet

import (
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

type stateFee struct {
	Date          string `json:"date"`
	PaymentNumber string `json:"payment_number"`
	Amount        string `json:"amount"`
	Remaining     string `json:"remaining"`
}

type stateFeesResult struct {
	Balance  string     `json:"balance"`
	Fees     []stateFee `json:"fees"`
	Complete bool       `json:"complete"`
}

const balanceLabelSuffix = " ettemaksu jääk on"

func parseStateFees(body []byte) (stateFeesResult, error) {
	root, err := parseHTML(body)
	if err != nil {
		return stateFeesResult{}, err
	}
	containers := findElements(root, func(n *html.Node) bool {
		return isTag(n, "div") && hasClass(n, "titleTooltipsContainer")
	})
	if len(containers) != 1 {
		return stateFeesResult{}, errUnreadableAnswer
	}
	spans := findElements(containers[0], func(n *html.Node) bool {
		return isTag(n, "span") && hasClass(n, "nowrap")
	})
	if len(spans) != 1 {
		return stateFeesResult{}, errUnreadableAnswer
	}
	label := normalizeText(textOf(spans[0]))
	if !strings.HasSuffix(label, balanceLabelSuffix) || len(label) <= len(balanceLabelSuffix) {
		return stateFeesResult{}, errUnreadableAnswer
	}
	balance := balanceAfter(containers[0], spans[0])
	if !validAmountText(balance) {
		return stateFeesResult{}, errUnreadableAnswer
	}

	tables := findElements(root, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.HasSuffix(attrValue(n, "id"), ":riigiloivuEttemaksud")
	})
	if len(tables) != 1 {
		return stateFeesResult{}, errUnreadableAnswer
	}
	headers := findElements(tables[0], func(n *html.Node) bool { return isTag(n, "th") })
	wantHeaders := []string{"", "Kuupäev", "Makse number", "Summa", "Makse jääk", ""}
	if len(headers) != len(wantHeaders) {
		return stateFeesResult{}, errUnreadableAnswer
	}
	for i, th := range headers {
		if normalizeText(textOf(th)) != wantHeaders[i] {
			return stateFeesResult{}, errUnreadableAnswer
		}
	}
	fees := make([]stateFee, 0)
	for _, tr := range findElements(tables[0], func(n *html.Node) bool {
		return isTag(n, "tr") && hasAttr(n, "data-ri")
	}) {
		cells := directCells(tr)
		if len(cells) != 6 {
			return stateFeesResult{}, errUnreadableAnswer
		}
		fees = append(fees, stateFee{
			Date:          normalizeText(textOf(cells[1])),
			PaymentNumber: normalizeText(textOf(cells[2])),
			Amount:        normalizeText(textOf(cells[3])),
			Remaining:     normalizeText(textOf(cells[4])),
		})
	}
	var scripts []string
	for _, script := range findElements(root, func(n *html.Node) bool { return isTag(n, "script") }) {
		scripts = append(scripts, scriptText(script))
	}
	rows, rowCount, complete := parseFeePagination(scripts, len(fees))
	_ = rows
	_ = rowCount
	return stateFeesResult{Balance: balance, Fees: fees, Complete: complete}, nil
}

func balanceAfter(container, span *html.Node) string {
	var b strings.Builder
	for sib := span.NextSibling; sib != nil; sib = sib.NextSibling {
		if sib.Type == html.TextNode {
			b.WriteString(sib.Data)
			b.WriteByte(' ')
			continue
		}
		if sib.Type != html.ElementNode {
			continue
		}
		switch sib.Data {
		case "script", "style", "div", "table", "ul", "ol":
			return normalizeText(b.String())
		default:
			b.WriteString(textOf(sib))
			b.WriteByte(' ')
		}
	}
	return normalizeText(b.String())
}

func validAmountText(s string) bool {
	if !strings.HasSuffix(s, " €") {
		return false
	}
	body := strings.TrimSuffix(s, " €")
	if body == "" {
		return false
	}
	if body[0] == '-' {
		body = body[1:]
		if body == "" {
			return false
		}
	}
	comma := strings.IndexByte(body, ',')
	if comma < 0 || strings.IndexByte(body[comma+1:], ',') >= 0 {
		return false
	}
	whole, frac := body[:comma], body[comma+1:]
	if whole == "" || len(frac) != 2 || !allDigits(frac) {
		return false
	}
	groups := strings.Split(whole, " ")
	for i, group := range groups {
		if group == "" || !allDigits(group) {
			return false
		}
		if len(groups) > 1 {
			if i == 0 && len(group) > 3 {
				return false
			}
			if i > 0 && len(group) != 3 {
				return false
			}
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func scriptText(n *html.Node) string {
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
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

type dataTableWidget struct {
	name    string
	options string
}

func parseDataTableWidgets(script string) []dataTableWidget {
	const prefix = `PrimeFaces.cw("DataTable"`
	var out []dataTableWidget
	pos := 0
	for {
		rel := strings.Index(script[pos:], prefix)
		if rel < 0 {
			break
		}
		start := pos + rel
		pos = start + len(prefix)
		i := skipJSWhitespace(script, pos)
		if i >= len(script) || script[i] != ',' {
			continue
		}
		i = skipJSWhitespace(script, i+1)
		if i >= len(script) || (script[i] != '"' && script[i] != '\'') {
			continue
		}
		name, next, ok := parseJSQuoted(script, i)
		if !ok {
			continue
		}
		i = skipJSWhitespace(script, next)
		if i >= len(script) || script[i] != ',' {
			out = append(out, dataTableWidget{name: name})
			continue
		}
		i = skipJSWhitespace(script, i+1)
		if i >= len(script) || script[i] != '{' {
			out = append(out, dataTableWidget{name: name})
			continue
		}
		options, ok := balancedJS(script, i, '{', '}')
		if !ok {
			out = append(out, dataTableWidget{name: name})
			continue
		}
		pos = i + len(options)
		out = append(out, dataTableWidget{name: name, options: options})
	}
	return out
}

func parseFeePagination(scripts []string, shown int) (int, int, bool) {
	const widgetSuffix = "_riigiloivuEttemaksud"
	var matching []dataTableWidget
	for _, script := range scripts {
		for _, widget := range parseDataTableWidgets(script) {
			if strings.HasSuffix(widget.name, widgetSuffix) {
				matching = append(matching, widget)
			}
		}
	}
	if len(matching) != 1 || matching[0].options == "" {
		return 0, 0, false
	}
	fields, ok := parseJSObject(matching[0].options)
	if !ok {
		return 0, 0, false
	}
	paginator, ok := jsUniqueField(fields, "paginator")
	if !ok || paginator.isString || paginator.value == "" || paginator.value[0] != '{' {
		return 0, 0, false
	}
	paginatorFields, ok := parseJSObject(paginator.value)
	if !ok {
		return 0, 0, false
	}
	rows, okRows := uniqueIntJSField(paginatorFields, "rows")
	rowCount, okCount := uniqueIntJSField(paginatorFields, "rowCount")
	if !okRows || !okCount {
		return 0, 0, false
	}
	return rows, rowCount, rowCount <= rows && rowCount == shown
}

func uniqueIntJSField(fields []jsField, key string) (int, bool) {
	field, ok := jsUniqueField(fields, key)
	if !ok || field.isString || !allDigits(field.value) {
		return 0, false
	}
	n, err := strconv.Atoi(field.value)
	if err != nil {
		return 0, false
	}
	return n, true
}
