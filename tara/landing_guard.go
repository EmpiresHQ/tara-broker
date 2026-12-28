package tara

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
)

// maxProtectedValues bounds each tracked landing value. Larger values cannot
// be filtered safely and make the attempt fail closed.
const maxProtectedValues = 1024

// maxProtectedCookieValueBytes is the full cookie jar size limit including the
// cookie name; a CSRF cookie value is bounded by this separately from landing
// values.
const maxProtectedCookieValueBytes = jarCookieBytes

// addProtectedValue records one non-empty landing value for response
// filtering. It reports false when the value is too large to track.
func addProtectedValue(set map[string]struct{}, value string) bool {
	if value == "" {
		return true
	}
	if len(value) > maxProtectedValues || set == nil {
		return false
	}
	set[value] = struct{}{}
	return true
}

// addCookieProtectedValue records one non-empty cookie value for response
// filtering within the full cookie size limit.
func addCookieProtectedValue(set map[string]struct{}, value string) bool {
	if value == "" {
		return true
	}
	if len(value) > maxProtectedCookieValueBytes || set == nil {
		return false
	}
	set[value] = struct{}{}
	return true
}

// addURLProtectedValues records every value of the declared query parameter in
// u. It returns false when any declared value cannot be tracked.
func addURLProtectedValues(u *url.URL, query string, set map[string]struct{}) bool {
	if u == nil || query == "" || set == nil {
		return true
	}
	ok := true
	if values, err := url.ParseQuery(u.RawQuery); err == nil {
		for _, v := range values[query] {
			if !addProtectedValue(set, v) {
				ok = false
			}
		}
	}
	for _, part := range strings.Split(u.RawQuery, "&") {
		if key, value, iset := strings.Cut(part, "="); iset {
			decodedKey, err := url.QueryUnescape(key)
			if err != nil {
				decodedKey = key
			}
			if decodedKey == query {
				decodedValue, derr := url.QueryUnescape(value)
				if derr != nil {
					decodedValue = value
				}
				if !addProtectedValue(set, decodedValue) {
					ok = false
				}
			}
		}
	}
	return ok
}

func protectedValueList(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	return out
}

// decodeLooseJSONEscapes decodes \uXXXX escapes in a raw string without
// requiring it to be valid JSON. It is used only for detection on data that
// cannot be decoded as JSON.
func decodeLooseJSONEscapes(s string) string {
	if !strings.Contains(s, `\u`) && !strings.Contains(s, `\`) {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			out.WriteByte(s[i])
			continue
		}
		if s[i+1] == 'u' && i+6 <= len(s) {
			if n, err := strconv.ParseUint(s[i+2:i+6], 16, 32); err == nil {
				out.WriteRune(rune(n))
				i += 5
				continue
			}
		}
		switch s[i+1] {
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case '\\', '"', '/':
			out.WriteByte(s[i+1])
		default:
			out.WriteByte(s[i])
			continue
		}
		i++
	}
	return out.String()
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// decodePercentLoose decodes every valid %HH escape independently, leaving
// invalid percent sequences untouched. plusAsSpace decodes + as space.
func decodePercentLoose(s string, plusAsSpace bool) string {
	if !strings.Contains(s, "%") && (!plusAsSpace || !strings.Contains(s, "+")) {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, okHi := hexDigit(s[i+1])
			lo, okLo := hexDigit(s[i+2])
			if okHi && okLo {
				out.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		if plusAsSpace && s[i] == '+' {
			out.WriteByte(' ')
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func decodedVariants(s string) []string {
	out := []string{s}
	add := func(v string) {
		if v == s {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	add(decodePercentLoose(s, true))
	add(decodePercentLoose(s, false))
	add(decodeLooseJSONEscapes(s))
	base := decodeLooseJSONEscapes(s)
	add(decodePercentLoose(base, true))
	add(decodePercentLoose(base, false))
	return out
}

func containsProtectedValue(s string, values []string) bool {
	if s == "" || len(values) == 0 {
		return false
	}
	variants := decodedVariants(s)
	for _, v := range values {
		if v == "" {
			continue
		}
		escapedForms := []string{v, url.QueryEscape(v), url.PathEscape(v)}
		for _, candidate := range variants {
			for _, form := range escapedForms {
				if form != "" && strings.Contains(candidate, form) {
					return true
				}
			}
		}
	}
	return false
}

func urlSensitive(u *url.URL, query string, values []string) bool {
	if u == nil {
		return false
	}
	if query != "" {
		if strings.Contains(u.RawQuery, query+"=") {
			return true
		}
		if parsed, err := url.ParseQuery(u.RawQuery); err == nil {
			if _, ok := parsed[query]; ok {
				return true
			}
		}
	}
	return containsProtectedValue(u.String(), values)
}

// stripURLQuery removes the entire query and fragment from a URL, keeping the
// scheme, host and path. It is used in every URL handed to a callback or log
// when that URL carries a protected value or the declared query parameter.
func stripURLQuery(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	out := *u
	out.RawQuery = ""
	out.ForceQuery = false
	out.Fragment = ""
	out.RawFragment = ""
	return &out
}

// addRawProtectedValues learns declared query values from a raw Location even
// when URL parsing fails.
func addRawProtectedValues(raw, query string, set map[string]struct{}) bool {
	if raw == "" || query == "" || set == nil {
		return true
	}
	i := strings.IndexByte(raw, '?')
	if i < 0 {
		return true
	}
	raw = raw[i+1:]
	if j := strings.IndexByte(raw, '#'); j >= 0 {
		raw = raw[:j]
	}
	ok := true
	for _, part := range strings.Split(raw, "&") {
		key, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		decodedKey, err := url.QueryUnescape(key)
		if err != nil {
			decodedKey = key
		}
		if decodedKey != query {
			continue
		}
		decodedValue, err := url.QueryUnescape(value)
		if err != nil {
			decodedValue = value
		}
		if !addProtectedValue(set, decodedValue) {
			ok = false
		}
	}
	return ok
}

// callbackURL returns a URL safe to hand to plugin code: the whole query is
// dropped when the URL carries the declared query parameter or a protected
// value, and any unremovable echo in the remaining URL fails closed with the
// empty string.
func callbackURL(raw, query string, values []string, portalOrigin ...string) string {
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	drop := urlSensitive(u, query, values)
	if !drop && query != "" && len(portalOrigin) > 0 && portalOrigin[0] != "" {
		if origin, _, ok := normalizeOrigin(originOf(u)); ok {
			if expected, _, eok := normalizeOrigin(portalOrigin[0]); eok && origin == expected {
				drop = true
			}
		}
	}
	if drop {
		u = stripURLQuery(u)
	}
	clean := u.String()
	if containsProtectedValue(clean, values) {
		return ""
	}
	return clean
}

// stripQueryFromURL removes the named query parameter and reports whether it
// was removed.
func stripQueryFromURL(u *url.URL, name string) (*url.URL, bool) {
	if u == nil || name == "" {
		return u, false
	}
	out := *u
	if out.RawQuery == "" {
		return &out, false
	}
	parts := strings.Split(out.RawQuery, "&")
	kept := make([]string, 0, len(parts))
	removed := false
	for _, part := range parts {
		key := part
		if i := strings.IndexByte(key, '='); i >= 0 {
			key = key[:i]
		}
		decoded, err := url.QueryUnescape(key)
		if err == nil && decoded == name {
			removed = true
			continue
		}
		kept = append(kept, part)
	}
	if !removed {
		return &out, false
	}
	out.RawQuery = strings.Join(kept, "&")
	return &out, true
}

// stripQueryParameter removes the named query parameter from a raw URL,
// keeping other parameters' encoding and order. An unparsable URL fails
// closed with the empty string.
func stripQueryParameter(raw, name string) string {
	if name == "" || raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	clean, removed := stripQueryFromURL(u, name)
	if !removed {
		return raw
	}
	return clean.String()
}

func isURLTextEnd(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', ')', ']', '}', ',', ';':
		return true
	}
	return false
}

// scrubURLsInText replaces URL tokens that carry the declared query or a
// protected value with the same URL without its query.
func scrubURLsInText(text, query string, values []string) (string, bool) {
	for _, scheme := range []string{"https://", "http://"} {
		pos := 0
		for {
			rel := strings.Index(text[pos:], scheme)
			if rel < 0 {
				break
			}
			start := pos + rel
			end := start
			for end < len(text) && !isURLTextEnd(text[end]) {
				end++
			}
			token := text[start:end]
			u, err := url.Parse(token)
			if err != nil {
				if containsProtectedValue(token, values) || (query != "" && strings.Contains(token, query+"=")) {
					return "", false
				}
				pos = end
				continue
			}
			if !urlSensitive(u, query, values) {
				pos = end
				continue
			}
			clean := stripURLQuery(u).String()
			text = text[:start] + clean + text[end:]
			pos = start + len(clean)
		}
	}
	// Relative URLs: drop the query only for a token whose query holds the
	// declared parameter or a protected value.
	for i := 0; i < len(text); i++ {
		if text[i] != '?' {
			continue
		}
		start := i
		for start > 0 && !isURLTextEnd(text[start-1]) {
			start--
		}
		end := i
		for end < len(text) && !isURLTextEnd(text[end]) {
			end++
		}
		token := text[start:end]
		u, err := url.Parse(token)
		if err != nil || !urlSensitive(u, query, values) {
			continue
		}
		clean := stripURLQuery(u).String()
		text = text[:start] + clean + text[end:]
		i = start + len(clean) - 1
	}
	return text, true
}

// scrubProtectedText removes protected values from a text response. URLs are
// stripped of their whole query; an unremovable echo fails closed.
func scrubProtectedText(text, query string, values []string) (string, bool) {
	if text == "" {
		return text, true
	}
	clean, ok := scrubURLsInText(text, query, values)
	if !ok {
		return "", false
	}
	if containsProtectedValue(clean, values) {
		return "", false
	}
	return clean, true
}

const (
	maxJSONDepth = 64
	maxJSONNodes = 100000
)

var (
	errJSONProtected = errors.New("json carried a protected value")
	errJSONBudget    = errors.New("json exceeded filter budget")
)

type jsonScrubState struct {
	dec     *json.Decoder
	out     strings.Builder
	query   string
	values  []string
	changed bool
	nodes   int
}

func (st *jsonScrubState) bump() bool {
	st.nodes++
	return st.nodes <= maxJSONNodes
}

func (st *jsonScrubState) writeValue(depth int) error {
	if depth > maxJSONDepth {
		return errJSONBudget
	}
	tok, err := st.dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		if !st.bump() {
			return errJSONBudget
		}
		switch v {
		case '{':
			st.out.WriteByte('{')
			first := true
			for st.dec.More() {
				if !first {
					st.out.WriteByte(',')
				}
				first = false
				keyTok, err := st.dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return errors.New("json object key is not a string")
				}
				if !st.bump() {
					return errJSONBudget
				}
				if containsProtectedValue(key, st.values) {
					return errJSONProtected
				}
				encoded, _ := json.Marshal(key)
				st.out.Write(encoded)
				st.out.WriteByte(':')
				if err := st.writeValue(depth + 1); err != nil {
					return err
				}
			}
			closeTok, err := st.dec.Token()
			if err != nil {
				return err
			}
			if closeTok != json.Delim('}') {
				return errors.New("json object was not closed")
			}
			st.out.WriteByte('}')
		case '[':
			st.out.WriteByte('[')
			first := true
			for st.dec.More() {
				if !first {
					st.out.WriteByte(',')
				}
				first = false
				if err := st.writeValue(depth + 1); err != nil {
					return err
				}
			}
			closeTok, err := st.dec.Token()
			if err != nil {
				return err
			}
			if closeTok != json.Delim(']') {
				return errors.New("json array was not closed")
			}
			st.out.WriteByte(']')
		default:
			return errors.New("unexpected json delimiter")
		}
	case string:
		if !st.bump() {
			return errJSONBudget
		}
		clean, ok := scrubProtectedText(v, st.query, st.values)
		if !ok {
			return errJSONProtected
		}
		if clean != v {
			st.changed = true
		}
		encoded, _ := json.Marshal(clean)
		st.out.Write(encoded)
	case json.Number:
		if !st.bump() {
			return errJSONBudget
		}
		if containsProtectedValue(v.String(), st.values) {
			return errJSONProtected
		}
		st.out.WriteString(v.String())
	case bool:
		if !st.bump() {
			return errJSONBudget
		}
		if v {
			st.out.WriteString("true")
		} else {
			st.out.WriteString("false")
		}
	case nil:
		if !st.bump() {
			return errJSONBudget
		}
		st.out.WriteString("null")
	default:
		return errors.New("unexpected json token")
	}
	return nil
}

func bodyHasProtectedRaw(body []byte, query string, values []string) bool {
	text := string(body)
	return containsProtectedValue(text, values) || (query != "" && strings.Contains(text, query+"="))
}

// scrubProtectedJSON decodes JSON first and compares every decoded string,
// key and number against all protected values, preserving duplicate keys when
// a rewrite is needed. Unparsable or over-budget data fails closed when it
// still holds a value, and parsing is skipped when nothing is declared.
func scrubProtectedJSON(body []byte, query string, values []string) ([]byte, bool) {
	if query == "" && len(values) == 0 {
		return body, true
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return body, true
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	st := &jsonScrubState{dec: dec, query: query, values: values}
	err := st.writeValue(0)
	if err == nil {
		if _, terr := dec.Token(); terr != io.EOF {
			err = errors.New("trailing json")
		}
	}
	if err != nil {
		if errors.Is(err, errJSONBudget) || errors.Is(err, errJSONProtected) {
			return nil, false
		}
		if bodyHasProtectedRaw(body, query, values) {
			return nil, false
		}
		return body, true
	}
	if !st.changed {
		return body, true
	}
	return []byte(st.out.String()), true
}

func looksJSON(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

// scrubProtectedBytes filters a response body with every protected value. JSON
// is decoded first; other data is filtered as text.
func scrubProtectedBytes(body []byte, query string, values []string) ([]byte, bool) {
	if len(body) == 0 || (query == "" && len(values) == 0) {
		return body, true
	}
	if looksJSON(body) {
		return scrubProtectedJSON(body, query, values)
	}
	clean, ok := scrubProtectedText(string(body), query, values)
	if !ok {
		return nil, false
	}
	return []byte(clean), true
}

// sanitizeResponseHeader filters sensitive headers and scrubs echoed landing
// URLs or values from every remaining header value. A value that cannot be
// scrubbed safely is dropped.
func sanitizeResponseHeader(header map[string][]string, secretHeader, query string, values []string, extraHeaders ...string) map[string][]string {
	if header == nil {
		return nil
	}
	out := make(map[string][]string, len(header))
	for name, headerValues := range header {
		if secretHeader != "" && strings.EqualFold(name, secretHeader) {
			continue
		}
		if sensitiveResponseHeader(name, extraHeaders...) {
			continue
		}
		kept := make([]string, 0, len(headerValues))
		for _, value := range headerValues {
			clean := value
			if u, err := url.Parse(clean); err == nil && u.Host != "" && urlSensitive(u, query, values) {
				clean = stripURLQuery(u).String()
			}
			clean, ok := scrubProtectedText(clean, query, values)
			if ok {
				kept = append(kept, clean)
			}
		}
		if len(kept) > 0 {
			out[name] = kept
		}
	}
	return out
}

// strictCFRay reports whether v is the strict Cloudflare Cf-Ray shape:
// 16 hexadecimal digits, a hyphen and three uppercase letters or digits.
func strictCFRay(v string) bool {
	if len(v) != 20 || v[16] != '-' {
		return false
	}
	for i := 0; i < 16; i++ {
		c := v[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	for i := 17; i < 20; i++ {
		c := v[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// safeCFRay returns a loggable Cf-Ray value: empty when absent, the value when
// it matches the strict known form and contains no protected value, otherwise
// the fixed word "present".
func safeCFRay(raw string, values []string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if containsProtectedValue(v, values) {
		return "present"
	}
	if strictCFRay(v) {
		return v
	}
	return "present"
}

// ScrubLandingResponseBytes applies the core's response filtering for test
// fakes that must match the real data client.
func ScrubLandingResponseBytes(body []byte, query string, values []string) ([]byte, bool) {
	return scrubProtectedBytes(body, query, values)
}

// ScrubLandingResponseHeader applies the core's response header filtering for
// test fakes that must match the real data client. extraHeaders are additional
// core-owned header names stripped in any casing.
func ScrubLandingResponseHeader(header map[string][]string, secretHeader, query string, values []string, extraHeaders ...string) map[string][]string {
	return sanitizeResponseHeader(header, secretHeader, query, values, extraHeaders...)
}
