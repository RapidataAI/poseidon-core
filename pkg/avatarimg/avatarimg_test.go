package avatarimg

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// pngOf encodes a w×h gradient PNG — a stand-in for an uploaded avatar.
func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

func dims(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode config: %v", err)
	}
	return cfg.Width, cfg.Height
}

func TestNormalizeDownscalesOversized(t *testing.T) {
	cases := []struct{ w, h, wantW, wantH int }{
		{1000, 800, MaxDim, 205}, // landscape: 800*256/1000 rounds to 205
		{800, 1000, 205, MaxDim}, // portrait
		{4000, 4000, MaxDim, MaxDim},
	}
	for _, c := range cases {
		out, mime, changed := Normalize(pngOf(t, c.w, c.h))
		if !changed {
			t.Fatalf("%dx%d: expected resize", c.w, c.h)
		}
		if mime != "image/png" {
			t.Fatalf("%dx%d: mime=%q want image/png", c.w, c.h, mime)
		}
		gw, gh := dims(t, out)
		if gw != c.wantW || gh != c.wantH {
			t.Fatalf("%dx%d: got %dx%d want %dx%d", c.w, c.h, gw, gh, c.wantW, c.wantH)
		}
		if gw > MaxDim || gh > MaxDim {
			t.Fatalf("%dx%d: result %dx%d exceeds MaxDim", c.w, c.h, gw, gh)
		}
	}
}

// 64px is the largest size the dashboard renders; an image at MaxDim must stay (idempotent
// backfill); undecodable input (an SVG) passes through.
func TestNormalizeLeavesUntouched(t *testing.T) {
	for name, in := range map[string][]byte{
		"small":       pngOf(t, 64, 64),
		"at MaxDim":   pngOf(t, MaxDim, MaxDim),
		"undecodable": []byte("not an image, e.g. an SVG payload"),
	} {
		out, mime, changed := Normalize(in)
		if changed || mime != "" || !bytes.Equal(in, out) {
			t.Errorf("%s: must be returned verbatim: changed=%v mime=%q", name, changed, mime)
		}
	}
}

func TestReencodeWritesAJPEGWithinMaxDim(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{{64, 48, 64, 48}, {1000, 800, MaxDim, 205}} {
		out, err := Reencode(pngOf(t, c.w, c.h))
		if err != nil {
			t.Fatalf("%dx%d: %v", c.w, c.h, err)
		}
		if _, format, _ := image.DecodeConfig(bytes.NewReader(out)); format != "jpeg" {
			t.Fatalf("%dx%d: format %q, want jpeg", c.w, c.h, format)
		}
		if gw, gh := dims(t, out); gw != c.wantW || gh != c.wantH {
			t.Fatalf("%dx%d: got %dx%d want %dx%d", c.w, c.h, gw, gh, c.wantW, c.wantH)
		}
	}
	if _, err := Reencode([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)); !errors.Is(err, ErrNotAnImage) {
		t.Fatalf("svg: err %v, want ErrNotAnImage", err)
	}
}
