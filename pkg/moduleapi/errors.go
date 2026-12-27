package moduleapi

import (
	"errors"
	"net/http"
)

// HTTPError is a refusal with the exact answer core gives for it. An empty Code is a
// plain-text body (http.Error), as several core paths still answer.
type HTTPError struct {
	Status  int
	Code    string
	Message string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// WriteHTTPError writes err's answer: an *HTTPError's or a *SpawnError's status and body,
// anything else as a 500 {"error":"internal"}. A nil err is a no-op.
func WriteHTTPError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	he, ok := errors.AsType[*HTTPError](err)
	if !ok || he == nil {
		he, ok = nil, false
		if se, isSpawn := errors.AsType[*SpawnError](err); isSpawn && se != nil && se.Status != 0 {
			he, ok = &HTTPError{Status: se.Status, Code: se.Code, Message: se.Message}, true
		}
	}
	switch {
	case !ok || he.Status == 0:
		WriteError(w, http.StatusInternalServerError, "internal", "internal error")
	case he.Code == "":
		http.Error(w, he.Message, he.Status)
	default:
		WriteError(w, he.Status, he.Code, he.Message)
	}
}
