package maanteeamet

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
)

func parseHTML(body []byte) (*html.Node, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, errUnreadableAnswer
	}
	return root, nil
}

func directCells(tr *html.Node) []*html.Node {
	var out []*html.Node
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if isTag(c, "th") || isTag(c, "td") {
			out = append(out, c)
		}
	}
	return out
}

func hasAncestorTag(n *html.Node, tag string) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if isTag(p, tag) {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func startsWithLabel(text string, labels []string) bool {
	for _, label := range labels {
		if strings.HasPrefix(text, label) {
			return true
		}
	}
	return false
}

func otherLabelIn(text, current string, labels []string) bool {
	for _, label := range labels {
		if label != current && strings.Contains(text, label) {
			return true
		}
	}
	return false
}

func hasLabelledDescendant(n *html.Node, labels []string) bool {
	found := false
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if found || node == nil {
			return
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode {
				if startsWithLabel(normalizeText(textOf(c)), labels) {
					found = true
					return
				}
				walk(c)
				if found {
					return
				}
			}
		}
	}
	walk(n)
	return found
}

// labelledRows reads the measured "Label: value" rows from a container. It
// accepts table rows and simple labelled elements and refuses a duplicate.
func labelledRows(container *html.Node, labels []string) (map[string]string, error) {
	found := make(map[string]string)
	add := func(label, value string) error {
		value = normalizeText(value)
		if value == "" && label != "" {
			return errUnreadableAnswer
		}
		if _, dup := found[label]; dup {
			return errUnreadableAnswer
		}
		found[label] = value
		return nil
	}
	for _, tr := range findElements(container, func(n *html.Node) bool { return isTag(n, "tr") }) {
		cells := directCells(tr)
		if len(cells) < 2 {
			continue
		}
		label := normalizeText(textOf(cells[0]))
		if !containsString(labels, label) {
			continue
		}
		parts := make([]string, 0, len(cells)-1)
		for _, cell := range cells[1:] {
			parts = append(parts, normalizeText(textOf(cell)))
		}
		if err := add(label, strings.Join(parts, " ")); err != nil {
			return nil, err
		}
	}
	for _, n := range findElements(container, func(n *html.Node) bool {
		if n.Type != html.ElementNode || hasAncestorTag(n, "tr") {
			return false
		}
		switch n.Data {
		case "p", "li", "span", "strong", "b", "label", "dt", "dd", "div":
			return true
		}
		return false
	}) {
		if hasLabelledDescendant(n, labels) {
			continue
		}
		text := normalizeText(textOf(n))
		for _, label := range labels {
			if !strings.HasPrefix(text, label) {
				continue
			}
			rest := strings.TrimSpace(strings.TrimPrefix(text, label))
			if rest != "" {
				if otherLabelIn(rest, label, labels) {
					continue
				}
				if err := add(label, rest); err != nil {
					return nil, err
				}
				break
			}
			parent := n.Parent
			if parent == nil {
				break
			}
			parentText := normalizeText(textOf(parent))
			if !strings.HasPrefix(parentText, label) {
				break
			}
			rem := strings.TrimSpace(strings.TrimPrefix(parentText, label))
			if rem != "" && !otherLabelIn(rem, label, labels) {
				if err := add(label, rem); err != nil {
					return nil, err
				}
			}
			break
		}
	}
	return found, nil
}

func validDateDayFirst(s string) bool {
	if len(s) != 10 || s[2] != '.' || s[5] != '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 2 || i == 5 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
