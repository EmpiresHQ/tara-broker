package loginqr

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

const testRenderPrefix = "data:image/png;base64,"

// decodeRendered decodes a PNG data URI. Its failure messages never print the
// URI, because the picture may be a login secret.
func decodeRendered(t *testing.T, uri string) image.Image {
	t.Helper()
	if !strings.HasPrefix(uri, testRenderPrefix) {
		t.Fatal("the rendered picture is not a PNG data URI")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, testRenderPrefix))
	if err != nil {
		t.Fatal("the rendered picture is not valid Base64")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal("the rendered picture is not a PNG image")
	}
	return img
}

// TestImageNotReencodedAsLink covers E19-T6: a provider frame is rendered from
// its own pixels and is never replaced by a QR code drawn from the device link.
func TestImageNotReencodedAsLink(t *testing.T) {
	const link = "https://tara.ria.ee/login/device?token=render-frame-token"

	frame := image.NewNRGBA(image.Rect(0, 0, 5, 5))
	for y := 0; y < 5; y++ {
		for x := 0; x < 5; x++ {
			frame.SetNRGBA(x, y, color.NRGBA{
				R: uint8(20 + 40*x),
				G: uint8(30 + 35*y),
				B: uint8(50 + 10*(x+y)),
				A: 255,
			})
		}
	}
	base64PNG, err := ValidatePNG(testPNGDataURI(testPNGEncoded(t, frame)))
	if err != nil {
		t.Fatal("ValidatePNG refused the synthetic frame")
	}

	got, err := Image(link, base64PNG)
	if err != nil {
		t.Fatal("Image refused a valid provider frame")
	}
	rendered := decodeRendered(t, got)
	if rendered.Bounds() != frame.Bounds() {
		t.Fatalf("Image returned a %dx%d picture, want the frame's %dx%d pixels",
			rendered.Bounds().Dx(), rendered.Bounds().Dy(),
			frame.Bounds().Dx(), frame.Bounds().Dy())
	}
	for y := 0; y < 5; y++ {
		for x := 0; x < 5; x++ {
			want := color.NRGBAModel.Convert(frame.At(x, y)).(color.NRGBA)
			if have := color.NRGBAModel.Convert(rendered.At(x, y)).(color.NRGBA); have != want {
				t.Fatalf("Image changed the frame's pixel at (%d,%d)", x, y)
			}
		}
	}

	// Without the frame the same link is drawn as a QR code, so the two
	// renderings cannot be the same picture.
	linkOnly, err := Image(link, "")
	if err != nil {
		t.Fatal("Image refused a device link")
	}
	if qr := decodeRendered(t, linkOnly); qr.Bounds() == rendered.Bounds() {
		t.Fatal("Image ignored the provider frame and drew the link instead")
	}
}

// TestImageLinkRendersQR checks the bounded link rendering and the explicit
// refusals of a picture that has neither a frame nor a link.
func TestImageLinkRendersQR(t *testing.T) {
	const link = "https://tara.ria.ee/login/device?token=link-only-token"
	uri, err := Image(link, "")
	if err != nil {
		t.Fatal("Image refused a valid device link")
	}
	img := decodeRendered(t, uri)
	if img.Bounds().Dx() != 320 || img.Bounds().Dy() != 320 {
		t.Fatalf("the link QR is %dx%d pixels, want 320x320", img.Bounds().Dx(), img.Bounds().Dy())
	}

	if _, err := Image("", ""); err == nil {
		t.Fatal("Image accepted a picture with no link and no frame")
	}
	if _, err := Image(link, "not-base64!"); err == nil {
		t.Fatal("Image accepted an invalid provider frame")
	}
	if _, err := Image(link, "AAAA"); err == nil {
		t.Fatal("Image accepted a frame that is not a PNG image")
	}
}
