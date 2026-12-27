package ghclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	attachmentURL = "https://github.com/user-attachments/assets/0f0e1d2c-3b4a-5968-7766-554433221100"
	s3Host        = "github-production-user-asset-6210df.s3.amazonaws.com"
)

// hosts answers each request with the handler for its host, so redirects between real GitHub
// hostnames run through http.Client's own redirect handling without a network.
type hosts map[string]http.HandlerFunc

func (m hosts) RoundTrip(req *http.Request) (*http.Response, error) {
	h, ok := m[req.URL.Host]
	if !ok {
		return nil, fmt.Errorf("no such host %s", req.URL.Host)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func imageClient(m hosts) *Client {
	return New("t0ken", "", &http.Client{Transport: m})
}

func redirectTo(target string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, http.StatusFound) }
}

// GitHub sends an upload to S3 with a signed URL; S3 refuses a request carrying the token too.
func TestFetchImageFollowsGitHubToS3WithoutTheToken(t *testing.T) {
	seen := map[string]string{}
	c := imageClient(hosts{
		"github.com": func(w http.ResponseWriter, r *http.Request) {
			seen["github.com"] = r.Header.Get("Authorization")
			if r.Header.Get("Accept") != "image/*" {
				t.Errorf("Accept = %q, want image/*", r.Header.Get("Accept"))
			}
			redirectTo("https://"+s3Host+"/x.png?X-Amz-Signature=abc")(w, r)
		},
		s3Host: func(w http.ResponseWriter, r *http.Request) {
			seen[s3Host] = r.Header.Get("Authorization")
			if r.Header.Get("Authorization") != "" {
				http.Error(w, "Only one auth mechanism allowed", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"s3"`)
			w.Header().Set("Set-Cookie", "logged_in=yes")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
		},
	})
	img, err := c.FetchImage(t.Context(), attachmentURL, "", MaxImageBytes)
	if err != nil {
		t.Fatalf("FetchImage: %v", err)
	}
	if seen["github.com"] != "Bearer t0ken" || seen[s3Host] != "" {
		t.Fatalf("Authorization seen %q, want the token at github.com only", seen)
	}
	if img.ContentType != "image/png" || img.ETag != `"s3"` || string(img.Data) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("image = %+v", img)
	}
}

func TestFetchImageRefusesAnythingButGitHub(t *testing.T) {
	asked := 0
	c := imageClient(hosts{"example.com": func(http.ResponseWriter, *http.Request) { asked++ }})
	for _, u := range []string{
		"http://github.com/o/r/raw/main/a.png",
		"https://example.com/a.png",
		"https://github.com:8443/o/r/raw/main/a.png",
		"https://user@raw.githubusercontent.com/o/r/main/a.png",
		"https://private-user-images.githubusercontent.com/1/a.png",
	} {
		if _, err := c.FetchImage(t.Context(), u, "", MaxImageBytes); err == nil {
			t.Errorf("%s fetched, want refused", u)
		}
	}
	if asked != 0 {
		t.Fatalf("asked %d times", asked)
	}

	cases := map[string]hosts{
		"off GitHub": {
			"github.com":   redirectTo("https://evil.example/a.png"),
			"evil.example": func(http.ResponseWriter, *http.Request) { t.Error("followed a redirect off GitHub") },
		},
		"to plain http": {"github.com": redirectTo("http://" + s3Host + "/a.png")},
		"in a loop":     {"github.com": redirectTo(attachmentURL)},
	}
	for name, m := range cases {
		if _, err := imageClient(m).FetchImage(t.Context(), attachmentURL, "", MaxImageBytes); err == nil {
			t.Errorf("%s: fetched, want an error", name)
		}
	}
}

func TestFetchImageStatuses(t *testing.T) {
	const raw = "https://raw.githubusercontent.com/o/r/main/a.png"
	serve := func(h http.HandlerFunc) *Client { return imageClient(hosts{"raw.githubusercontent.com": h}) }

	missing := serve(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(strings.Repeat("<html>", 1000)))
	})
	if _, err := missing.FetchImage(t.Context(), raw, "", MaxImageBytes); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 = %v, want ErrNotFound", err)
	}

	big := serve(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 11)) })
	if _, err := big.FetchImage(t.Context(), raw, "", 10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("11 bytes under a limit of 10 = %v, want ErrTooLarge", err)
	}
	declared := serve(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "11")
		_, _ = w.Write(make([]byte, 11))
	})
	if _, err := declared.FetchImage(t.Context(), raw, "", 10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Content-Length 11 under a limit of 10 = %v, want ErrTooLarge", err)
	}

	cached := serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("png"))
	})
	if img, err := cached.FetchImage(t.Context(), raw, `"v1"`, MaxImageBytes); err != nil || !img.NotModified || img.ETag != `"v1"` {
		t.Errorf("revalidation = %+v %v, want NotModified", img, err)
	}

	failing := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	if _, err := failing.FetchImage(t.Context(), raw, "", MaxImageBytes); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("500 = %v, want a plain error", err)
	}
}

func TestFetchImageConfiguredGHESHost(t *testing.T) {
	c := imageClient(hosts{
		"github.corp.internal": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer t0ken" {
				http.Error(w, "missing auth", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("ghes-png"))
		},
	})
	c.SetHost("github.corp.internal")
	img, err := c.FetchImage(t.Context(), "https://github.corp.internal/acme/repo/raw/main/a.png", "", MaxImageBytes)
	if err != nil || string(img.Data) != "ghes-png" {
		t.Fatalf("GHES FetchImage = %+v, %v", img, err)
	}
	if _, err := c.FetchImage(t.Context(), "https://github.com/acme/repo/raw/main/a.png", "", MaxImageBytes); err == nil {
		t.Fatal("GHES client fetched public github.com URL, want refused")
	}
}
