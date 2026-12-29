package rahvastikuregister

import (
	"encoding/json"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
)

// maskedAccount replaces an account number or an account-like field value.
const maskedAccount = "[masked]"

// maxCleanDepth bounds the recursive pass-through cleaner. A deeper value is
// refused instead of risking a half-cleaned answer.
const maxCleanDepth = 32

// cleanPassThrough decodes one unmeasured element and cleans it recursively.
// The boolean reports whether anything is left to keep.
func cleanPassThrough(raw json.RawMessage, unreadable error) (any, bool, error) {
	var value any
	if err := service.DecodeOne(raw, &value); err != nil {
		return nil, false, unreadable
	}
	return cleanValue(value, 0, unreadable)
}

// cleanValue removes account numbers, file contents and links from one JSON
// value. Maps keep all safe fields, arrays keep all safe elements and a string
// that is itself unsafe is dropped.
func cleanValue(value any, depth int, unreadable error) (any, bool, error) {
	if depth > maxCleanDepth {
		return nil, false, unreadable
	}
	switch v := value.(type) {
	case nil:
		return nil, true, nil
	case bool:
		return v, true, nil
	case json.Number:
		return v, true, nil
	case float64:
		return v, true, nil
	case string:
		return cleanString(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, member := range v {
			if unsafeObjectKey(key) {
				continue
			}
			if accountFieldName(key) {
				if member != nil {
					out[key] = maskedAccount
				}
				continue
			}
			if fileFieldName(key) || linkFieldName(key) {
				continue
			}
			cleaned, keep, err := cleanValue(member, depth+1, unreadable)
			if err != nil {
				return nil, false, err
			}
			if keep {
				out[key] = cleaned
			}
		}
		return out, true, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, member := range v {
			cleaned, keep, err := cleanValue(member, depth+1, unreadable)
			if err != nil {
				return nil, false, err
			}
			if keep {
				out = append(out, cleaned)
			}
		}
		return out, true, nil
	default:
		return nil, false, unreadable
	}
}

// cleanString drops file contents and links and masks an IBAN-like account
// number. Safe text is returned unchanged.
func cleanString(s string) (string, bool, error) {
	if hasDataURI(s) || looksLongBase64(s) {
		return "", false, nil
	}
	if strings.Contains(strings.ToLower(s), "http") {
		return "", false, nil
	}
	if hasIBAN(s) {
		return maskedAccount, true, nil
	}
	return s, true, nil
}

// hasDataURI reports whether s contains a data: URI at a word boundary. The
// web prefix of ordinary words such as metadata: is not a data URI.
func hasDataURI(s string) bool {
	lower := strings.ToLower(s)
	for offset := 0; offset < len(lower); {
		i := strings.Index(lower[offset:], "data:")
		if i < 0 {
			return false
		}
		i += offset
		if i == 0 || !isWordByte(lower[i-1]) {
			return true
		}
		offset = i + len("data:")
	}
	return false
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// looksLongBase64 reports whether s is a long run of base64 characters or a
// wrapped encoding made of base64 chunks. Ordinary prose has short
// whitespace-separated words, so a capitalized warning is not mistaken for a
// file. Short wrapped chunks need line breaks and base64-shaped lengths, so
// ordinary words that together pass 32 characters survive. This is a shape
// check: planted or unpadded bodies are dropped, not decoded.
func looksLongBase64(s string) bool {
	total, maxRun, minRun, runs := 0, 0, 0, 0
	run := 0
	lineBreak := false
	chunks := make([]int, 0, 4)
	flush := func() {
		if run == 0 {
			return
		}
		total += run
		if run > maxRun {
			maxRun = run
		}
		if minRun == 0 || run < minRun {
			minRun = run
		}
		runs++
		chunks = append(chunks, run)
		run = 0
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			if c == '\n' || c == '\r' {
				lineBreak = true
			}
			flush()
			continue
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '+' || c == '/' || c == '=' || c == '-' || c == '_' {
			run++
			continue
		}
		return false
	}
	flush()
	if total < 32 {
		return false
	}
	if maxRun >= 32 {
		return true
	}
	if !lineBreak || runs < 2 {
		return false
	}
	for i, n := range chunks {
		if i == len(chunks)-1 {
			if n < 2 || n%4 == 1 {
				return false
			}
			continue
		}
		if n < 8 || n%4 != 0 {
			return false
		}
	}
	return true
}

// unsafeObjectKey reports whether an unknown object key itself is an account
// number, a link, a data URI or a long base64 chunk that must not be echoed.
func unsafeObjectKey(key string) bool {
	if key == "" {
		return false
	}
	return hasIBAN(key) || hasDataURI(key) || looksLongBase64(key) ||
		strings.Contains(strings.ToLower(key), "http")
}

// hasIBAN reports whether s contains an IBAN-like token: two letters, two
// digits and enough further digits to be an account number rather than an
// ordinary word.
func hasIBAN(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if i > 0 && isAlphaNum(s[i-1]) {
			continue
		}
		if !isLetter(s[i]) || !isLetter(s[i+1]) || !isDigit(s[i+2]) || !isDigit(s[i+3]) {
			continue
		}
		j := i
		compact, digits := 0, 0
		for j < len(s) && compact < 64 {
			c := s[j]
			if isAlphaNum(c) {
				compact++
				if isDigit(c) {
					digits++
				}
				j++
				if compact >= 15 && digits >= 6 {
					return true
				}
				continue
			}
			if c == ' ' && j+1 < len(s) && isAlphaNum(s[j+1]) {
				j++
				continue
			}
			break
		}
	}
	return false
}

func isLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isAlphaNum(c byte) bool {
	return isLetter(c) || isDigit(c)
}

// fieldTokens splits a field name into lower-case words on underscores,
// punctuation and camel-case boundaries.
func fieldTokens(name string) []string {
	var tokens []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			tokens = append(tokens, strings.ToLower(word.String()))
			word.Reset()
		}
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if isLetter(c) || isDigit(c) {
			if c >= 'A' && c <= 'Z' && word.Len() > 0 {
				prev := name[i-1]
				nextLower := i+1 < len(name) && name[i+1] >= 'a' && name[i+1] <= 'z'
				pluralTail := nextLower && i+2 == len(name) && name[i+1] == 's'
				if prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9' || nextLower && !pluralTail {
					flush()
				}
			}
			word.WriteByte(c)
			continue
		}
		flush()
	}
	flush()
	return tokens
}

func fieldHasAny(name string, words ...string) bool {
	lowerName := strings.ToLower(name)
	for _, word := range words {
		if lowerName == word {
			return true
		}
	}
	tokens := fieldTokens(name)
	for _, token := range tokens {
		for _, word := range words {
			if token == word {
				return true
			}
		}
	}
	return false
}

func accountFieldName(name string) bool {
	return fieldHasAny(name, "account", "accounts", "iban", "ibans")
}

func fileFieldName(name string) bool {
	return fieldHasAny(name, "content", "contents", "file", "files", "data")
}

func linkFieldName(name string) bool {
	return fieldHasAny(name, "url", "urls", "href", "hrefs", "link", "links")
}
