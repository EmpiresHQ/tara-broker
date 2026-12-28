package authn

import (
	"encoding/base64"
	"errors"
)

// The fixed Web eID token fields the runtime builds and every card exchange
// validates before sending the proof on.
const (
	cardAlgorithm  = "ES384"
	cardFormat     = "web-eid:1.0"
	maxCardAppText = 128
)

// ValidCardNonce reports whether nonce has the bounded printable-ASCII shape
// a card challenge nonce must have before it may reach the signer.
func ValidCardNonce(nonce string) bool {
	if len(nonce) < 44 || len(nonce) > 128 {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		if nonce[i] < 0x21 || nonce[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidateWebEIDToken checks the fixed Web eID token shape without echoing any
// field value. The certificate stays unverified until the portal accepts it.
func ValidateWebEIDToken(tok WebEIDToken) error {
	if tok.Algorithm != cardAlgorithm || tok.Format != cardFormat {
		return errors.New("authn: invalid Web eID token")
	}
	if len(tok.AppVersion) == 0 || len(tok.AppVersion) > maxCardAppText {
		return errors.New("authn: invalid Web eID token")
	}
	for i := 0; i < len(tok.AppVersion); i++ {
		if tok.AppVersion[i] < 0x21 || tok.AppVersion[i] > 0x7e {
			return errors.New("authn: invalid Web eID token")
		}
	}
	cert, err := base64.StdEncoding.Strict().DecodeString(tok.UnverifiedCertificate)
	if err != nil || len(cert) == 0 {
		return errors.New("authn: invalid Web eID token")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(tok.Signature)
	if err != nil || len(sig) != 96 {
		return errors.New("authn: invalid Web eID token")
	}
	return nil
}
