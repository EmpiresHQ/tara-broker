//go:build linux && cgo

package main

import (
	"os"
	"syscall"

	"github.com/ebfe/scard"
)

func main() {
	os.Exit(runHelper(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, helperDeps{
		open:     openPCSC,
		profiles: builtinProfiles(),
	}))
}

type pcscTransport struct {
	ctx      *scard.Context
	card     *scard.Card
	inTx     bool
	closed   bool
	statusFn func() ([]byte, error)
}

var _ protocolTransport = (*pcscTransport)(nil)

func openNoFollow(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func mapScardError(err error) error {
	if err == nil {
		return nil
	}
	if e, ok := err.(scard.Error); ok {
		switch e {
		case scard.ErrNoReadersAvailable, scard.ErrUnknownReader, scard.ErrReaderUnavailable,
			scard.ErrNoService, scard.ErrServiceStopped:
			return fail(codeNoReader)
		case scard.ErrNoSmartcard, scard.ErrUnknownCard, scard.ErrUnpoweredCard:
			return fail(codeNoCard)
		case scard.ErrSharingViolation, scard.ErrServerTooBusy:
			return fail(codeCardBusy)
		case scard.ErrWrongChv:
			return fail(codeWrongPIN)
		case scard.ErrChvBlocked:
			return fail(codePINTriesLow)
		case scard.ErrRemovedCard, scard.ErrResetCard:
			return fail(codeCardRemoved)
		case scard.ErrUnsupportedCard, scard.ErrCardUnsupported:
			return fail(codeUnsupportedCard)
		}
	}
	return fail(codeInternal)
}

func openPCSC() (cardTransport, error) {
	ctx, err := scard.EstablishContext()
	if err != nil {
		return nil, mapScardError(err)
	}
	readers, err := ctx.ListReaders()
	if err != nil {
		_ = ctx.Release()
		if err == scard.ErrNoReadersAvailable {
			return nil, fail(codeNoReader)
		}
		return nil, mapScardError(err)
	}
	if len(readers) == 0 {
		_ = ctx.Release()
		return nil, fail(codeNoReader)
	}
	var card *scard.Card
	var lastErr, busyErr, noCardErr error
	for _, reader := range readers {
		var err error
		card, err = ctx.Connect(reader, scard.ShareExclusive, scard.ProtocolAny)
		if err == nil {
			break
		}
		lastErr = err
		switch err {
		case scard.ErrSharingViolation, scard.ErrServerTooBusy:
			busyErr = err
		case scard.ErrNoSmartcard, scard.ErrUnknownCard, scard.ErrUnpoweredCard, scard.ErrRemovedCard:
			noCardErr = err
		}
	}
	if card == nil {
		_ = ctx.Release()
		switch {
		case busyErr != nil:
			return nil, mapScardError(busyErr)
		case noCardErr != nil:
			return nil, mapScardError(noCardErr)
		default:
			return nil, mapScardError(lastErr)
		}
	}
	return &pcscTransport{ctx: ctx, card: card}, nil
}

func (t *pcscTransport) ATR() ([]byte, error) {
	if t == nil || t.closed || !t.inTx {
		return nil, fail(codeInternal)
	}
	if t.statusFn != nil {
		atr, err := t.statusFn()
		if err != nil {
			return nil, mapScardError(err)
		}
		if len(atr) == 0 {
			return nil, fail(codeInternal)
		}
		return append([]byte(nil), atr...), nil
	}
	if t.card == nil {
		return nil, fail(codeInternal)
	}
	status, err := t.card.Status()
	if err != nil {
		return nil, mapScardError(err)
	}
	if status == nil || len(status.Atr) == 0 {
		return nil, fail(codeInternal)
	}
	return append([]byte(nil), status.Atr...), nil
}

func (t *pcscTransport) BeginTransaction() error {
	if t == nil || t.card == nil || t.closed {
		return fail(codeInternal)
	}
	if err := t.card.BeginTransaction(); err != nil {
		return mapScardError(err)
	}
	t.inTx = true
	return nil
}

func (t *pcscTransport) EndTransaction() error {
	if t == nil || t.card == nil || t.closed {
		return nil
	}
	if !t.inTx {
		return nil
	}
	t.inTx = false
	if err := t.card.EndTransaction(scard.LeaveCard); err != nil {
		return mapScardError(err)
	}
	return nil
}

func (t *pcscTransport) Transmit(apdu []byte) ([]byte, error) {
	if t == nil || t.card == nil || t.closed {
		return nil, fail(codeInternal)
	}
	rsp, err := t.card.Transmit(apdu)
	if err != nil {
		return nil, mapScardError(err)
	}
	return rsp, nil
}

func (t *pcscTransport) Close() error {
	if t == nil || t.closed {
		return nil
	}
	t.closed = true
	var first error
	if t.inTx {
		t.inTx = false
		if err := t.card.EndTransaction(scard.LeaveCard); err != nil {
			first = mapScardError(err)
		}
	}
	if t.card != nil {
		if err := t.card.Disconnect(scard.LeaveCard); err != nil && first == nil {
			first = mapScardError(err)
		}
	}
	if t.ctx != nil {
		if err := t.ctx.Release(); err != nil && first == nil {
			first = mapScardError(err)
		}
	}
	return first
}

// cardProtocolForScard maps the PC/SC active protocol reported by the
// connected card to the helper's protocol.
func cardProtocolForScard(p scard.Protocol) cardProtocol {
	switch p {
	case scard.ProtocolT0:
		return cardProtocolT0
	case scard.ProtocolT1:
		return cardProtocolT1
	default:
		return cardProtocolUnknown
	}
}

// transportProtocol reports the protocol PC/SC negotiated for the card.
func (t *pcscTransport) transportProtocol() cardProtocol {
	if t == nil || t.closed || t.card == nil {
		return cardProtocolUnknown
	}
	return cardProtocolForScard(t.card.ActiveProtocol())
}
