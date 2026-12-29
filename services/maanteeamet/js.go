package maanteeamet

import "strings"

type jsField struct {
	name     string
	value    string
	isString bool
}

func skipJSWhitespace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func parseJSQuoted(s string, i int) (string, int, bool) {
	if i >= len(s) || (s[i] != '"' && s[i] != '\'') {
		return "", i, false
	}
	quote := s[i]
	i++
	var b strings.Builder
	for i < len(s) {
		c := s[i]
		if c == '\\' {
			i++
			if i >= len(s) {
				return "", i, false
			}
			b.WriteByte(s[i])
			i++
			continue
		}
		if c == quote {
			return b.String(), i + 1, true
		}
		b.WriteByte(c)
		i++
	}
	return "", i, false
}

func isJSIdentByte(c byte) bool {
	return c == '_' || c == '$' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// balancedJS returns the balanced delimiter block starting at i, respecting
// quoted strings.
func balancedJS(s string, i int, open, close byte) (string, bool) {
	if i >= len(s) || s[i] != open {
		return "", false
	}
	depth := 0
	var quote byte
	escaped := false
	for j := i; j < len(s); j++ {
		c := s[j]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == open {
			depth++
			continue
		}
		if c == close {
			depth--
			if depth == 0 {
				return s[i : j+1], true
			}
		}
	}
	return "", false
}

func skipJSBareValue(s string, i int, end int) (int, bool) {
	depth := 0
	var quote byte
	escaped := false
	for j := i; j < end; j++ {
		c := s[j]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		switch c {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth == 0 {
				return j, true
			}
			depth--
		case ',':
			if depth == 0 {
				return j, true
			}
		}
	}
	return end, quote == 0 && depth == 0
}

// parseJSObject reads the top-level fields of a simple JavaScript object
// literal. It refuses malformed text and duplicate field names are left for
// the caller to detect through the returned field list.
func parseJSObject(obj string) ([]jsField, bool) {
	if len(obj) < 2 || obj[0] != '{' || obj[len(obj)-1] != '}' {
		return nil, false
	}
	end := len(obj) - 1
	var fields []jsField
	i := 1
	for {
		i = skipJSWhitespace(obj, i)
		if i >= end {
			break
		}
		if obj[i] == ',' {
			i++
			continue
		}
		var name string
		if obj[i] == '"' || obj[i] == '\'' {
			value, next, ok := parseJSQuoted(obj, i)
			if !ok {
				return nil, false
			}
			name, i = value, next
		} else {
			start := i
			for i < end && isJSIdentByte(obj[i]) {
				i++
			}
			if start == i {
				return nil, false
			}
			name = obj[start:i]
		}
		i = skipJSWhitespace(obj, i)
		if i >= end || obj[i] != ':' {
			return nil, false
		}
		i++
		i = skipJSWhitespace(obj, i)
		if i >= end {
			return nil, false
		}
		if obj[i] == '"' || obj[i] == '\'' {
			value, next, ok := parseJSQuoted(obj, i)
			if !ok {
				return nil, false
			}
			fields = append(fields, jsField{name: name, value: value, isString: true})
			i = next
		} else if obj[i] == '{' {
			block, ok := balancedJS(obj, i, '{', '}')
			if !ok {
				return nil, false
			}
			fields = append(fields, jsField{name: name, value: block})
			i += len(block)
		} else if obj[i] == '[' {
			block, ok := balancedJS(obj, i, '[', ']')
			if !ok {
				return nil, false
			}
			fields = append(fields, jsField{name: name, value: block})
			i += len(block)
		} else {
			next, ok := skipJSBareValue(obj, i, end)
			if !ok {
				return nil, false
			}
			fields = append(fields, jsField{name: name, value: strings.TrimSpace(obj[i:next])})
			i = next
		}
		i = skipJSWhitespace(obj, i)
		if i < end && obj[i] != ',' {
			return nil, false
		}
	}
	return fields, true
}

func jsStringFieldValues(fields []jsField, key string) ([]string, bool) {
	var out []string
	for _, field := range fields {
		if field.name != key {
			continue
		}
		if !field.isString {
			return nil, false
		}
		out = append(out, field.value)
	}
	return out, true
}

func jsUniqueField(fields []jsField, key string) (jsField, bool) {
	var found jsField
	count := 0
	for _, field := range fields {
		if field.name == key {
			found = field
			count++
		}
	}
	return found, count == 1
}
