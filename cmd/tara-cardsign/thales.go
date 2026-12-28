package main

import "bytes"

// EstEID Thales profile, ported from RIA libelectronic-id at commit
// 97cb1344101ddb3d2f40752f200bde3e48e2486c:
//   src/electronic-ids/pcsc/EIDThales.cpp, EIDThales.hpp, EstEIDThales.hpp,
//   PcscElectronicID.hpp, pcsc-common.hpp,
//   src/electronic-id.cpp (ATR table), src/electronic-ids/TLV.hpp,
//   lib/libpcsc-cpp/include/pcsc-cpp/pcsc-cpp.hpp and src/SmartCard.cpp.
// The MIT notice is retained in cmd/tara-cardsign/NOTICE.
//
// The strict BER-TLV parser (parseIDEMIATLV, idemiaTLVValue) and the DER
// signature normaliser (derToRS) are shared with the IDEMIA profile.

const (
	thalesAuthPinReference = 0x81 // EstEIDThales.hpp:23
	thalesAuthKeyReference = 0x01 // EIDThales.hpp:42 (AUTH_KEY_REFERENCE)
	thalesECDSAAlgo        = 0x04 // EIDThales.cpp:31 (ECDSA_ALGO)
	thalesSHA384Algo       = 0x50 // EIDThales.cpp:87-90 (signatureAlgo |= 0x50)
	thalesSignEnv          = 0xB6 // EIDThales.cpp:101 (selectSecurityEnv env)
	thalesPINPadChar       = 0x00 // EIDThales.cpp:30 (PIN_PADDING_CHAR)
	thalesPINLength        = 12   // PcscElectronicID.hpp:20 (authPinMinMaxLength {4, 12})
	thalesMaxCertBytes     = 64 * 1024
	thalesMaxResponseBytes = 0xFFFF        // SmartCard.cpp:266
	thalesMaxHops          = 65535/256 + 1 // SmartCard.cpp:257-258
)

// thalesATR is the exact EstEID Thales v1.0 ATR from the pinned libelectronic-id
// reference table (electronic-id.cpp:45-48).
func thalesATR() []byte {
	return []byte{0x3b, 0xff, 0x96, 0x00, 0x00, 0x80, 0x31, 0xfe, 0x43, 0x80, 0x31, 0xb8, 0x53,
		0x65, 0x49, 0x44, 0x64, 0xb0, 0x85, 0x05, 0x10, 0x12, 0x23, 0x3f, 0x1d}
}

// thalesMainAID is SELECT_MAIN_AID from EIDThales.cpp:33-34.
func thalesMainAID() []byte {
	return []byte{0xa0, 0x00, 0x00, 0x00, 0x63, 0x50, 0x4b, 0x43, 0x53, 0x2d, 0x31, 0x35}
}

// thalesAuthCertPath is the EstEID authentication certificate EF path from
// EstEIDThales.hpp:19-22.
func thalesAuthCertPath() []byte {
	return []byte{0xAD, 0xF1, 0x34, 0x11}
}

type thalesProfile struct{}

func newThalesProfile() cardProfile { return thalesProfile{} }

func (thalesProfile) matchesATR(atr []byte) bool {
	return bytes.Equal(atr, thalesATR())
}

// thalesSelectEFAPDU builds CommandApdu::selectEF (pcsc-cpp.hpp:192-195):
// P2 is 0x04 and Le is 0x00, so the card returns the FCI with the file length.
func thalesSelectEFAPDU(p1 byte, path []byte) []byte {
	apdu := []byte{0x00, 0xA4, p1, 0x04, byte(len(path))}
	apdu = append(apdu, path...)
	return append(apdu, 0x00)
}

// thalesGetDataAPDU builds the protocol-dependent GET DATA command of
// EIDThales.cpp:53-55 for the PIN reference given: the T=1 form is case 4 with
// Le=0x00 (EIDThales.cpp:54) and the T=0 form omits Le (EIDThales.cpp:55).
func thalesGetDataAPDU(pinReference byte, proto cardProtocol) []byte {
	apdu := []byte{0x00, 0xCB, 0x00, 0xFF, 0x05, 0xA0, 0x03, 0x83, 0x01, pinReference}
	if proto == cardProtocolT0 {
		return apdu
	}
	return append(apdu, 0x00)
}

// thalesComputeSignatureAPDU builds COMPUTE SIGNATURE from EIDThales.cpp:103-106:
// data is TLV 0x90 || len(hash) || hash.
func thalesComputeSignatureAPDU(digest []byte) []byte {
	apdu := []byte{0x00, 0x2A, 0x90, 0xA0, byte(len(digest) + 2), 0x90, byte(len(digest))}
	return append(apdu, digest...)
}

// thalesGetSignatureAPDU is GET SIGNATURE from EIDThales.cpp:117.
func thalesGetSignatureAPDU() []byte {
	return []byte{0x00, 0x2A, 0x9E, 0x9A, 0x00}
}

// apduWithLe mirrors CommandApdu(const CommandApdu&, byte le) from
// pcsc-cpp.hpp:149-154: it replaces or appends the Le byte for the APDU case.
func apduWithLe(apdu []byte, le byte) []byte {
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

func thalesTransmitRaw(tr cardTransport, cmd []byte) ([]byte, uint16, error) {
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

// thalesSendOnce mirrors transmitOnce in SmartCard.cpp:246-252: a 6Cxx answer
// is retried once with the corrected Le.
func thalesSendOnce(tr cardTransport, cmd []byte) ([]byte, uint16, error) {
	data, sw, err := thalesTransmitRaw(tr, cmd)
	if err != nil {
		return nil, 0, err
	}
	if sw>>8 != 0x6C {
		return data, sw, nil
	}
	return thalesTransmitRaw(tr, apduWithLe(cmd, byte(sw)))
}

// thalesExchange mirrors SmartCard::Session::transmit (SmartCard.cpp:244-292):
// a 6Cxx answer retries with the corrected Le and a 61xx answer chains GET
// RESPONSE commands (pcsc-cpp.hpp:261-264, SmartCard.cpp:255-274). VERIFY does
// not use this helper, because a retry would repeat the PIN verification.
func thalesExchange(tr cardTransport, apdu []byte) ([]byte, uint16, error) {
	if tr == nil {
		return nil, 0, fail(codeInternal)
	}
	data, sw, err := thalesSendOnce(tr, apdu)
	if err != nil {
		return nil, 0, err
	}
	for hops := 0; sw>>8 == 0x61; hops++ {
		if hops >= thalesMaxHops {
			return nil, 0, fail(codeInternal)
		}
		chunk, nextSW, err := thalesSendOnce(tr, []byte{0x00, 0xC0, 0x00, 0x00, byte(sw)})
		if err != nil {
			return nil, 0, err
		}
		if len(chunk) == 0 && nextSW>>8 == 0x61 {
			return nil, 0, fail(codeInternal)
		}
		if len(data)+len(chunk) > thalesMaxResponseBytes {
			return nil, 0, fail(codeInternal)
		}
		data = append(data, chunk...)
		sw = nextSW
	}
	return data, sw, nil
}

func thalesCommandOK(tr cardTransport, apdu []byte) ([]byte, error) {
	data, sw, err := thalesExchange(tr, apdu)
	if err != nil {
		return nil, err
	}
	if sw != 0x9000 {
		return nil, fail(codeInternal)
	}
	return data, nil
}

func (thalesProfile) selectApplication(tr cardTransport) error {
	// EIDThales.cpp:43-46 calls selectMain with SELECT_MAIN_AID (EIDThales.cpp:33-34);
	// CommandApdu::select uses P1=0x04 and P2=0x0C (pcsc-cpp.hpp:182-185).
	_, err := thalesCommandOK(tr, selectAIDAPDU(thalesMainAID()))
	return err
}

func thalesCertLength(fci []byte) (int, error) {
	// pcsc-common.hpp:61-69: TLV(response.data).find(0x62), then 0x80 or 0x81,
	// whose value must be exactly two bytes.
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
	if !ok || len(size) != 2 {
		return 0, fail(codeInternal)
	}
	return int(size[0])<<8 | int(size[1]), nil
}

func (thalesProfile) authCertificate(tr cardTransport) ([]byte, error) {
	// EIDThales.cpp:43-48 selects SELECT_MAIN_AID and then reads authCertFile
	// (EstEIDThales.hpp:19-22). pcsc-common.hpp:53-70 takes the length from
	// the FCI and reads the file with READ BINARY at Le=0x00 (pcsc-common.hpp:28-51).
	fci, err := thalesCommandOK(tr, thalesSelectEFAPDU(0x08, thalesAuthCertPath()))
	if err != nil {
		return nil, err
	}
	length, err := thalesCertLength(fci)
	if err != nil {
		return nil, err
	}
	if length <= 0 || length > thalesMaxCertBytes {
		return nil, fail(codeInternal)
	}
	cert := make([]byte, 0, length)
	for offset := 0; offset < length; {
		data, sw, err := thalesExchange(tr, readBinaryAPDU(offset, 0x00))
		if err != nil {
			return nil, err
		}
		if sw != 0x9000 {
			return nil, fail(codeInternal)
		}
		if len(data) == 0 || offset+len(data) > length {
			return nil, fail(codeInternal)
		}
		cert = append(cert, data...)
		offset += len(data)
	}
	return cert, nil
}

func (thalesProfile) pinRetries(tr cardTransport) (int, error) {
	// EstEIDThales.hpp:24-28 and EIDThales.cpp:50-66 query the PIN1 retry
	// counter with GET DATA; EIDThales.cpp:53-55 omits Le on T=0 and sends
	// Le=0x00 on T=1.
	data, sw, err := thalesExchange(tr, thalesGetDataAPDU(thalesAuthPinReference, transportCardProtocol(tr)))
	if err != nil {
		return 0, err
	}
	if sw != 0x9000 {
		return 0, fail(codeInternal)
	}
	// EIDThales.cpp:60-62: find 0xA0, then 0xDF21 for the remaining retries and
	// the optional 0xDF2F flag.
	counts, err := parseIDEMIATLV(data)
	if err != nil {
		return 0, err
	}
	info, ok := idemiaTLVValue(counts, []byte{0xA0})
	if !ok {
		return 0, fail(codeInternal)
	}
	fields, err := parseIDEMIATLV(info)
	if err != nil {
		return 0, err
	}
	retries, ok := idemiaTLVValue(fields, []byte{0xDF, 0x21})
	// EIDThales.cpp:62 takes the first byte. A 2025 card answers with four
	// bytes; any other length is unknown.
	if !ok || len(retries) != 1 && len(retries) != 4 {
		return 0, fail(codeInternal)
	}
	if changed, ok := idemiaTLVValue(fields, []byte{0xDF, 0x2F}); ok {
		if len(changed) != 1 {
			return 0, fail(codeInternal)
		}
		// EstEIDThales.hpp:24-28 passes pinActive=false for the auth PIN1 and
		// EIDThales.cpp:60-62 treats DF2F=00 as an inactive PIN1.
		if changed[0] == 0 {
			return 0, fail(codePINTriesLow)
		}
	}
	return int(retries[0]), nil
}

// thalesVerifyStatus maps the VERIFY status words of pcsc-common.hpp:91-128.
func thalesVerifyStatus(sw uint16) error {
	switch {
	case sw == 0x9000:
		return nil
	case sw == 0x63C0, sw == 0x6983, sw == 0x6984:
		return fail(codePINTriesLow)
	case sw&0xFF00 == 0x6300:
		return fail(codeWrongPIN)
	default:
		return fail(codeInternal)
	}
}

func (thalesProfile) verifyPIN(tr cardTransport, pin []byte) error {
	// Validate the argument before any card access (PcscElectronicID.hpp:20).
	if len(pin) < 4 || len(pin) > 12 {
		return fail(codeBadRequest)
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return fail(codeBadRequest)
		}
	}
	if tr == nil {
		return fail(codeInternal)
	}
	// EIDThales.cpp:99 verifies PIN1 before selecting the signature security
	// environment. CommandApdu::verify (pcsc-cpp.hpp:223-238) pads the PIN to
	// 12 bytes with PIN_PADDING_CHAR (EIDThales.cpp:30).
	padded := bytes.Repeat([]byte{thalesPINPadChar}, thalesPINLength)
	copy(padded, pin)
	defer clearBytes(padded)
	apdu := []byte{0x00, 0x20, 0x00, thalesAuthPinReference, byte(thalesPINLength)}
	apdu = append(apdu, padded...)
	defer clearBytes(apdu)
	// VERIFY is transmitted once and never retried: a 6Cxx answer must not
	// turn into a second PIN attempt or leave a retry copy of the PIN.
	data, sw, err := thalesTransmitRaw(tr, apdu)
	if err != nil {
		return err
	}
	if len(data) != 0 {
		return fail(codeInternal)
	}
	return thalesVerifyStatus(sw)
}

func (thalesProfile) signAuth(tr cardTransport, digest []byte) ([]byte, error) {
	if len(digest) != 48 {
		return nil, fail(codeBadRequest)
	}
	// EIDThales.cpp:100-101 selects the COMPUTE SIGNATURE security environment
	// (0xB6) with ECDSA_ALGO|SHA384 (EIDThales.cpp:31,87-90) and AUTH_KEY_REFERENCE
	// (EIDThales.hpp:42); pcsc-common.hpp:131-141 builds the MSE APDU.
	signatureAlgo := byte(thalesECDSAAlgo | thalesSHA384Algo)
	if _, err := thalesCommandOK(tr, selectSecurityEnvAPDU(thalesSignEnv, signatureAlgo, thalesAuthKeyReference)); err != nil {
		return nil, err
	}
	// EIDThales.cpp:103-115: COMPUTE SIGNATURE, then GET SIGNATURE (line 117).
	if _, err := thalesCommandOK(tr, thalesComputeSignatureAPDU(digest)); err != nil {
		return nil, err
	}
	sig, err := thalesCommandOK(tr, thalesGetSignatureAPDU())
	if err != nil {
		return nil, err
	}
	if len(sig) == 96 {
		return append([]byte(nil), sig...), nil
	}
	rs, err := derToRS(sig)
	if err != nil {
		return nil, fail(codeInternal)
	}
	return rs, nil
}
