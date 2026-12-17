// Package loginqr validates and renders the login pictures a provider hands
// the broker. Every function is pure and bounded: it holds no transport, no
// clock and no state (contracts section 6).
package loginqr

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image/png"
	"strings"
)

// The bounds of contracts section 6: a PNG is at most 128 KiB and 1024x1024
// pixels, and only the strict PNG data URI is accepted.
const (
	pngDataURIPrefix = "data:image/png;base64,"
	maxPNGBytes      = 128 << 10
	maxPNGSide       = 1024
)

// The fixed refusals of ValidatePNG. A message is written here and never
// carries any input, picture payload or URL.
var (
	errPNGDataURI    = errors.New("loginqr: not a strict PNG data URI")
	errPNGTooLarge   = errors.New("loginqr: the PNG image is larger than 128 KiB")
	errPNGDimensions = errors.New("loginqr: the PNG image is larger than 1024x1024 pixels")
	errPNGImage      = errors.New("loginqr: the PNG image could not be read")
)

// ValidatePNG accepts only a strict PNG data URI: the exact
// "data:image/png;base64," prefix, standard padded Base64 with no whitespace
// and at most 128 KiB of decoded bytes. The declared dimensions are checked
// from the PNG header before the pixels are decoded, so a tiny compressed
// picture cannot expand past 1024x1024. The accepted pixels are re-encoded as
// a bounded PNG and returned as standard Base64, ready for display.
func ValidatePNG(dataURI string) (base64PNG string, err error) {
	if !strings.HasPrefix(dataURI, pngDataURIPrefix) {
		return "", errPNGDataURI
	}
	payload := dataURI[len(pngDataURIPrefix):]
	pad, ok := strictBase64(payload)
	if !ok {
		return "", errPNGDataURI
	}
	if decodedLen := len(payload)/4*3 - pad; decodedLen <= 0 {
		return "", errPNGDataURI
	} else if decodedLen > maxPNGBytes {
		return "", errPNGTooLarge
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil {
		return "", errPNGDataURI
	}
	if len(raw) == 0 {
		return "", errPNGDataURI
	}
	if len(raw) > maxPNGBytes {
		return "", errPNGTooLarge
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", errPNGImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPNGSide || cfg.Height > maxPNGSide {
		return "", errPNGDimensions
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", errPNGImage
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || bounds.Dx() > maxPNGSide || bounds.Dy() > maxPNGSide {
		return "", errPNGDimensions
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&out, img); err != nil {
		return "", errPNGImage
	}
	if out.Len() > maxPNGBytes {
		return "", errPNGTooLarge
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

// strictBase64 checks that s is non-empty, standard, padded Base64 with no
// whitespace or URL-safe characters, and returns its padding length. Go's
// decoder silently ignores line breaks, so the alphabet is checked here
// before DecodeString runs.
func strictBase64(s string) (pad int, ok bool) {
	if s == "" || len(s)%4 != 0 {
		return 0, false
	}
	body := s
	for len(body) > 0 && body[len(body)-1] == '=' {
		pad++
		body = body[:len(body)-1]
	}
	if pad > 2 || body == "" {
		return 0, false
	}
	switch pad {
	case 0:
		if len(body)%4 != 0 {
			return 0, false
		}
	case 1:
		if len(body)%4 != 3 {
			return 0, false
		}
	case 2:
		if len(body)%4 != 2 {
			return 0, false
		}
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
		default:
			return 0, false
		}
	}
	return pad, true
}
