package memory

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// syncer serves /agent/memory to poseidon-init: GET is the vessel owner's memory, POST applies a
// Change as one revision, refused with 409 when it names a base and a path it touches moved since.
type syncer struct {
	memory moduleapi.MemoryPoint
	log    *slog.Logger
}

func (s *syncer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	owner := v.VesselOwnerID
	if owner == "" {
		http.Error(w, "vessel has no owner", http.StatusConflict)
		return
	}
	ctx := r.Context()
	var (
		rev   int64
		files []usermemory.File
		err   error
	)
	switch r.Method {
	case http.MethodGet:
		rev, files, err = s.memory.Read(ctx, owner)
	case http.MethodPost:
		var c struct {
			Base *int64 `json:"base"`
			usermemory.Change
		}
		body := http.MaxBytesReader(w, r.Body, 2*usermemory.MaxTotalBytes)
		if derr := json.NewDecoder(body).Decode(&c); derr != nil {
			http.Error(w, "want JSON {base, put, delete}", http.StatusBadRequest)
			return
		}
		mw := moduleapi.MemoryWrite{Unguarded: c.Base == nil, Vessel: v.Vessel, Change: c.Change}
		if c.Base != nil {
			mw.Base = *c.Base
		}
		rev, files, err = s.memory.Rewrite(ctx, owner, mw)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case errors.Is(err, moduleapi.ErrMemoryMoved):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, moduleapi.ErrMemoryRefused):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, moduleapi.ErrMemoryTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		s.log.ErrorContext(ctx, "agent memory: store failed", "vessel", v.Vessel, "method", r.Method, "err", err)
		http.Error(w, "failed to read or write memory", http.StatusInternalServerError)
		return
	}
	moduleapi.WriteJSON(w, usermemory.State{Owner: owner, Rev: rev, Files: files})
}
