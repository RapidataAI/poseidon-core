package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// An uploaded SVG or HTML file opened on its own must not run script in the dashboard's origin, nor
// any upload be sniffed into a type it was not stored as.
func TestAttachmentImageIsInertWhenOpenedDirectly(t *testing.T) {
	for stored, served := range map[string]string{"image/svg+xml": "image/svg+xml", "text/html": "text/html", "": mimeOctetStream} {
		rec := httptest.NewRecorder()
		writeAttachmentImage(rec, stored, -1, strings.NewReader("<svg onload=alert(1)/>"))
		h := rec.Header()
		if h.Get("Content-Type") != served || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Content-Security-Policy") != "default-src 'none'; style-src 'unsafe-inline'; sandbox" ||
			h.Get("Cache-Control") != "private, max-age=86400" {
			t.Errorf("stored %q served with %v", stored, h)
		}
		if rec.Body.String() != "<svg onload=alert(1)/>" {
			t.Errorf("body %q", rec.Body)
		}
	}
}

// A chip's PDF, audio or video must still open in the browser's own viewer.
func TestAttachmentFileOpensInTheBrowsersViewer(t *testing.T) {
	for stored, csp := range map[string]string{
		"application/pdf": "default-src 'none'; style-src 'unsafe-inline'",
		"Application/PDF": "default-src 'none'; style-src 'unsafe-inline'",
		"video/mp4":       "default-src 'none'; media-src 'self'; style-src 'unsafe-inline'; sandbox",
		"audio/mpeg":      "default-src 'none'; media-src 'self'; style-src 'unsafe-inline'; sandbox",
		"image/png":       "default-src 'none'; style-src 'unsafe-inline'; sandbox",
		"not a/type;;":    "default-src 'none'; style-src 'unsafe-inline'; sandbox",
	} {
		rec := httptest.NewRecorder()
		writeAttachmentImage(rec, stored, -1, strings.NewReader("%PDF-1.7"))
		if h := rec.Header(); h.Get("Content-Security-Policy") != csp || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("stored %q served with CSP %q, nosniff %q; want CSP %q", stored, h.Get("Content-Security-Policy"), h.Get("X-Content-Type-Options"), csp)
		}
	}
}
