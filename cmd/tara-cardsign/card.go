package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math/big"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	codeNoReader        = "no_reader"
	codeNoCard          = "no_card"
	codeCardBusy        = "card_busy"
	codeUnsupportedCard = "unsupported_card"
	codeLockedByUs      = "locked_by_us"
	codePINTriesLow     = "pin_tries_low"
	codeWrongPIN        = "wrong_pin"
	codeCardRemoved     = "card_removed"
	codeBadRequest      = "bad_request"
	codeInternal        = "internal"
)

const maxRequestLine = 4096

type failure struct {
	code string
}

func (f *failure) Error() string {
	if f != nil && allowedCode(f.code) {
		return f.code
	}
	return codeInternal
}

func allowedCode(code string) bool {
	switch code {
	case codeNoReader, codeNoCard, codeCardBusy, codeUnsupportedCard,
		codeLockedByUs, codePINTriesLow, codeWrongPIN,
		codeCardRemoved, codeBadRequest, codeInternal:
		return true
	}
	return false
}

func fail(code string) error {
	if !allowedCode(code) {
		code = codeInternal
	}
	return &failure{code: code}
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	var f *failure
	if errors.As(err, &f) && allowedCode(f.code) {
		return f.code
	}
	return codeInternal
}

type signRequest struct {
	Origin  string
	Nonce   string
	Pin     []byte
	Version int
}

type cardTransport interface {
	ATR() ([]byte, error)
	BeginTransaction() error
	EndTransaction() error
	Transmit(apdu []byte) ([]byte, error)
	Close() error
}

// cardProtocol is the smart-card transport protocol negotiated by PC/SC.
type cardProtocol uint8

const (
	cardProtocolUnknown cardProtocol = iota
	cardProtocolT0
	cardProtocolT1
)

// protocolTransport is optional: a transport that knows the negotiated
// smart-card protocol reports it here (the PC/SC transport in main.go reports
// the connected card's ActiveProtocol). Transports that do not implement it
// keep the T=1 case-4 form of EIDThales.cpp:54.
type protocolTransport interface {
	transportProtocol() cardProtocol
}

func transportCardProtocol(tr cardTransport) cardProtocol {
	if p, ok := tr.(protocolTransport); ok {
		switch p.transportProtocol() {
		case cardProtocolT0:
			return cardProtocolT0
		case cardProtocolT1:
			return cardProtocolT1
		}
	}
	return cardProtocolT1
}

type openTransport func() (cardTransport, error)

type cardProfile interface {
	matchesATR(atr []byte) bool
	selectApplication(tr cardTransport) error
	authCertificate(tr cardTransport) ([]byte, error)
	pinRetries(tr cardTransport) (int, error)
	verifyPIN(tr cardTransport, pin []byte) error
	signAuth(tr cardTransport, digest []byte) ([]byte, error)
}

type helperDeps struct {
	open     openTransport
	profiles []cardProfile
	ops      *lockOps
}

func builtinProfiles() []cardProfile {
	return []cardProfile{newIDEMIAProfile(), newThalesProfile()}
}

func readRequestLine(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, fail(codeBadRequest)
	}
	br := bufio.NewReaderSize(r, maxRequestLine+2)
	line, err := br.ReadSlice('\n')
	if err != nil && err != io.EOF {
		return nil, fail(codeBadRequest)
	}
	if len(line) == 0 || len(line) > maxRequestLine {
		return nil, fail(codeBadRequest)
	}
	if err == nil {
		if _, extraErr := br.ReadByte(); extraErr != io.EOF {
			return nil, fail(codeBadRequest)
		}
	}
	if line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) == 0 || line[len(line)-1] == '\r' {
		return nil, fail(codeBadRequest)
	}
	return line, nil
}

func parseRequestLine(line []byte) (signRequest, error) {
	if !utf8.Valid(line) {
		return signRequest{}, fail(codeBadRequest)
	}
	req := signRequest{Version: 1}
	dec := json.NewDecoder(bytes.NewReader(line))
	tok, err := dec.Token()
	if err != nil {
		return signRequest{}, fail(codeBadRequest)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return signRequest{}, fail(codeBadRequest)
	}
	seen := make(map[string]bool, 4)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return signRequest{}, fail(codeBadRequest)
		}
		key, ok := tok.(string)
		if !ok || seen[key] {
			return signRequest{}, fail(codeBadRequest)
		}
		seen[key] = true
		switch key {
		case "origin":
			if err := dec.Decode(&req.Origin); err != nil {
				return signRequest{}, fail(codeBadRequest)
			}
		case "nonce":
			if err := dec.Decode(&req.Nonce); err != nil {
				return signRequest{}, fail(codeBadRequest)
			}
		case "pin":
			var text string
			if err := dec.Decode(&text); err != nil {
				return signRequest{}, fail(codeBadRequest)
			}
			req.Pin = []byte(text)
		case "version":
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return signRequest{}, fail(codeBadRequest)
			}
			v, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				return signRequest{}, fail(codeBadRequest)
			}
			req.Version = v
		default:
			return signRequest{}, fail(codeBadRequest)
		}
	}
	tok, err = dec.Token()
	if err != nil {
		return signRequest{}, fail(codeBadRequest)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return signRequest{}, fail(codeBadRequest)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return signRequest{}, fail(codeBadRequest)
	}
	return req, nil
}

func validOrigin(raw string) bool {
	if raw == "" || len(raw) > 2048 || !utf8.ValidString(raw) || !strings.HasPrefix(raw, "https://") {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	if strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	return true
}

func validNonce(nonce string) bool {
	if !utf8.ValidString(nonce) {
		return false
	}
	count := utf8.RuneCountInString(nonce)
	if count < 44 || count > 128 {
		return false
	}
	for _, r := range nonce {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validPIN(pin []byte) bool {
	if len(pin) < 4 || len(pin) > 12 {
		return false
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func validateRequest(req signRequest) error {
	if req.Version != 2 || !validOrigin(req.Origin) || !validNonce(req.Nonce) || !validPIN(req.Pin) {
		return fail(codeBadRequest)
	}
	return nil
}

func authDigest(origin, nonce string) [48]byte {
	originHash := sha512.Sum384([]byte(origin))
	nonceHash := sha512.Sum384([]byte(nonce))
	var joined [96]byte
	copy(joined[:48], originHash[:])
	copy(joined[48:], nonceHash[:])
	return sha512.Sum384(joined[:])
}

func parseP384Certificate(der []byte) (*ecdsa.PublicKey, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fail(codeUnsupportedCard)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P384() {
		return nil, fail(codeUnsupportedCard)
	}
	return pub, nil
}

func verifyES384(pub *ecdsa.PublicKey, digest, sig []byte) bool {
	if pub == nil || len(sig) != 96 {
		return false
	}
	r := new(big.Int).SetBytes(sig[:48])
	s := new(big.Int).SetBytes(sig[48:])
	if r.Sign() <= 0 || s.Sign() <= 0 {
		return false
	}
	return ecdsa.Verify(pub, digest, r, s)
}

// verifyCardSignature accepts the fixed-width r||s proof directly. When the
// raw interpretation does not verify a 96-byte DER proof, it normalizes and
// verifies the DER interpretation before rejecting the proof.
func verifyCardSignature(pub *ecdsa.PublicKey, digest, sig []byte) ([]byte, bool) {
	if verifyES384(pub, digest, sig) {
		return sig, true
	}
	if len(sig) == 96 {
		if rs, err := derToRS(sig); err == nil && verifyES384(pub, digest, rs) {
			return rs, true
		}
	}
	return nil, false
}

type successResponse struct {
	Certificate string `json:"certificate"`
	Signature   string `json:"signature"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeFailure(w io.Writer, code string) {
	if !allowedCode(code) {
		code = codeInternal
	}
	b, err := json.Marshal(errorResponse{Error: code})
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = w.Write(b)
}

func writeSuccess(w io.Writer, cert, sig []byte) error {
	b, err := json.Marshal(successResponse{
		Certificate: base64.StdEncoding.EncodeToString(cert),
		Signature:   base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func signWithCard(req signRequest, lockFile string, ops *lockOps, open openTransport, profiles []cardProfile) ([]byte, []byte, string) {
	pin := req.Pin
	defer clearBytes(pin)
	if open == nil {
		return nil, nil, codeInternal
	}
	tr, err := open()
	if err != nil {
		return nil, nil, codeOf(err)
	}
	if tr == nil {
		return nil, nil, codeInternal
	}
	txStarted := false
	closed := false
	defer func() {
		if txStarted {
			_ = tr.EndTransaction()
		}
		if !closed {
			_ = tr.Close()
		}
	}()

	if err := tr.BeginTransaction(); err != nil {
		return nil, nil, codeOf(err)
	}
	txStarted = true

	atr, err := tr.ATR()
	if err != nil {
		return nil, nil, codeOf(err)
	}
	var profile cardProfile
	for _, p := range profiles {
		if p == nil || !p.matchesATR(atr) {
			continue
		}
		if err := p.selectApplication(tr); err != nil {
			return nil, nil, codeOf(err)
		}
		profile = p
		break
	}
	if profile == nil {
		return nil, nil, codeUnsupportedCard
	}

	cert, err := profile.authCertificate(tr)
	if err != nil {
		return nil, nil, codeOf(err)
	}
	if len(cert) == 0 {
		return nil, nil, codeInternal
	}
	publicKey, err := parseP384Certificate(cert)
	if err != nil {
		return nil, nil, codeOf(err)
	}

	retries, err := profile.pinRetries(tr)
	if err != nil {
		if codeOf(err) == codeCardRemoved {
			return nil, nil, codeCardRemoved
		}
		return nil, nil, codePINTriesLow
	}
	if retries != 3 {
		return nil, nil, codePINTriesLow
	}

	if err := createLock(lockFile, ops); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, nil, codeLockedByUs
		}
		return nil, nil, codeInternal
	}

	if err := profile.verifyPIN(tr, pin); err != nil {
		clearBytes(pin)
		return nil, nil, codeOf(err)
	}
	clearBytes(pin)

	digest := authDigest(req.Origin, req.Nonce)
	sig, err := profile.signAuth(tr, digest[:])
	if err != nil {
		return nil, nil, codeOf(err)
	}
	verifiedSig, ok := verifyCardSignature(publicKey, digest[:], sig)
	if !ok {
		return nil, nil, codeInternal
	}
	sig = verifiedSig

	if err := tr.EndTransaction(); err != nil {
		txStarted = false
		closed = true
		_ = tr.Close()
		return nil, nil, codeOf(err)
	}
	txStarted = false
	if err := tr.Close(); err != nil {
		closed = true
		return nil, nil, codeOf(err)
	}
	closed = true
	if err := removeLock(lockFile, ops); err != nil {
		return nil, nil, codeInternal
	}
	return cert, sig, ""
}

func runHelper(args []string, stdin io.Reader, stdout, stderr io.Writer, deps helperDeps) int {
	fs := flag.NewFlagSet("tara-cardsign", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	protocol := fs.Bool("protocol", false, "report the helper protocol version")
	lockFile := fs.String("lock-file", "", "durable lock marker")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		writeFailure(stdout, codeBadRequest)
		return 1
	}
	if *protocol {
		if _, err := io.WriteString(stdout, "2\n"); err != nil {
			return 1
		}
		return 0
	}
	if *lockFile == "" {
		writeFailure(stdout, codeBadRequest)
		return 1
	}
	present, err := lockPresent(*lockFile, deps.ops)
	if err != nil {
		writeFailure(stdout, codeInternal)
		return 1
	}
	if present {
		writeFailure(stdout, codeLockedByUs)
		return 1
	}
	line, err := readRequestLine(stdin)
	if err != nil {
		writeFailure(stdout, codeBadRequest)
		return 1
	}
	defer clearBytes(line)
	req, err := parseRequestLine(line)
	if err != nil {
		writeFailure(stdout, codeBadRequest)
		return 1
	}
	defer clearBytes(req.Pin)
	if err := validateRequest(req); err != nil {
		writeFailure(stdout, codeBadRequest)
		return 1
	}
	cert, sig, code := signWithCard(req, *lockFile, deps.ops, deps.open, deps.profiles)
	if code != "" {
		writeFailure(stdout, code)
		return 1
	}
	if err := writeSuccess(stdout, cert, sig); err != nil {
		return 1
	}
	return 0
}
