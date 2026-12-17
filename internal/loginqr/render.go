package loginqr

import (
	"encoding/base64"
	"errors"

	"github.com/skip2/go-qrcode"
)

// The QR rendering bounds: a fixed 320 pixel square, like the dashboard shows.
const qrSide = 320

// The fixed refusals of Image. A message is written here and never carries a
// device link, a frame payload or any other input.
var (
	errNoPicture = errors.New("loginqr: no login picture to render")
	errLinkQR    = errors.New("loginqr: the device link cannot be drawn as a QR code")
)

// Image renders a login picture as a PNG data URI. When base64PNG is non-empty
// it is the provider's trusted frame: it is validated and bounded and its own
// pixels are rendered, never replaced by a QR code drawn from the device link.
// Otherwise deviceLink is drawn as a bounded QR code.
func Image(deviceLink, base64PNG string) (dataURI string, err error) {
	if base64PNG != "" {
		canonical, err := ValidatePNG(pngDataURIPrefix + base64PNG)
		if err != nil {
			return "", err
		}
		return pngDataURIPrefix + canonical, nil
	}
	if deviceLink == "" {
		return "", errNoPicture
	}
	raw, err := qrcode.Encode(deviceLink, qrcode.Medium, qrSide)
	if err != nil {
		return "", errLinkQR
	}
	return pngDataURIPrefix + base64.StdEncoding.EncodeToString(raw), nil
}
