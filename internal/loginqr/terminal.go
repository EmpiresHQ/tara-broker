package loginqr

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"strings"

	"github.com/skip2/go-qrcode"
)

// The terminal bounds: a frame is drawn at one terminal cell per pixel with
// two vertical pixels per half block, so a 64x64 frame is at most 64 columns
// and 32 lines. Anything larger, transparent or over the byte bound becomes a
// short browser fallback instead of an unfaithful or unbounded drawing.
const (
	maxTerminalImageSide = 64
	maxTerminalBytes     = 96 << 10
)

// terminalBrowserFallback is the one sentence shown when a login picture
// cannot be shown faithfully in a terminal. It carries no link or payload.
const terminalBrowserFallback = "This login picture cannot be shown faithfully in the terminal.\nOpen the dashboard in a browser to log in.\n"

// Terminal renders a login picture for a terminal. When base64PNG is non-empty
// it draws the actual pixels of that provider frame with half blocks and their
// colors. Otherwise it draws deviceLink as a compact QR code. When the picture
// cannot be shown faithfully within the output bound it returns a bounded
// browser fallback.
func Terminal(deviceLink, base64PNG string) (string, error) {
	if base64PNG != "" {
		canonical, err := ValidatePNG(pngDataURIPrefix + base64PNG)
		if err != nil {
			return "", err
		}
		raw, err := base64.StdEncoding.DecodeString(canonical)
		if err != nil {
			return "", errPNGImage
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return "", errPNGImage
		}
		b := img.Bounds()
		if b.Dx() <= 0 || b.Dy() <= 0 || b.Dx() > maxTerminalImageSide || b.Dy() > maxTerminalImageSide {
			return terminalBrowserFallback, nil
		}
		out, ok := renderTerminalPixels(img)
		if !ok || len(out) > maxTerminalBytes {
			return terminalBrowserFallback, nil
		}
		return out, nil
	}
	if deviceLink == "" {
		return "", errNoPicture
	}
	qr, err := qrcode.New(deviceLink, qrcode.Low)
	if err != nil {
		return "", errLinkQR
	}
	out := qr.ToSmallString(false)
	if strings.TrimSpace(out) == "" || len(out) > maxTerminalBytes {
		return terminalBrowserFallback, nil
	}
	return out, nil
}

// renderTerminalPixels draws an opaque image with half-block characters. Top
// and bottom pixels of each cell use the foreground and background colors.
// It reports false when the image has transparency or would exceed the byte
// bound, so the caller can fall back to the browser.
func renderTerminalPixels(img image.Image) (string, bool) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var out strings.Builder
	out.Grow(w * ((h + 1) / 2) * 32)
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x++ {
			tr, tg, tb, ta := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if ta != 0xffff {
				return "", false
			}
			fmt.Fprintf(&out, "\x1b[38;2;%d;%d;%dm", tr>>8, tg>>8, tb>>8)
			if y+1 < h {
				br, bg, bb, ba := img.At(b.Min.X+x, b.Min.Y+y+1).RGBA()
				if ba != 0xffff {
					return "", false
				}
				fmt.Fprintf(&out, "\x1b[48;2;%d;%d;%dm", br>>8, bg>>8, bb>>8)
			}
			out.WriteString("▀")
			if out.Len() > maxTerminalBytes {
				return "", false
			}
		}
		out.WriteString("\x1b[0m\n")
		if out.Len() > maxTerminalBytes {
			return "", false
		}
	}
	return out.String(), true
}
