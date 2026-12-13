package tara

import (
	"fmt"
	"os"

	qrcode "github.com/skip2/go-qrcode"
)

// QRPNG renders a Smart-ID device link as QR code PNG bytes.
func QRPNG(link string, size int) ([]byte, error) {
	if link == "" {
		return nil, fmt.Errorf("empty device link")
	}
	if size <= 0 {
		size = 512
	}
	code, err := qrcode.New(link, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	code.DisableBorder = false
	return code.PNG(size)
}

// WriteQRPNG renders a Smart-ID device link as a QR code PNG on disk, so the
// picture can be sent to a phone chat and scanned from another screen.
func WriteQRPNG(link, path string, size int) error {
	png, err := QRPNG(link, size)
	if err != nil {
		return err
	}
	return os.WriteFile(path, png, 0o600)
}

// QRText renders the link as a text QR code for terminals.
func QRText(link string) (string, error) {
	code, err := qrcode.New(link, qrcode.Low)
	if err != nil {
		return "", err
	}
	return code.ToSmallString(false), nil
}
