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

const testPNGPrefix = "data:image/png;base64,"

// testPNGDataURI wraps raw PNG bytes in the one strict data URI the broker
// accepts.
func testPNGDataURI(raw []byte) string {
	return testPNGPrefix + base64.StdEncoding.EncodeToString(raw)
}

// testPNGEncoded encodes img as PNG bytes.
func testPNGEncoded(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode returned an error: %v", err)
	}
	return buf.Bytes()
}

// TestRejectPNGExpansion covers E19-T5a: a tiny compressed PNG whose declared
// dimensions are over the 1024x1024 bound is refused before any full decode,
// as are an oversized decoded image, invalid Base64, an SVG image (whatever
// MIME type it claims) and a truncated PNG.
func TestRejectPNGExpansion(t *testing.T) {
	// A 1025x1025 uniform image compresses to a few hundred bytes: the tiny
	// compressed picture with excessive dimensions the bound must stop.
	wide := image.NewGray(image.Rect(0, 0, 1025, 1025))
	wideRaw := testPNGEncoded(t, wide)
	if len(wideRaw) >= 128<<10 {
		t.Fatalf("the oversized-dimension fixture is %d bytes, want a tiny compressed image", len(wideRaw))
	}

	// A valid PNG whose decoded bytes are over the 128 KiB limit.
	noise := image.NewRGBA(image.Rect(0, 0, 384, 384))
	seed := uint32(7)
	for i := range noise.Pix {
		seed = seed*1664525 + 1013904223
		noise.Pix[i] = byte(seed >> 24)
	}
	noiseRaw := testPNGEncoded(t, noise)
	if len(noiseRaw) <= 128<<10 {
		t.Fatalf("the oversized-bytes fixture is %d bytes, want more than 128 KiB", len(noiseRaw))
	}

	valid := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	valid.SetNRGBA(0, 0, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	valid.SetNRGBA(1, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	valid.SetNRGBA(0, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	valid.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	validRaw := testPNGEncoded(t, valid)

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"></svg>`)
	svgB64 := base64.StdEncoding.EncodeToString(svg)

	cases := []struct {
		name string
		uri  string
	}{
		{"tiny compressed image with excessive dimensions", testPNGDataURI(wideRaw)},
		{"decoded bytes over the limit", testPNGDataURI(noiseRaw)},
		{"invalid Base64 characters", testPNGPrefix + "!!!!"},
		{"invalid Base64 length", testPNGPrefix + "AAA"},
		{"invalid Base64 padding", testPNGPrefix + "AA=A"},
		{"Base64 with whitespace", testPNGPrefix + "AAAA AAAA"},
		{"SVG declared as SVG", "data:image/svg+xml;base64," + svgB64},
		{"SVG declared as PNG", testPNGPrefix + svgB64},
		{"empty data URI", ""},
		{"missing comma", "data:image/png;base64"},
		{"other media type", "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(validRaw)},
		{"non-PNG bytes in a PNG data URI", testPNGPrefix + base64.StdEncoding.EncodeToString([]byte("not a png image"))},
		{"truncated PNG header only", testPNGDataURI(validRaw[:33])},
		{"truncated PNG bytes", testPNGDataURI(validRaw[:len(validRaw)/2])},
		{"truncated Base64 string", testPNGPrefix + base64.StdEncoding.EncodeToString(validRaw)[:12]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidatePNG(tc.uri)
			if err == nil {
				t.Fatalf("ValidatePNG accepted a rejected input")
			}
			if got != "" {
				t.Fatalf("ValidatePNG returned a Base64 PNG together with an error")
			}
		})
	}
}

// TestPNGRoundTrip covers E19-T5a: a valid PNG data URI becomes standard
// Base64 of a re-encoded PNG whose dark and light pixels are preserved.
func TestPNGRoundTrip(t *testing.T) {
	dark := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	light := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			if (x+y)%2 == 0 {
				img.SetNRGBA(x, y, dark)
			} else {
				img.SetNRGBA(x, y, light)
			}
		}
	}
	raw := testPNGEncoded(t, img)

	base64PNG, err := ValidatePNG(testPNGDataURI(raw))
	if err != nil {
		t.Fatalf("ValidatePNG refused a valid PNG data URI: %v", err)
	}
	if base64PNG == "" {
		t.Fatal("ValidatePNG returned no Base64 PNG")
	}
	if strings.HasPrefix(base64PNG, "data:") {
		t.Fatal("ValidatePNG returned a data URI, want standard Base64")
	}
	decoded, err := base64.StdEncoding.DecodeString(base64PNG)
	if err != nil {
		t.Fatalf("the returned string is not standard Base64: %v", err)
	}
	got, err := png.Decode(bytes.NewReader(decoded))
	if err != nil {
		t.Fatalf("the returned Base64 is not a PNG image: %v", err)
	}
	b := got.Bounds()
	if b.Dx() != 4 || b.Dy() != 4 {
		t.Fatalf("the returned PNG is %dx%d, want 4x4", b.Dx(), b.Dy())
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			r, g, bl, a := got.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a != 0xffff {
				t.Fatalf("pixel (%d,%d) became transparent", x, y)
			}
			want := uint32(0)
			if (x+y)%2 == 1 {
				want = 0xffff
			}
			if r != want || g != want || bl != want {
				t.Fatalf("pixel (%d,%d) changed between dark and light", x, y)
			}
		}
	}
}
