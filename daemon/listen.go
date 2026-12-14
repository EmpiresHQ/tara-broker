package daemon

import (
	"errors"
	"net"
	"net/netip"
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

// listen checks both addresses and opens the daemon's two listeners. When the
// second fails, the first is closed again.
func listen(cfg Config) (mcpLn, dashLn net.Listener, err error) {
	if err := checkListenAddr(cfg.MCPAddr); err != nil {
		return nil, nil, err
	}
	if err := checkListenAddr(cfg.DashboardAddr); err != nil {
		return nil, nil, err
	}
	mcpLn, err = net.Listen("tcp", cfg.MCPAddr)
	if err != nil {
		return nil, nil, err
	}
	dashLn, err = net.Listen("tcp", cfg.DashboardAddr)
	if err != nil {
		mcpLn.Close()
		return nil, nil, err
	}
	return mcpLn, dashLn, nil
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
