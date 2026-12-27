package moduleapi

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeJSON(t *testing.T) {
	t.Run("nil and empty bodies succeed", func(t *testing.T) {
		var dst struct{ A string }
		if err := DecodeJSON(nil, &dst); err != nil {
			t.Fatalf("nil req: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Body = nil
		if err := DecodeJSON(req, &dst); err != nil {
			t.Fatalf("nil body: %v", err)
		}
		if err := DecodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader("")), &dst); err != nil {
			t.Fatalf("empty body: %v", err)
		}
	})

	t.Run("oversized body returns MaxBytesError", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), maxDecodeJSONBytes+64)
		body := append(append([]byte(`{"a":"`), big...), []byte(`"}`)...)
		var dst struct{ A string }
		err := DecodeJSON(httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)), &dst)
		if _, ok := errors.AsType[*http.MaxBytesError](err); !ok {
			t.Fatalf("err = %T (%v), want *http.MaxBytesError", err, err)
		}
	})
}
