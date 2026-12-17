//go:build linux && cgo

package main

import (
	"testing"

	"github.com/ebfe/scard"
)

func TestPCSCTransportReportsNegotiatedProtocol(t *testing.T) {
	if _, ok := cardTransport(&pcscTransport{}).(protocolTransport); !ok {
		t.Fatal("pcscTransport does not implement protocolTransport")
	}
	mapping := []struct {
		name string
		p    scard.Protocol
		want cardProtocol
	}{
		{"t0", scard.ProtocolT0, cardProtocolT0},
		{"t1", scard.ProtocolT1, cardProtocolT1},
		{"any", scard.ProtocolAny, cardProtocolUnknown},
		{"undefined", 0, cardProtocolUnknown},
	}
	for _, tc := range mapping {
		if got := cardProtocolForScard(tc.p); got != tc.want {
			t.Errorf("cardProtocolForScard(%s) = %d, want %d", tc.name, got, tc.want)
		}
	}
	if got := (&pcscTransport{}).transportProtocol(); got != cardProtocolUnknown {
		t.Errorf("transport without a card = %d, want unknown", got)
	}
	if got := (&pcscTransport{closed: true, card: &scard.Card{}}).transportProtocol(); got != cardProtocolUnknown {
		t.Errorf("closed transport = %d, want unknown", got)
	}
	if got := (&pcscTransport{card: &scard.Card{}}).transportProtocol(); got != cardProtocolUnknown {
		t.Errorf("transport with an undefined card protocol = %d, want unknown", got)
	}
	if got := transportCardProtocol(&pcscTransport{}); got != cardProtocolT1 {
		t.Errorf("transportCardProtocol without a card = %d, want the T=1 fallback", got)
	}
}
