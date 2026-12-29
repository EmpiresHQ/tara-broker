package daemon

// cardToolAccess exposes the daemon's compatible card helper state to the
// router's assistant card login tool without touching the card.
type cardToolAccess struct {
	signer *cardSigner
}

func (a cardToolAccess) Ready() (bool, string) {
	if a.signer == nil {
		return false, "pin_missing"
	}
	return a.signer.cardPINReady()
}

func (a cardToolAccess) Locked() bool {
	return a.signer == nil || a.signer.locked()
}

func (a cardToolAccess) Busy() bool {
	return a.signer == nil || a.signer.busy()
}
