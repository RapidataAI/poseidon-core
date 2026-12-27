package moduleapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteHTTPErrorBytes(t *testing.T) {
	cases := []struct {
		err         error
		status      int
		ctype, body string
	}{
		{&HTTPError{Status: 428, Code: "missing_credentials", Message: "Register first."}, 428,
			"application/json", `{"error":"missing_credentials","message":"Register first."}` + "\n"},
		{fmt.Errorf("wrapped: %w", &HTTPError{Status: 500, Message: "failed to create session"}), 500,
			"text/plain; charset=utf-8", "failed to create session\n"},
		{errors.New("boom"), 500, "application/json", `{"error":"internal","message":"internal error"}` + "\n"},
		{fmt.Errorf("spawn: %w", &SpawnError{Status: 428, Code: "needs_openrouter_key", Message: "Add a key.", Err: ErrNoCredentials}), 428,
			"application/json", `{"error":"needs_openrouter_key","message":"Add a key."}` + "\n"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		WriteHTTPError(rec, tc.err)
		if rec.Code != tc.status || rec.Header().Get("Content-Type") != tc.ctype || rec.Body.String() != tc.body {
			t.Errorf("%v: %d %q %q", tc.err, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	var nilHTTP *HTTPError
	var nilSpawn *SpawnError
	for _, err := range []error{nilHTTP, nilSpawn} {
		rec := httptest.NewRecorder()
		WriteHTTPError(rec, err)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("typed-nil %T: status = %d, want 500", err, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	WriteHTTPError(rec, nil)
	if rec.Body.Len() != 0 {
		t.Fatalf("nil err wrote %q", rec.Body)
	}
	if WriteSpawnError(httptest.NewRecorder(), nilSpawn) {
		t.Fatal("WriteSpawnError wrote for typed-nil *SpawnError")
	}
	if (&HTTPError{Status: http.StatusForbidden, Message: "no"}).Error() != "no" {
		t.Fatal("Error() is the message")
	}
}
