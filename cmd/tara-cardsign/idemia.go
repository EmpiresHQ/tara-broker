package main

import (
	"bytes"
	"crypto/elliptic"
	"errors"
	"math/big"
)

// IDEMIA EstEID profile, ported from RIA libelectronic-id at commit
// 97cb1344101ddb3d2f40752f200bde3e48e2486c (src/electronic-ids/pcsc/EIDIDEMIA.cpp).
// The MIT notice is retained in cmd/tara-cardsign/NOTICE.

const (
	idemiaAuthPinReference = 0x01 // EIDIDEMIA.cpp:17
	idemiaAuthKeyID        = 0x81 // EIDIDEMIA.cpp:19
	idemiaECDSAAlgorithm   = 0x04 // EIDIDEMIA.cpp:68 (ECDSA security environment)
	idemiaMaxPINRetries    = 3
	idemiaMaxCertBytes     = 64 * 1024
)

// idemiaATR is the complete EstEID IDEMIA ATR from the pinned libelectronic-id
// reference (commit 97cb1344101ddb3d2f40752f200bde3e48e2486c, EIDIDEMIA ATR table).
func idemiaATR() []byte {
	return []byte{0x3B, 0xDB, 0x96, 0x00, 0x80, 0xB1, 0xFE, 0x45, 0x1F, 0x83,
		0x00, 0x12, 0x23, 0x3F, 0x53, 0x65, 0x49, 0x44, 0x0F, 0x90, 0x00, 0xF1}
}

func idemiaMainAID() []byte {
	return []byte{0xA0, 0x00, 0x00, 0x00, 0x77, 0x01, 0x08, 0x00, 0x07, 0x00, 0x00, 0xFE}
}

func idemiaADF1AID() []byte {
	return []byte{0xA0, 0x00, 0x00, 0x00, 0x77, 0x01, 0x08, 0x00, 0x07, 0x00, 0x01, 0xFE}
}

func idemiaAuthCertPath() []byte {
	return []byte{0xAD, 0xF1, 0x34, 0x01}
}

type idemiaProfile struct{}

func newIDEMIAProfile() cardProfile { return idemiaProfile{} }

func (idemiaProfile) matchesATR(atr []byte) bool {
	return bytes.Equal(atr, idemiaATR())
}

// selectFile sends the prebuilt SELECT command; EIDIDEMIA.cpp:35-47 calls
// selectFile with MAIN_AID / ADF1_AID / ADF2_AID.
func selectAIDAPDU(aid []byte) []byte {
	apdu := []byte{0x00, 0xA4, 0x04, 0x0C, byte(len(aid))}
	return append(apdu, aid...)
}

// selectEF builds the SELECT EF command used by EIDIDEMIA.cpp:30
// (CommandApdu::selectEF(0x09, {0xAD, 0xF1, 0x34, 0x01})).
func selectEFAPDU(p1 byte, path []byte) []byte {
	apdu := []byte{0x00, 0xA4, p1, 0x0C, byte(len(path))}
	return append(apdu, path...)
}

// readFile in EIDIDEMIA.cpp:55 uses READ BINARY with a 0xC0-byte chunk.
func readBinaryAPDU(offset int, le byte) []byte {
	return []byte{0x00, 0xB0, byte(offset >> 8), byte(offset), le}
}

// getDataOddAPDU is the exact GET DATA ODD command from EIDIDEMIA.cpp:151-152.
func getDataOddAPDU(pinReference byte) []byte {
	ref := pinReference & 0x0F
	return []byte{0x00, 0xCB, 0x3F, 0xFF, 0x0A,
		0x4D, 0x08, 0x70, 0x06, 0xBF, 0x81, ref, 0x02, 0xA0, 0x80, 0x00}
}

// selectSecurityEnv sends MSE:SET as called by EIDIDEMIA.cpp:68
// (selectSecurityEnv(session, 0xA4, 0x04, 0x81, name())).
func selectSecurityEnvAPDU(p2, algorithm, keyID byte) []byte {
	return []byte{0x00, 0x22, 0x41, p2, 0x06,
		0x80, 0x01, algorithm, 0x84, 0x01, keyID}
}

// verifyPINAPDU is the ISO 7816 VERIFY command used by EIDIDEMIA.cpp:70;
// PcscElectronicID.hpp:20 allows 4-12 digits, padded with 0xFF here.
func verifyPINAPDU(pinReference byte, pin []byte) []byte {
	padded := bytes.Repeat([]byte{0xFF}, 12)
	copy(padded, pin)
	apdu := []byte{0x00, 0x20, 0x00, pinReference, 0x0C}
	apdu = append(apdu, padded...)
	clearBytes(padded)
	return apdu
}

// internalAuthAPDU is the exact INTERNAL AUTHENTICATE command from
// EIDIDEMIA.cpp:72-79.
func internalAuthAPDU(hash []byte) []byte {
	apdu := []byte{0x00, 0x88, 0x00, 0x00, byte(len(hash))}
	apdu = append(apdu, hash...)
	return append(apdu, 0x00)
}

func idemiaTransmit(tr cardTransport, apdu []byte) ([]byte, uint16, error) {
	if tr == nil {
		return nil, 0, fail(codeInternal)
	}
	rsp, err := tr.Transmit(apdu)
	if err != nil {
		return nil, 0, err
	}
	if len(rsp) < 2 {
		return nil, 0, fail(codeInternal)
	}
	sw := uint16(rsp[len(rsp)-2])<<8 | uint16(rsp[len(rsp)-1])
	return rsp[:len(rsp)-2], sw, nil
}

func idemiaStatusError(sw uint16, verify bool) error {
	switch {
	case sw == 0x9000:
		return nil
	case verify && sw&0xFFF0 == 0x63C0:
		return fail(codeWrongPIN)
	case verify && sw == 0x6983:
		return fail(codePINTriesLow)
	default:
		return fail(codeInternal)
	}
}

func idemiaCommandWithMode(tr cardTransport, apdu []byte, verify bool) ([]byte, error) {
	data, sw, err := idemiaTransmit(tr, apdu)
	if err != nil {
		return nil, err
	}
	if err := idemiaStatusError(sw, verify); err != nil {
		return nil, err
	}
	if sw != 0x9000 {
		return nil, fail(codeInternal)
	}
	return data, nil
}

func idemiaCommand(tr cardTransport, apdu []byte) ([]byte, error) {
	return idemiaCommandWithMode(tr, apdu, false)
}

func (p idemiaProfile) selectApplication(tr cardTransport) error {
	// EIDIDEMIA.cpp:35-38, getCertificateImpl selects MAIN_AID first (line 53).
	_, err := idemiaCommand(tr, selectAIDAPDU(idemiaMainAID()))
	return err
}

func (p idemiaProfile) authCertificate(tr cardTransport) ([]byte, error) {
	// EIDIDEMIA.cpp:50-55: selectMain then
	// readFile(session, AUTH_CERT, 0xC0) with AUTH_CERT from line 30.
	if _, err := idemiaCommand(tr, selectEFAPDU(0x09, idemiaAuthCertPath())); err != nil {
		return nil, err
	}
	const chunkSize = 0xC0
	var cert []byte
	for offset := 0; offset <= 0x7FFF; {
		data, sw, err := idemiaTransmit(tr, readBinaryAPDU(offset, chunkSize))
		if err != nil {
			return nil, err
		}
		if sw>>8 == 0x6C {
			// The card told us the exact length to request; retry once with it.
			data, sw, err = idemiaTransmit(tr, readBinaryAPDU(offset, byte(sw)))
			if err != nil {
				return nil, err
			}
		}
		switch {
		case sw == 0x9000:
			if len(data) == 0 {
				return nil, fail(codeInternal)
			}
			cert = append(cert, data...)
			if len(cert) > idemiaMaxCertBytes {
				return nil, fail(codeInternal)
			}
			offset += len(data)
			if len(data) < chunkSize {
				return cert, nil
			}
		case sw == 0x6282:
			cert = append(cert, data...)
			if len(cert) == 0 || len(cert) > idemiaMaxCertBytes {
				return nil, fail(codeInternal)
			}
			return cert, nil
		case sw == 0x6B00:
			if len(cert) > 0 {
				return cert, nil
			}
			return nil, fail(codeInternal)
		default:
			if err := idemiaStatusError(sw, false); err != nil {
				return nil, err
			}
			return nil, fail(codeInternal)
		}
	}
	return nil, fail(codeInternal)
}

func (p idemiaProfile) pinRetries(tr cardTransport) (int, error) {
	// EIDIDEMIA.cpp:91-95 and 147-163: selectMain, then GET DATA ODD for
	// AUTH_PIN_REFERENCE (0x01) and parse 70 -> BF81<ref> -> A0 -> 9A/9B.
	if _, err := idemiaCommand(tr, selectAIDAPDU(idemiaMainAID())); err != nil {
		return 0, err
	}
	data, err := idemiaCommand(tr, getDataOddAPDU(idemiaAuthPinReference))
	if err != nil {
		return 0, err
	}
	maxRetries, tries, err := parseIDEMIAPinInfo(data, idemiaAuthPinReference)
	if err != nil {
		return 0, err
	}
	if maxRetries != idemiaMaxPINRetries || tries > maxRetries {
		return 0, fail(codePINTriesLow)
	}
	return tries, nil
}

type idemiaTLV struct {
	tag   []byte
	value []byte
}

func parseIDEMIATLV(data []byte) ([]idemiaTLV, error) {
	var out []idemiaTLV
	seen := make(map[string]bool)
	for len(data) > 0 {
		if len(data) < 2 {
			return nil, fail(codeInternal)
		}
		start := 0
		if data[0]&0x1F == 0x1F {
			start = 1
			for {
				if start >= len(data) || start > 4 {
					return nil, fail(codeInternal)
				}
				b := data[start]
				start++
				if b&0x80 == 0 {
					break
				}
			}
		} else {
			start = 1
		}
		if start >= len(data) {
			return nil, fail(codeInternal)
		}
		tag := append([]byte(nil), data[:start]...)
		lengthByte := data[start]
		pos := start + 1
		var length int
		switch {
		case lengthByte < 0x80:
			length = int(lengthByte)
		case lengthByte == 0x80 || lengthByte > 0x82:
			return nil, fail(codeInternal)
		default:
			n := int(lengthByte & 0x7F)
			if pos+n > len(data) || data[pos] == 0 {
				return nil, fail(codeInternal)
			}
			for i := 0; i < n; i++ {
				length = length<<8 | int(data[pos+i])
			}
			if length < 0x80 {
				return nil, fail(codeInternal)
			}
			pos += n
		}
		if length < 0 || pos+length > len(data) {
			return nil, fail(codeInternal)
		}
		key := string(tag)
		if seen[key] {
			return nil, fail(codeInternal)
		}
		seen[key] = true
		out = append(out, idemiaTLV{tag: tag, value: data[pos : pos+length]})
		data = data[pos+length:]
	}
	return out, nil
}

func idemiaTLVValue(items []idemiaTLV, tag []byte) ([]byte, bool) {
	for _, item := range items {
		if bytes.Equal(item.tag, tag) {
			return item.value, true
		}
	}
	return nil, false
}

func parseIDEMIAPinInfo(data []byte, pinReference byte) (int, int, error) {
	top, err := parseIDEMIATLV(data)
	if err != nil {
		return 0, 0, err
	}
	outer, ok := idemiaTLVValue(top, []byte{0x70})
	if !ok {
		return 0, 0, fail(codeInternal)
	}
	level1, err := parseIDEMIATLV(outer)
	if err != nil {
		return 0, 0, err
	}
	infoTag := []byte{0xBF, 0x81, pinReference & 0x0F}
	bfValue, ok := idemiaTLVValue(level1, infoTag)
	if !ok {
		return 0, 0, fail(codeInternal)
	}
	level2, err := parseIDEMIATLV(bfValue)
	if err != nil {
		return 0, 0, err
	}
	a0Value, ok := idemiaTLVValue(level2, []byte{0xA0})
	if !ok {
		return 0, 0, fail(codeInternal)
	}
	info, err := parseIDEMIATLV(a0Value)
	if err != nil {
		return 0, 0, err
	}
	maxValue, ok := idemiaTLVValue(info, []byte{0x9A})
	if !ok || len(maxValue) != 1 {
		return 0, 0, fail(codeInternal)
	}
	triesValue, ok := idemiaTLVValue(info, []byte{0x9B})
	if !ok || len(triesValue) != 1 {
		return 0, 0, fail(codeInternal)
	}
	return int(maxValue[0]), int(triesValue[0]), nil
}

func (p idemiaProfile) verifyPIN(tr cardTransport, pin []byte) error {
	// Validate the argument before any card access.
	if len(pin) < 4 || len(pin) > 12 {
		return fail(codeBadRequest)
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return fail(codeBadRequest)
		}
	}
	// EIDIDEMIA.cpp:66-68: select ADF1, then select the ECDSA authentication
	// security environment for DEFAULT_AUTH_KEY_ID (0x81).
	if _, err := idemiaCommand(tr, selectAIDAPDU(idemiaADF1AID())); err != nil {
		return err
	}
	if _, err := idemiaCommand(tr, selectSecurityEnvAPDU(0xA4, idemiaECDSAAlgorithm, idemiaAuthKeyID)); err != nil {
		return err
	}
	apdu := verifyPINAPDU(idemiaAuthPinReference, pin)
	defer clearBytes(apdu)
	_, err := idemiaCommandWithMode(tr, apdu, true)
	return err
}

func (p idemiaProfile) signAuth(tr cardTransport, digest []byte) ([]byte, error) {
	if len(digest) != 48 {
		return nil, fail(codeBadRequest)
	}
	// EIDIDEMIA.cpp:72-88: INTERNAL AUTHENTICATE with the 48-byte ES384 hash.
	data, err := idemiaCommand(tr, internalAuthAPDU(digest))
	if err != nil {
		return nil, err
	}
	if len(data) == 96 {
		return append([]byte(nil), data...), nil
	}
	rs, err := derToRS(data)
	if err != nil {
		return nil, fail(codeInternal)
	}
	return rs, nil
}

var errInvalidDERSignature = errors.New("invalid DER signature")

func parseDERLength(data []byte) (length int, used int, err error) {
	if len(data) == 0 {
		return 0, 0, errInvalidDERSignature
	}
	b := data[0]
	if b < 0x80 {
		return int(b), 1, nil
	}
	if b == 0x80 {
		return 0, 0, errInvalidDERSignature
	}
	n := int(b & 0x7F)
	if n > 4 || len(data) < 1+n || data[1] == 0 {
		return 0, 0, errInvalidDERSignature
	}
	for i := 0; i < n; i++ {
		length = length<<8 | int(data[1+i])
		if length > 1<<20 {
			return 0, 0, errInvalidDERSignature
		}
	}
	if length < 0x80 {
		return 0, 0, errInvalidDERSignature
	}
	return length, 1 + n, nil
}

func parseDERInteger(data []byte) (*big.Int, int, error) {
	if len(data) < 3 || data[0] != 0x02 {
		return nil, 0, errInvalidDERSignature
	}
	length, lenBytes, err := parseDERLength(data[1:])
	if err != nil {
		return nil, 0, err
	}
	pos := 1 + lenBytes
	if length < 1 || pos+length > len(data) {
		return nil, 0, errInvalidDERSignature
	}
	value := data[pos : pos+length]
	if value[0]&0x80 != 0 {
		return nil, 0, errInvalidDERSignature
	}
	if len(value) > 1 && value[0] == 0 && value[1]&0x80 == 0 {
		return nil, 0, errInvalidDERSignature
	}
	return new(big.Int).SetBytes(value), pos + length, nil
}

// derToRS parses exactly one DER ECDSA-Sig-Value and returns the fixed-width
// 96-byte r||s encoding for ES384.
func derToRS(der []byte) ([]byte, error) {
	if len(der) < 2 || der[0] != 0x30 {
		return nil, errInvalidDERSignature
	}
	seqLen, lenBytes, err := parseDERLength(der[1:])
	if err != nil {
		return nil, err
	}
	used := 1 + lenBytes
	if used+seqLen != len(der) {
		return nil, errInvalidDERSignature
	}
	body := der[used:]
	r, n, err := parseDERInteger(body)
	if err != nil {
		return nil, err
	}
	s, m, err := parseDERInteger(body[n:])
	if err != nil {
		return nil, err
	}
	if n+m != len(body) {
		return nil, errInvalidDERSignature
	}
	order := elliptic.P384().Params().N
	if r.Sign() <= 0 || s.Sign() <= 0 || r.Cmp(order) >= 0 || s.Cmp(order) >= 0 {
		return nil, errInvalidDERSignature
	}
	if r.BitLen() > 384 || s.BitLen() > 384 {
		return nil, errInvalidDERSignature
	}
	rs := make([]byte, 96)
	r.FillBytes(rs[:48])
	s.FillBytes(rs[48:])
	return rs, nil
}
