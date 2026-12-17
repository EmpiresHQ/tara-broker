package tara

import (
	"net/url"
	"sort"
	"strings"
	"unicode"
)

// PlatformClaims is what one portal declares about the patient platforms it
// owns: exact host aliases, optional measured platform codes kept as metadata
// only, and eight-digit practice registration numbers with leading zeroes.
type PlatformClaims struct {
	Hosts, Codes, PracticeRegCodes []string
}

// PlatformIndex is the immutable cross-catalog lookup for platform claims.
// It maps exact normalized hosts and exact practice registration numbers to
// the plugin ID that declared them.
type PlatformIndex struct {
	hosts     map[string]string
	practices map[string]string
}

// NewPlatformIndex validates and copies claims keyed by plugin ID. Host,
// optional platform code and practice registration namespaces are validated
// separately; duplicates are rejected inside one declaration and across the
// whole set. Empty slices mean no claims. Platform codes are metadata only
// and are never a routing key.
func NewPlatformIndex(claims map[string]PlatformClaims) (*PlatformIndex, error) {
	idx := &PlatformIndex{
		hosts:     make(map[string]string),
		practices: make(map[string]string),
	}
	names := make([]string, 0, len(claims))
	for name := range claims {
		names = append(names, name)
	}
	sort.Strings(names)
	codes := make(map[string]struct{})
	for _, name := range names {
		if name == "" {
			return nil, Errf(CodeBadRequest, "platform claims have no service name")
		}
		c := claims[name]
		for _, host := range c.Hosts {
			normalized, ok := PlatformHost(host)
			if !ok || normalized != host {
				return nil, Errf(CodeBadRequest, "platform host is not a normalized DNS host")
			}
			if _, duplicate := idx.hosts[host]; duplicate {
				return nil, Errf(CodeBadRequest, "duplicate platform host")
			}
			idx.hosts[host] = name
		}
		for _, code := range c.Codes {
			if code == "" {
				return nil, Errf(CodeBadRequest, "platform code is empty")
			}
			if _, duplicate := codes[code]; duplicate {
				return nil, Errf(CodeBadRequest, "duplicate platform code")
			}
			codes[code] = struct{}{}
		}
		for _, reg := range c.PracticeRegCodes {
			if !validPracticeRegCode(reg) {
				return nil, Errf(CodeBadRequest, "practice registration is not eight ASCII digits")
			}
			if _, duplicate := idx.practices[reg]; duplicate {
				return nil, Errf(CodeBadRequest, "duplicate practice registration")
			}
			idx.practices[reg] = name
		}
	}
	return idx, nil
}

// Match resolves a platform host first: an exact declared host always wins,
// even when the practice registration points at another plugin. Only when no
// host matches does the exact practice registration decide. It never matches
// by suffix, www alias, name, branch or platform code.
func (x *PlatformIndex) Match(host, practiceReg string) (service, matchedBy string) {
	if x == nil {
		return "", "none"
	}
	if normalized, ok := PlatformHost(host); ok {
		if service, found := x.hosts[normalized]; found {
			return service, "host"
		}
	}
	if service, found := x.practices[practiceReg]; found {
		return service, "organization_reg_code"
	}
	return "", "none"
}

// PlatformHost extracts a lower-case ASCII DNS hostname from a bare DNS host
// or an absolute HTTPS URL with a host, no credentials and no non-default
// port. Paths, queries and fragments are discarded. IP literals, controls,
// backslashes, escaped authorities, wildcards, trailing dots, empty labels
// and relative URLs are refused. It never stores, fetches or logs the input.
func PlatformHost(raw string) (host string, ok bool) {
	if raw == "" {
		return "", false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || r == ' ' || r == '\\' {
			return "", false
		}
	}

	var candidate string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false
		}
		if _, err := url.QueryUnescape(u.RawQuery); err != nil {
			return "", false
		}
		if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Host == "" {
			return "", false
		}
		if strings.ContainsAny(u.Host, "\\%[]@") {
			return "", false
		}
		if strings.Contains(u.Host, ":") {
			if strings.Count(u.Host, ":") != 1 {
				return "", false
			}
			h, port, found := strings.Cut(u.Host, ":")
			if !found || h == "" || port != "443" {
				return "", false
			}
			candidate = h
		} else {
			candidate = u.Host
		}
	} else {
		if strings.ContainsAny(raw, "/?#:@[]%") {
			return "", false
		}
		candidate = raw
	}
	if candidate == "" {
		return "", false
	}
	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if c >= 'A' && c <= 'Z' {
			continue
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' {
			continue
		}
		return "", false
	}
	host = strings.ToLower(candidate)
	if !validPlatformDNSHost(host) {
		return "", false
	}
	return host, true
}

// validPlatformDNSHost checks a lower-case ASCII DNS hostname: labels of
// letters, digits and interior hyphens, at most 63 bytes each and 253 bytes
// overall, with no trailing dot, empty label or dotted numeric IP literal.
func validPlatformDNSHost(host string) bool {
	if host == "" || len(host) > 253 || host[0] == '.' || host[len(host)-1] == '.' {
		return false
	}
	labels := strings.Split(host, ".")
	allNumeric := true
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		numeric := true
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z':
				numeric = false
			case c >= '0' && c <= '9':
			case c == '-':
				numeric = false
			default:
				return false
			}
		}
		if !numeric {
			allNumeric = false
		}
	}
	if allNumeric {
		return false
	}
	return true
}

// validPracticeRegCode reports an exact eight-ASCII-digit organization
// registration number, preserving leading zeroes as a string.
func validPracticeRegCode(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validatePlatformClaims checks one policy's own declarations. Duplicates
// inside the declaration and invalid entries are refused.
func validatePlatformClaims(claims PlatformClaims) error {
	_, err := NewPlatformIndex(map[string]PlatformClaims{"policy": claims})
	return err
}

// copyPlatformClaims returns a copy sharing no slice with the input.
func copyPlatformClaims(c PlatformClaims) PlatformClaims {
	out := c
	if c.Hosts != nil {
		out.Hosts = append([]string(nil), c.Hosts...)
	}
	if c.Codes != nil {
		out.Codes = append([]string(nil), c.Codes...)
	}
	if c.PracticeRegCodes != nil {
		out.PracticeRegCodes = append([]string(nil), c.PracticeRegCodes...)
	}
	return out
}
