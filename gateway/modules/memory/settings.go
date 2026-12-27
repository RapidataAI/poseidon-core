package memory

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// settings serves Settings › You: /api/memory (GET), /api/memory/files/{path} (PUT {body}, DELETE) and
// /api/memory/revert (POST {rev}). Every write is a revision the person's sessions pick up at their next sync.
type settings struct {
	memory moduleapi.MemoryPoint
	log    *slog.Logger
}

// view is the caller's memory; pack is the name its history lives under (/api/packs/{pack}/revisions).
type view struct {
	Pack  string            `json:"pack"`
	Rev   int64             `json:"rev"`
	Files []usermemory.File `json:"files"`
}

func (s *settings) register(r moduleapi.Router) {
	r.HandleFunc("/api/memory", s.serve)
	r.HandleFunc("/api/memory/", s.serve)
}

func (s *settings) serve(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	me := v.UserID
	if me == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your settings")
		return
	}
	pack := s.memory.Pack(me)
	if pack == "" {
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "your account has no memory pack")
		return
	}
	ctx := r.Context()
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/memory"), "/")
	var (
		rev   int64
		files []usermemory.File
		err   error
	)
	switch {
	case rest == "" && r.Method == http.MethodGet:
		rev, files, err = s.memory.Read(ctx, me)
	case strings.HasPrefix(rest, "files/") && (r.Method == http.MethodPut || r.Method == http.MethodDelete):
		path := strings.TrimPrefix(rest, "files/")
		var c usermemory.Change
		if r.Method == http.MethodDelete {
			c.Delete = []string{path}
		} else {
			var req struct {
				Body string `json:"body"`
			}
			if derr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*usermemory.MaxFileBytes)).Decode(&req); derr != nil {
				moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "want JSON {body}")
				return
			}
			c.Put = []usermemory.File{{Path: path, Body: req.Body}}
		}
		rev, files, err = s.memory.Rewrite(ctx, me, moduleapi.MemoryWrite{Unguarded: true, Change: c})
	case rest == "revert" && r.Method == http.MethodPost:
		var req struct {
			Rev int64 `json:"rev"`
		}
		if derr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); derr != nil || req.Rev <= 0 {
			moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "want JSON {rev}")
			return
		}
		rev, files, err = s.revert(r, me, req.Rev)
	default:
		moduleapi.WriteError(w, http.StatusNotFound, "not_found",
			"want /api/memory, /api/memory/files/{path} or /api/memory/revert")
		return
	}
	switch {
	case errors.Is(err, moduleapi.ErrMemoryRefused):
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, moduleapi.ErrMemoryTooLarge):
		moduleapi.WriteError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, moduleapi.ErrMemoryNoRevision):
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no such memory revision")
	case err != nil:
		s.log.ErrorContext(ctx, "memory: request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read or write your memory")
	default:
		moduleapi.WriteJSON(w, view{Pack: pack, Rev: rev, Files: files})
	}
}

// revert makes revision rev's files the newest memory again.
func (s *settings) revert(r *http.Request, me string, rev int64) (int64, []usermemory.File, error) {
	ctx := r.Context()
	old, err := s.memory.ReadAt(ctx, me, rev)
	if err != nil {
		return 0, nil, err
	}
	_, current, err := s.memory.Read(ctx, me)
	if err != nil {
		return 0, nil, err
	}
	kept := map[string]bool{}
	for _, f := range old {
		kept[f.Path] = true
	}
	c := usermemory.Change{Put: old}
	for _, f := range current {
		if !kept[f.Path] {
			c.Delete = append(c.Delete, f.Path)
		}
	}
	return s.memory.Rewrite(ctx, me, moduleapi.MemoryWrite{Unguarded: true, Change: c})
}
