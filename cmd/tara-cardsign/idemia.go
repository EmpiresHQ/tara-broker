package main

import (
	"bytes"
	"crypto/elliptic"
	"errors"
	"math/big"
)

// IDEMIA EstEID profile, ported from RIA libelectronic-id at commit
// 97cb1344101ddb3d2f40752f200bde3e48e2486c:
//   src/electronic-ids/pcsc/EIDIDEMIA.cpp, EIDIDEMIA.hpp,
//   EstEIDIDEMIA.hpp, PcscElectronicID.hpp, pcsc-common.hpp,
//   src/electronic-id.cpp (ATR table), src/electronic-ids/TLV.hpp,
//   lib/libpcsc-cpp/include/pcsc-cpp/pcsc-cpp.hpp and
//   lib/libpcsc-cpp/src/SmartCard.cpp.
// The MIT notice is retained in cmd/tara-cardsign/NOTICE.

const (
	idemiaAuthPinReference  = 0x01 // EIDIDEMIA.cpp:17 (AUTH_PIN_REFERENCE)
	idemiaAuthKeyID         = 0x81 // EIDIDEMIA.cpp:19 (DEFAULT_AUTH_KEY_ID)
	idemiaSecurityEnv       = 0xA4 // EIDIDEMIA.cpp:68 (selectSecurityEnv env)
	idemiaECDSAAlgorithm    = 0x04 // EIDIDEMIA.cpp:68 (ECDSA security environment)
	idemiaPINPaddingChar    = 0xFF // EIDIDEMIA.cpp:16 (PIN_PADDING_CHAR)
	idemiaPINLength         = 12   // PcscElectronicID.hpp:20 (authPinMinMaxLength {4, 12})
	idemiaReadBlock         = 0xC0 // EIDIDEMIA.cpp:54-55 (readFile block length)
	idemiaMaxPINRetries     = 3
	idemiaMaxCertBytes      = 64 * 1024
	idemiaMaxResponseBytes  = 0xFFFF        // SmartCard.cpp:266
	idemiaMaxResponseHops   = 65535/256 + 1 // SmartCard.cpp:257-258
	idemiaCertificateLength = 2             // pcsc-common.hpp:66-68
)

// idemiaATRs are the two EstEID IDEMIA ATRs from the pinned libelectronic-id
// table (electronic-id.cpp:37-44), both mapping to EstEIDIDEMIAV1.
func idemiaATRs() [][]byte {
	return [][]byte{
		{0x3B, 0xDB, 0x96, 0x00, 0x80, 0xB1, 0xFE, 0x45, 0x1F, 0x83,
			0x00, 0x12, 0x23, 0x3F, 0x53, 0x65, 0x49, 0x44, 0x0F, 0x90, 0x00, 0xF1},
		{0x3B, 0xDC, 0x96, 0x00, 0x80, 0xB1, 0xFE, 0x45, 0x1F, 0x83, 0x00, 0x12,
			0x23, 0x3F, 0x54, 0x65, 0x49, 0x44, 0x32, 0x0F, 0x90, 0x00, 0xC3},
	}
}

// idemiaATR returns the EstEID Idemia Cosmo 8.1/8.2 ATR
// (electronic-id.cpp:37-40).
func idemiaATR() []byte {
	return append([]byte(nil), idemiaATRs()[0]...)
}

// idemiaMainAID is MAIN_AID from EIDIDEMIA.cpp:22-24.
func idemiaMainAID() []byte {
	return []byte{0xA0, 0x00, 0x00, 0x00, 0x77, 0x01, 0x08, 0x00, 0x07,
		0x00, 0x00, 0xFE, 0x00, 0x00, 0x01, 0x00}
}

// idemiaADF1AID is ADF1_AID from EIDIDEMIA.cpp:25-26.
func idemiaADF1AID() []byte {
	return []byte{0xE8, 0x28, 0xBD, 0x08, 0x0F, 0xF2, 0x50, 0x4F, 0x54, 0x20, 0x41, 0x57, 0x50}
}

// idemiaAuthCertPath is the authentication certificate path from
// EIDIDEMIA.cpp:30 (AUTH_CERT).
func idemiaAuthCertPath() []byte {
	return []byte{0xAD, 0xF1, 0x34, 0x01}
}

type idemiaProfile struct{}

func newIDEMIAProfile() cardProfile { return idemiaProfile{} }

func (idemiaProfile) matchesATR(atr []byte) bool {
	for _, candidate := range idemiaATRs() {
		if bytes.Equal(atr, candidate) {
			return true
		}
	}
	return false
}

// selectAIDAPDU builds CommandApdu::select (pcsc-cpp.hpp:182-185):
// P1=0x04, P2=0x0C and Lc followed by the AID.
func selectAIDAPDU(aid []byte) []byte {
	apdu := []byte{0x00, 0xA4, 0x04, 0x0C, byte(len(aid))}
	return append(apdu, aid...)
}

// selectEFAPDU builds CommandApdu::selectEF (pcsc-cpp.hpp:192-195):
// P2=0x04 and Le=0x00, so the card returns the FCI with the file length.
// EIDIDEMIA.cpp:30 builds AUTH_CERT with selectEF(0x09, {AD F1 34 01}).
func selectEFAPDU(p1 byte, path []byte) []byte {
	apdu := []byte{0x00, 0xA4, p1, 0x04, byte(len(path))}
	apdu = append(apdu, path...)
	return append(apdu, 0x00)
}

// readBinaryAPDU builds CommandApdu::readBinary (pcsc-cpp.hpp:208-211).
func readBinaryAPDU(offset int, le byte) []byte {
	return []byte{0x00, 0xB0, byte(offset >> 8), byte(offset), le}
}

// getDataOddAPDU builds the exact GET DATA ODD command from
// EIDIDEMIA.cpp:151-152 (Case 4 with Le=0).
func getDataOddAPDU(pinReference byte) []byte {
	ref := pinReference & 0x0F
	return []byte{0x00, 0xCB, 0x3F, 0xFF, 0x0A,
		0x4D, 0x08, 0x70, 0x06, 0xBF, 0x81, ref, 0x02, 0xA0, 0x80, 0x00}
}

// selectSecurityEnvAPDU builds the MSE:SET command from
// pcsc-common.hpp:131-137, called by EIDIDEMIA.cpp:68 with env=0xA4,
// signatureAlgo=0x04 and keyReference=0x81.
func selectSecurityEnvAPDU(p2, algorithm, keyID byte) []byte {
	return []byte{0x00, 0x22, 0x41, p2, 0x06,
		0x80, 0x01, algorithm, 0x84, 0x01, keyID}
}

// verifyPINAPDU builds CommandApdu::verify (pcsc-cpp.hpp:223-238) with the
// 12-byte maximum from PcscElectronicID.hpp:20 and padding byte 0xFF from
// EIDIDEMIA.cpp:16, called by EIDIDEMIA.cpp:70 with AUTH_PIN_REFERENCE 0x01.
func verifyPINAPDU(pinReference byte, pin []byte) []byte {
	padded := bytes.Repeat([]byte{idemiaPINPaddingChar}, idemiaPINLength)
	copy(padded, pin)
	apdu := []byte{0x00, 0x20, 0x00, pinReference, byte(idemiaPINLength)}
	apdu = append(apdu, padded...)
	clearBytes(padded)
	return apdu
}

// internalAuthAPDU builds INTERNAL AUTHENTICATE from EIDIDEMIA.cpp:72-79
// (Case 4: 48-byte hash data followed by Le=0).
func internalAuthAPDU(hash []byte) []byte {
	apdu := []byte{0x00, 0x88, 0x00, 0x00, byte(len(hash))}
	apdu = append(apdu, hash...)
	return append(apdu, 0x00)
}

func idemiaTransmitRaw(tr cardTransport, cmd []byte) ([]byte, uint16, error) {
	if tr == nil {
		return nil, 0, fail(codeInternal)
	}
	rsp, err := tr.Transmit(cmd)
	if err != nil {
		return nil, 0, err
	}
	if len(rsp) < 2 {
		return nil, 0, fail(codeInternal)
	}
	sw := uint16(rsp[len(rsp)-2])<<8 | uint16(rsp[len(rsp)-1])
	return append([]byte(nil), rsp[:len(rsp)-2]...), sw, nil
}

// idemiaAPDUWithLe mirrors CommandApdu(const CommandApdu&, byte le) from
// pcsc-cpp.hpp:149-154: it replaces or appends the Le byte for the APDU case.
func idemiaAPDUWithLe(apdu []byte, le byte) []byte {
	pos := 4
	if len(apdu) > 5 {
		pos = 5 + int(apdu[4])
	}
	out := append([]byte(nil), apdu...)
	for len(out) <= pos {
		out = append(out, 0x00)
	}
	out[pos] = le
	return out
}

// idemiaSendOnce mirrors transmitOnce in SmartCard.cpp:246-252: a 6Cxx answer
// is retried once with the corrected Le.
func idemiaSendOnce(tr cardTransport, cmd []byte) ([]byte, uint16, error) {
	data, sw, err := idemiaTransmitRaw(tr, cmd)
	if err != nil {
		return nil, 0, err
	}
	if sw>>8 != 0x6C {
		return data, sw, nil
	}
	return idemiaTransmitRaw(tr, idemiaAPDUWithLe(cmd, byte(sw)))
}

// idemiaExchange mirrors SmartCard::Session::transmit (SmartCard.cpp:244-292):
// a 6Cxx answer retries with the corrected Le and a 61xx answer chains GET
// RESPONSE commands (pcsc-cpp.hpp:261-264, SmartCard.cpp:255-274).
func idemiaExchange(tr cardTransport, apdu []byte) ([]byte, uint16, error) {
	if tr == nil {
		return nil, 0, fail(codeInternal)
	}
	data, sw, err := idemiaSendOnce(tr, apdu)
	if err != nil {
		return nil, 0, err
	}
	for hops := 0; sw>>8 == 0x61; hops++ {
		if hops >= idemiaMaxResponseHops {
			return nil, 0, fail(codeInternal)
		}
		chunk, nextSW, err := idemiaSendOnce(tr, []byte{0x00, 0xC0, 0x00, 0x00, byte(sw)})
		if err != nil {
			return nil, 0, err
		}
		if len(chunk) == 0 && nextSW>>8 == 0x61 {
			return nil, 0, fail(codeInternal)
		}
		if len(data)+len(chunk) > idemiaMaxResponseBytes {
			return nil, 0, fail(codeInternal)
		}
		data = append(data, chunk...)
		sw = nextSW
	}
	return data, sw, nil
}

// idemiaCommandOK sends one command through the shared transmit semantics and
// requires the exact 9000 status used by selectFile, selectSecurityEnv and
// pinRetriesLeft (pcsc-common.hpp:19-26, 131-141; EIDIDEMIA.cpp:153-156).
func idemiaCommandOK(tr cardTransport, apdu []byte) ([]byte, error) {
	data, sw, err := idemiaExchange(tr, apdu)
	if err != nil {
		return nil, err
	}
	if sw != 0x9000 {
		return nil, fail(codeInternal)
	}
	return data, nil
}

// idemiaStatusError maps the VERIFY status words of pcsc-common.hpp:91-128.
func idemiaStatusError(sw uint16) error {
	switch {
	case sw == 0x9000:
		return nil
	case sw == 0x63C0, sw == 0x6983, sw == 0x6984:
		return fail(codePINTriesLow)
	case sw&0xFFF0 == 0x63C0:
		return fail(codeWrongPIN)
	default:
		return fail(codeInternal)
	}
}

func (p idemiaProfile) selectApplication(tr cardTransport) error {
	// EIDIDEMIA.cpp:35-38 calls selectMain with MAIN_AID (lines 22-24);
	// selectFile (pcsc-common.hpp:19-26) requires a 9000 response.
	_, err := idemiaCommandOK(tr, selectAIDAPDU(idemiaMainAID()))
	return err
}

// idemiaCertLength extracts the two-byte certificate length from the select
// response FCI (pcsc-common.hpp:61-69).
func idemiaCertLength(fci []byte) (int, error) {
	top, err := parseIDEMIATLV(fci)
	if err != nil {
		return 0, err
	}
	fciValue, ok := idemiaTLVValue(top, []byte{0x62})
	if !ok {
		return 0, fail(codeInternal)
	}
	fields, err := parseIDEMIATLV(fciValue)
	if err != nil {
		return 0, err
	}
	size, ok := idemiaTLVValue(fields, []byte{0x80})
	if !ok {
		size, ok = idemiaTLVValue(fields, []byte{0x81})
	}
	if !ok || len(size) != idemiaCertificateLength {
		return 0, fail(codeInternal)
	}
	return int(size[0])<<8 | int(size[1]), nil
}

func (p idemiaProfile) authCertificate(tr cardTransport) ([]byte, error) {
	// EIDIDEMIA.cpp:50-55: getCertificateImpl selected main (done by
	// selectApplication) and readFile(session, AUTH_CERT, 0xC0) from
	// EIDIDEMIA.cpp:30. readFile (pcsc-common.hpp:53-70) selects the EF with
	// FCI, takes the length from tag 0x62 and reads exactly that many bytes;
	// a missing or malformed FCI is rejected before any certificate read.
	fci, err := idemiaCommandOK(tr, selectEFAPDU(0x09, idemiaAuthCertPath()))
	if err != nil {
		return nil, err
	}
	length, err := idemiaCertLength(fci)
	if err != nil {
		return nil, err
	}
	if length <= 0 || length > idemiaMaxCertBytes {
		return nil, fail(codeInternal)
	}
	cert := make([]byte, 0, length)
	for offset := 0; offset < length; {
		chunkLen := length - offset
		if chunkLen > idemiaReadBlock {
			chunkLen = idemiaReadBlock
		}
		data, sw, err := idemiaExchange(tr, readBinaryAPDU(offset, byte(chunkLen)))
		if err != nil {
			return nil, err
		}
		if sw != 0x9000 || len(data) != chunkLen {
			return nil, fail(codeInternal)
		}
		cert = append(cert, data...)
		offset += len(data)
	}
	return cert, nil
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

func (p idemiaProfile) pinRetries(tr cardTransport) (int, error) {
	// EIDIDEMIA.cpp:91-95 and 147-163: selectMain, then GET DATA ODD
	// (lines 151-152) and parse 70 -> BF81<ref> -> A0 -> 9A/9B (line 157-159).
	if _, err := idemiaCommandOK(tr, selectAIDAPDU(idemiaMainAID())); err != nil {
		return 0, err
	}
	data, err := idemiaCommandOK(tr, getDataOddAPDU(idemiaAuthPinReference))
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

func (p idemiaProfile) verifyPIN(tr cardTransport, pin []byte) error {
	// Validate the argument before any card access (PcscElectronicID.hpp:20).
	if len(pin) < 4 || len(pin) > 12 {
		return fail(codeBadRequest)
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return fail(codeBadRequest)
		}
	}
	// EIDIDEMIA.cpp:66-70: select ADF1 (lines 25-26), select the ECDSA
	// authentication security environment for DEFAULT_AUTH_KEY_ID 0x81
	// (pcsc-common.hpp:131-137), then verify PIN1 with AUTH_PIN_REFERENCE 0x01.
	if _, err := idemiaCommandOK(tr, selectAIDAPDU(idemiaADF1AID())); err != nil {
		return err
	}
	if _, err := idemiaCommandOK(tr, selectSecurityEnvAPDU(idemiaSecurityEnv, idemiaECDSAAlgorithm, idemiaAuthKeyID)); err != nil {
		return err
	}
	apdu := verifyPINAPDU(idemiaAuthPinReference, pin)
	defer clearBytes(apdu)
	// VERIFY is transmitted once and never retried: SmartCard.cpp's 6Cxx and
	// GET RESPONSE handling must not turn into a second PIN verification.
	data, sw, err := idemiaTransmitRaw(tr, apdu)
	if err != nil {
		return err
	}
	if len(data) != 0 {
		return fail(codeInternal)
	}
	return idemiaStatusError(sw)
}

func (p idemiaProfile) signAuth(tr cardTransport, digest []byte) ([]byte, error) {
	if len(digest) != 48 {
		return nil, fail(codeBadRequest)
	}
	// EIDIDEMIA.cpp:72-88: INTERNAL AUTHENTICATE with the 48-byte ES384 hash;
	// status 0x67 (WRONG_LENGTH) is an error, and only 9000 carries a proof.
	data, sw, err := idemiaExchange(tr, internalAuthAPDU(digest))
	if err != nil {
		return nil, err
	}
	if sw != 0x9000 {
		return nil, fail(codeInternal)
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
