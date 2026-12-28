package ska

import (
	"strings"
	"time"
	"unicode"
)

// filterText replaces link-shaped words in returned free text. Account
// numbers are not masked: text otherwise goes through as the portal wrote it.
func filterText(s string) string {
	return filterLinks(s)
}

func filterLinks(s string) string {
	runes := []rune(s)
	var out strings.Builder
	for i := 0; i < len(runes); {
		if unicode.IsSpace(runes[i]) {
			out.WriteRune(runes[i])
			i++
			continue
		}
		j := i
		for j < len(runes) && !unicode.IsSpace(runes[j]) {
			j++
		}
		if isLinkWord(runes[i:j]) {
			out.WriteString("[link]")
		} else {
			out.WriteString(string(runes[i:j]))
		}
		i = j
	}
	return out.String()
}

func isLinkWord(word []rune) bool {
	for i := 0; i+2 < len(word); i++ {
		if word[i] == ':' && word[i+1] == '/' && word[i+2] == '/' {
			return true
		}
	}
	for _, r := range word {
		if unicode.IsPunct(r) {
			if r == '/' {
				return true
			}
			continue
		}
		break
	}
	seenDelimiter := false
	for _, r := range word {
		if r == '?' || r == '#' || r == '&' || r == ';' {
			seenDelimiter = true
			continue
		}
		if seenDelimiter && r == '=' {
			return true
		}
	}
	return false
}

func validDateShape(s string) bool {
	layouts := []string{
		"2006-01-02",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999999",
		time.RFC3339Nano,
	}
	for _, layout := range layouts {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

func isPlainDecimalString(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' {
		i++
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		fraction := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			fraction++
		}
		if fraction == 0 {
			return false
		}
	}
	return i == len(s)
}
