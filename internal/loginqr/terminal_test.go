package loginqr

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// TestTerminalRendersPNGPixels covers E19-T6: a provider frame is drawn from
// its actual pixels with half blocks and the pixel colors, within the output
// bound, and never prints the link or the frame payload.
func TestTerminalRendersPNGPixels(t *testing.T) {
	const link = "https://tara.ria.ee/login/device?token=terminal-frame-token"

	frame := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	frame.SetNRGBA(0, 0, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	frame.SetNRGBA(1, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	frame.SetNRGBA(0, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	frame.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	base64PNG, err := ValidatePNG(testPNGDataURI(testPNGEncoded(t, frame)))
	if err != nil {
		t.Fatal("ValidatePNG refused the synthetic frame")
	}

	out, err := Terminal(link, base64PNG)
	if err != nil {
		t.Fatal("Terminal refused a valid provider frame")
	}
	if !strings.Contains(out, "▀") {
		t.Fatal("Terminal does not draw half-block pixels")
	}
	if !strings.Contains(out, "38;2;0;0;0") || !strings.Contains(out, "48;2;255;255;255") {
		t.Fatal("Terminal does not use the frame's pixel colors")
	}
	if len(out) > 96<<10 {
		t.Fatal("Terminal output is over the bound")
	}
	if strings.Contains(out, "terminal-frame-token") || strings.Contains(out, base64PNG[:16]) {
		t.Fatal("Terminal output carries the link or the frame payload")
	}
}

// TestTerminalFallbackWhenTooLarge checks that a frame that cannot be shown
// faithfully within the bound becomes a short browser fallback instead of an
// unbounded or misleading drawing.
func TestTerminalFallbackWhenTooLarge(t *testing.T) {
	frame := image.NewNRGBA(image.Rect(0, 0, 512, 8))
	for i := range frame.Pix {
		frame.Pix[i] = 255
	}
	base64PNG, err := ValidatePNG(testPNGDataURI(testPNGEncoded(t, frame)))
	if err != nil {
		t.Fatal("ValidatePNG refused the synthetic wide frame")
	}

	out, err := Terminal("", base64PNG)
	if err != nil {
		t.Fatal("Terminal returned an error for a bounded fallback")
	}
	if !strings.Contains(strings.ToLower(out), "browser") {
		t.Fatal("Terminal offers no browser fallback for an oversized frame")
	}
	if strings.Contains(out, "▀") {
		t.Fatal("Terminal drew a frame it cannot show faithfully")
	}
	if len(out) > 4096 {
		t.Fatal("the browser fallback is not bounded")
	}
}

// TestTerminalLink checks the compact QR rendering of a device link, its own
// refusal of an empty picture, and that it never prints the device link.
func TestTerminalLink(t *testing.T) {
	const link = "https://tara.ria.ee/login/device?token=terminal-link-token"
	out, err := Terminal(link, "")
	if err != nil {
		t.Fatal("Terminal refused a valid device link")
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("Terminal drew nothing for a device link")
	}
	if len(out) > 96<<10 {
		t.Fatal("Terminal output is over the bound")
	}
	if strings.Contains(out, "terminal-link-token") {
		t.Fatal("Terminal output carries the device link")
	}
	if _, err := Terminal("", ""); err == nil {
		t.Fatal("Terminal accepted a picture with no link and no frame")
	}
}
