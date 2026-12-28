package ska

import (
	"strings"
	"time"
	"unicode"
)

// ibanLengths is the fixed IBAN length table of task 033.
var ibanLengths = map[string]int{
	"AD": 24, "AT": 20, "BE": 16, "BG": 22, "CH": 21, "CY": 28,
	"CZ": 24, "DE": 22, "DK": 18, "EE": 20, "ES": 24, "FI": 18,
	"FR": 27, "GB": 22, "GI": 23, "GR": 27, "HR": 21, "HU": 28,
	"IE": 22, "IS": 26, "IT": 27, "LI": 21, "LT": 20, "LU": 20,
	"LV": 21, "MC": 27, "MT": 31, "NL": 18, "NO": 15, "PL": 28,
	"PT": 25, "RO": 24, "SE": 24, "SI": 19, "SK": 24, "SM": 27,
	"VA": 22,
}

var currencyCodes = map[string]bool{
	"EUR": true, "USD": true, "GBP": true, "SEK": true,
	"NOK": true, "DKK": true, "CHF": true, "PLN": true,
}

// filterText removes links and masks account numbers in one returned free
// text value. Typed amounts, dates and statuses never go through it.
func filterText(s string) string {
	return maskAccounts(filterLinks(s))
}

func filterLinks(s string) string {
	runes := []rune(s)
	var out strings.Builder
	removed := false
	for i := 0; i < len(runes); {
		if isSlashPathStart(runes, i) {
			end := i
			for end < len(runes) && !unicode.IsSpace(runes[end]) {
				end++
			}
			removed = true
			i = end
			continue
		}
		if end, ok := matchSpecialScheme(runes, i); ok {
			removed = true
			i = end
			continue
		}
		if isASCIILetter(runes[i]) {
			j := i + 1
			for j < len(runes) && (isASCIIAlnumRune(runes[j]) || runes[j] == '+' ||
				runes[j] == '-' || runes[j] == '.') {
				j++
			}
			if j+2 < len(runes) && runes[j] == ':' && runes[j+1] == '/' && runes[j+2] == '/' {
				end := j + 3
				for end < len(runes) && !unicode.IsSpace(runes[end]) {
					end++
				}
				removed = true
				i = end
				continue
			}
			out.WriteString(string(runes[i:j]))
			i = j
			continue
		}
		out.WriteRune(runes[i])
		i++
	}
	if !removed {
		return s
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

func matchSpecialScheme(runes []rune, i int) (int, bool) {
	for _, scheme := range []string{"data:", "mailto:", "javascript:", "file:"} {
		if !hasFoldPrefix(runes, i, scheme) {
			continue
		}
		if i > 0 && (unicode.IsLetter(runes[i-1]) || unicode.IsDigit(runes[i-1])) {
			continue
		}
		end := i + len([]rune(scheme))
		for end < len(runes) && !unicode.IsSpace(runes[end]) {
			end++
		}
		return end, true
	}
	return 0, false
}

func hasFoldPrefix(runes []rune, i int, prefix string) bool {
	p := []rune(prefix)
	if i+len(p) > len(runes) {
		return false
	}
	for k, want := range p {
		got := unicode.ToLower(runes[i+k])
		if got != want {
			return false
		}
	}
	return true
}

func isSlashPathStart(runes []rune, i int) bool {
	if i >= len(runes) || runes[i] != '/' {
		return false
	}
	if i == 0 {
		return true
	}
	prev := runes[i-1]
	return !unicode.IsLetter(prev) && !unicode.IsDigit(prev)
}

func maskAccounts(s string) string {
	runes := []rune(s)
	var out strings.Builder
	for i := 0; i < len(runes); {
		if end, masked, ok := matchAccount(runes, i); ok {
			out.WriteString(masked)
			i = end
			continue
		}
		out.WriteRune(runes[i])
		i++
	}
	return out.String()
}

func matchAccount(runes []rune, start int) (int, string, bool) {
	if start >= len(runes) || !isASCIILetter(runes[start]) {
		return 0, "", false
	}
	positions := make([]int, 0, 8)
	chars := make([]rune, 0, 8)
	pos := start
	for len(chars) < 4 {
		if pos >= len(runes) {
			return 0, "", false
		}
		r := runes[pos]
		if isAccountSeparator(r) {
			pos++
			continue
		}
		if !isASCIIAlnumRune(r) {
			return 0, "", false
		}
		positions = append(positions, pos)
		chars = append(chars, r)
		pos++
	}
	if !(isASCIILetter(chars[0]) && isASCIILetter(chars[1]) &&
		isASCIIDigit(chars[2]) && isASCIIDigit(chars[3])) {
		return 0, "", false
	}
	country := strings.ToUpper(string(chars[:2]))
	if length, ok := ibanLengths[country]; ok {
		for len(chars) < length {
			if pos >= len(runes) {
				return 0, "", false
			}
			r := runes[pos]
			if isAccountSeparator(r) {
				pos++
				continue
			}
			if !isASCIIAlnumRune(r) {
				return 0, "", false
			}
			positions = append(positions, pos)
			chars = append(chars, r)
			pos++
		}
		end := positions[len(positions)-1] + 1
		for end < len(runes) && isASCIIAlnumRune(runes[end]) {
			chars = append(chars, runes[end])
			end++
		}
		return end, maskAccountCore(string(chars)), true
	}

	if positions[3] != start+3 {
		return 0, "", false
	}
	end := start
	for end < len(runes) && isASCIIAlnumRune(runes[end]) {
		end++
	}
	for end < len(runes) {
		sep := end
		for sep < len(runes) && isAccountSeparator(runes[sep]) {
			sep++
		}
		if sep == end || sep >= len(runes) {
			break
		}
		if runes[sep] == '€' {
			end = sep + 1
			break
		}
		k := sep
		for k < len(runes) {
			if isASCIIAlnumRune(runes[k]) {
				k++
				continue
			}
			if (runes[k] == ',' || runes[k] == '.') && k > sep &&
				isASCIIDigit(runes[k-1]) && k+1 < len(runes) && isASCIIDigit(runes[k+1]) {
				k++
				continue
			}
			break
		}
		if k == sep || countASCIIAlnum(runes[sep:k]) == 0 {
			break
		}
		end = k
	}
	if end <= start {
		return 0, "", false
	}
	accountEnd := end
	if amountStart, ok := paymentAmountSuffix(runes, start, end); ok {
		accountEnd = amountStart
		for accountEnd > start && isAccountSeparator(runes[accountEnd-1]) {
			accountEnd--
		}
	}
	core := make([]rune, 0, accountEnd-start)
	for _, r := range runes[start:accountEnd] {
		if isASCIIAlnumRune(r) {
			core = append(core, r)
		}
	}
	if len(core) < 15 {
		return 0, "", false
	}
	return accountEnd, maskAccountCore(string(core)), true
}

func countASCIIAlnum(runes []rune) int {
	n := 0
	for _, r := range runes {
		if isASCIIAlnumRune(r) {
			n++
		}
	}
	return n
}

func paymentAmountSuffix(runes []rune, start, end int) (int, bool) {
	if end <= start {
		return 0, false
	}
	currencyStart := end
	if runes[end-1] == '€' {
		currencyStart = end - 1
	} else {
		q := end
		for q > start && isASCIILetter(runes[q-1]) {
			q--
		}
		if q == end {
			return 0, false
		}
		code := strings.ToUpper(string(runes[q:end]))
		if !currencyCodes[code] {
			return 0, false
		}
		currencyStart = q
	}
	amountEnd := currencyStart
	for amountEnd > start && isPaymentSpace(runes[amountEnd-1]) {
		amountEnd--
	}
	if amountEnd <= start {
		return 0, false
	}
	for q := start + 1; q < amountEnd; q++ {
		if !isASCIIDigit(runes[q]) || !isPaymentSpace(runes[q-1]) {
			continue
		}
		if countASCIIAlnum(runes[start:q]) < 15 {
			continue
		}
		if validPaymentAmount(string(runes[q:amountEnd])) {
			return q, true
		}
	}
	return 0, false
}

func validPaymentAmount(s string) bool {
	if s == "" {
		return false
	}
	runes := []rune(s)
	decimalSep := rune(0)
	integerEnd := len(runes)
	if len(runes) >= 3 && (runes[len(runes)-3] == '.' || runes[len(runes)-3] == ',') &&
		isASCIIDigit(runes[len(runes)-2]) && isASCIIDigit(runes[len(runes)-1]) {
		decimalSep = runes[len(runes)-3]
		integerEnd = len(runes) - 3
	}
	integer := runes[:integerEnd]
	if len(integer) == 0 {
		return false
	}
	groups := make([]string, 0, 3)
	current := make([]rune, 0, 4)
	for _, r := range integer {
		if isASCIIDigit(r) {
			current = append(current, r)
			continue
		}
		if r != ' ' && r != '\u00a0' && r != ',' && r != '.' {
			return false
		}
		if r == decimalSep {
			return false
		}
		if len(current) == 0 {
			return false
		}
		groups = append(groups, string(current))
		current = current[:0]
	}
	if len(current) == 0 {
		return false
	}
	groups = append(groups, string(current))
	if len(groups) == 1 {
		return true
	}
	if len(groups[0]) < 1 || len(groups[0]) > 3 {
		return false
	}
	for _, group := range groups[1:] {
		if len(group) != 3 {
			return false
		}
	}
	return true
}

func maskAccountCore(core string) string {
	runes := []rune(core)
	if len(runes) <= 4 {
		return "****"
	}
	return "****" + string(runes[len(runes)-4:])
}

func isAccountSeparator(r rune) bool {
	return r == ' ' || r == '\u00a0' || r == '-'
}

func isPaymentSpace(r rune) bool {
	return r == ' ' || r == '\u00a0'
}

func isASCIILetter(r rune) bool {
	return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isASCIIAlnumRune(r rune) bool {
	return isASCIILetter(r) || isASCIIDigit(r)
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
