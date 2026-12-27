package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// agent serves /agent/memory/dream to a dream session: GET is the calling vessel's owner's memory,
// POST rewrites it from base.
type agent struct {
	memory moduleapi.MemoryPoint
}

// written is a POST's answer; the files stay out so the chat note's describer sees all of it.
type written struct {
	Owner string `json:"owner"`
	Rev   int64  `json:"rev"`
}

type rewrite struct {
	Base int64 `json:"base"`
	usermemory.Change
}

func (a *agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	owner := v.VesselOwnerID
	if owner == "" {
		moduleapi.WriteError(w, http.StatusConflict, "no_owner", "this vessel works for nobody")
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in rewrite
		if err := moduleapi.DecodeJSON(r, &in); err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid", "want JSON {base, put, delete}")
			return
		}
		rev, _, err := a.memory.Rewrite(ctx, owner, moduleapi.MemoryWrite{Base: in.Base, Vessel: v.Vessel, Label: "dream",
			Change: in.Change})
		switch {
		case errors.Is(err, moduleapi.ErrMemoryMoved):
			moduleapi.WriteError(w, http.StatusConflict, "moved",
				fmt.Sprintf("a file you change was synced after revision %d: GET /agent/memory/dream again", in.Base))
			return
		case errors.Is(err, moduleapi.ErrMemoryRefused), errors.Is(err, moduleapi.ErrMemoryTooLarge):
			moduleapi.WriteError(w, http.StatusBadRequest, "refused", err.Error())
			return
		case err != nil:
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "could not rewrite memory")
			return
		}
		moduleapi.WriteJSON(w, written{Owner: owner, Rev: rev})
		return
	default:
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST")
		return
	}
	rev, files, err := a.memory.Read(ctx, owner)
	if err != nil {
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "could not read memory")
		return
	}
	moduleapi.WriteJSON(w, usermemory.State{Owner: owner, Rev: rev, Files: files})
}

// describe notes a rewrite that wrote a revision in the dream's own chat, linking to the history.
func describe(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
	var in rewrite
	var out written
	if json.Unmarshal(c.Body, &in) != nil || json.Unmarshal(c.Resp, &out) != nil || out.Rev == in.Base {
		return "", moduleapi.ChatAction{}, false
	}
	return fmt.Sprintf("Tidied memory: %d files written, %d deleted", len(in.Put), len(in.Delete)),
		moduleapi.ChatAction{Kind: ID + ".dream", URL: "/settings/you", Label: "Memory history"}, true
}
