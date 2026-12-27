// Package avatarimg normalizes user-uploaded profile avatars. The dashboard
// renders an avatar no larger than 64px, so a multi-megapixel upload is handed
// to the browser only to be harshly downscaled on every card — which is what
// makes stored avatars look "baked". We instead downscale once, server-side,
// with high-quality resampling so the stored bytes are already close to the
// rendered size.
package avatarimg

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif" // register GIF decoder for image.Decode (first frame)
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register WebP decoder for image.Decode
)

// MaxDim is the longest-edge target for a stored avatar, in pixels. The largest
// place the dashboard renders an avatar is 64px (the profile panel); 256px keeps
// it crisp on hi-DPI and zoomed displays while shrinking a typical multi-
// megapixel upload by orders of magnitude.
const MaxDim = 256

// Normalize downscales an avatar so its longest edge is at most MaxDim, using
// high-quality (Catmull-Rom) resampling, and returns the re-encoded PNG bytes
// with the "image/png" mime. It never upscales: an image already within MaxDim
// on both edges is returned unchanged. Inputs that cannot be decoded as a known
// raster format (e.g. SVG) are also returned unchanged — they were accepted and
// stored verbatim before resizing existed, and rejecting them now is worse than
// leaving them be. The bool reports whether the bytes were replaced; when false
// the returned mime is empty and the caller keeps the original.
func Normalize(data []byte) (out []byte, mime string, changed bool) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, "", false
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= MaxDim && h <= MaxDim {
		return data, "", false
	}

	nw, nh := scaledDims(w, h)
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)

	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return data, "", false
	}
	return buf.Bytes(), "image/png", true
}

// ErrNotAnImage is data no raster decoder reads, such as SVG.
var ErrNotAnImage = errors.New("avatarimg: not a JPEG, PNG, GIF or WebP image")

// Reencode decodes data, downscales it like Normalize and always writes it anew as a JPEG on
// white, so only the pixels of an upload survive: no metadata, no SVG.
func Reencode(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrNotAnImage
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > MaxDim || h > MaxDim {
		w, h = scaledDims(w, h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// scaledDims returns the dimensions of (w, h) shrunk so its longest edge equals
// MaxDim, preserving aspect ratio. The shorter edge is rounded and floored at 1
// so a very wide/tall image never collapses to a zero-size dimension.
func scaledDims(w, h int) (int, int) {
	if w >= h {
		nh := max((h*MaxDim+w/2)/w, 1)
		return MaxDim, nh
	}
	nw := max((w*MaxDim+h/2)/h, 1)
	return nw, MaxDim
}
