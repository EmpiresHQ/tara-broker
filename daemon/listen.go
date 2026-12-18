package daemon

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// errListenAddr is the one message an operator gets for an address the daemon
// may not bind to: it has no TLS, so only loopback and Tailscale are allowed.
const errListenAddr = "listen address must be a loopback or Tailscale IP address"

// checkListenAddr rejects every listen address that is not a loopback or
// Tailscale IP address.
func checkListenAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New(errListenAddr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return errors.New(errListenAddr)
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || isTailscale(ip) {
		return nil
	}
	return errors.New(errListenAddr)
}

// isTailscale reports whether ip lies in one of the Tailscale ranges.
func isTailscale(ip netip.Addr) bool {
	for _, s := range [...]string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"} {
		if prefix, err := netip.ParsePrefix(s); err == nil && prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// allowedHosts returns the Host header values the daemon answers to: the
// listener's actual address, localhost on the same port, and extra.
func allowedHosts(ln net.Listener, extra []string) []string {
	addr := ln.Addr().String()
	hosts := make([]string, 0, 2+len(extra))
	hosts = append(hosts, addr)
	if _, port, err := net.SplitHostPort(addr); err == nil {
		hosts = append(hosts, "localhost:"+port)
	}
	return append(hosts, extra...)
}

// dashboardLiveBase returns the validated direct origin of the dashboard's
// one-time viewer links: the first configured dashboard host when one is set,
// else the dashboard listener's actual address. It never looks at an inbound
// Host or forwarding header.
func dashboardLiveBase(extra []string, dashLn net.Listener) (string, error) {
	if dashLn == nil {
		return "", errors.New("daemon: no dashboard listener for the live viewer base")
	}
	candidate := dashLn.Addr().String()
	if len(extra) > 0 {
		candidate = extra[0]
	}
	if candidate == "" || strings.ContainsAny(candidate, " \t\r\n/\\@?#") {
		return "", errors.New("daemon: the dashboard live base is not a bare host:port")
	}
	for i := 0; i < len(candidate); i++ {
		if candidate[i] < 0x20 || candidate[i] == 0x7f {
			return "", errors.New("daemon: the dashboard live base carries a control character")
		}
	}
	host, portText, err := net.SplitHostPort(candidate)
	if err != nil || host == "" || portText == "" {
		return "", errors.New("daemon: the dashboard live base must be host:port")
	}
	for i := 0; i < len(portText); i++ {
		if portText[i] < '0' || portText[i] > '9' {
			return "", errors.New("daemon: the dashboard live base port is not a number")
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", errors.New("daemon: the dashboard live base port is out of range")
	}
	if strings.ContainsAny(host, "[]%") {
		return "", errors.New("daemon: the dashboard live base host is malformed")
	}
	canonicalHost := ""
	if strings.Contains(host, ":") {
		addr, perr := netip.ParseAddr(host)
		if perr != nil || !addr.Is6() || addr.Zone() != "" {
			return "", errors.New("daemon: the dashboard live base IPv6 host is malformed")
		}
		addr = addr.Unmap()
		if !addr.IsLoopback() && !isTailscale(addr) {
			return "", errors.New("daemon: the dashboard live base names an unapproved host")
		}
		canonicalHost = addr.String()
	} else if addr, perr := netip.ParseAddr(host); perr == nil {
		if addr.Is6() || addr.Zone() != "" {
			return "", errors.New("daemon: the dashboard live base IP host is malformed")
		}
		if !addr.IsLoopback() && !isTailscale(addr) {
			return "", errors.New("daemon: the dashboard live base names an unapproved host")
		}
		canonicalHost = addr.String()
	} else {
		if alternativeNumericIPv4(host) {
			return "", errors.New("daemon: the dashboard live base names an unapproved host")
		}
		if err := validLiveHostname(host); err != nil {
			return "", err
		}
		canonicalHost = strings.ToLower(host)
	}
	return "http://" + net.JoinHostPort(canonicalHost, strconv.Itoa(port)), nil
}

// alternativeNumericIPv4 reports whether every label of host is a legacy
// numeric IPv4 spelling (decimal with leading zeroes, shorter inet_aton forms
// or 0x-prefixed hexadecimal) that a browser could interpret as an IP address.
func alternativeNumericIPv4(host string) bool {
	labels := strings.Split(host, ".")
	if len(labels) == 0 {
		return false
	}
	for _, label := range labels {
		if !numericHostLabel(label) {
			return false
		}
	}
	return true
}

func numericHostLabel(label string) bool {
	if label == "" {
		return false
	}
	if len(label) >= 2 && (strings.HasPrefix(label, "0x") || strings.HasPrefix(label, "0X")) {
		for i := 2; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
			default:
				return false
			}
		}
		return true
	}
	for i := 0; i < len(label); i++ {
		if label[i] < '0' || label[i] > '9' {
			return false
		}
	}
	return true
}

// validLiveHostname checks one bare DNS hostname for a configured dashboard
// Host: non-empty ASCII labels, no wildcard, no trailing dot and no label over
// 63 bytes or the whole name over 253.
func validLiveHostname(host string) error {
	if host == "" || len(host) > 253 || strings.HasSuffix(host, ".") {
		return errors.New("daemon: the dashboard live base hostname is malformed")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return errors.New("daemon: the dashboard live base hostname has an empty or long label")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			case c == '-' && i > 0 && i < len(label)-1:
			default:
				return errors.New("daemon: the dashboard live base hostname has an invalid label")
			}
		}
	}
	return nil
}
