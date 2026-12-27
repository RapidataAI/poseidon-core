package moduleapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// These write the dashboard API's wire format; a module moved out of core keeps its
// responses byte-for-byte.

// WriteJSON writes v as a 200 JSON response.
func WriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// WriteJSONStatus writes v as a JSON response with status.
func WriteJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// WriteError writes the dashboard's error shape: {"error": code, "message": message}.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSONStatus(w, status, map[string]string{"error": code, "message": message})
}

// maxDecodeJSONBytes is the default backstop cap for DecodeJSON (callers needing a tighter
// limit wrap r.Body with http.MaxBytesReader beforehand).
const maxDecodeJSONBytes = 16 << 20

// DecodeJSON decodes r's body into v; an empty or nil body leaves v untouched and is no error.
func DecodeJSON(r *http.Request, v any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	body := http.MaxBytesReader(nil, r.Body, maxDecodeJSONBytes)
	if err := json.NewDecoder(body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
