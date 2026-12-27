package modsettings

import (
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// maxBody bounds one save.
const maxBody = 256 << 10

// Module is an enabled module as the page needs it; Failed is one that did not start.
type Module struct {
	ID, Title string
	Failed    bool
	Settings  []moduleapi.Setting
}

// Handler serves /api/settings/modules to people who hold core.manage-module-settings on a module.
type Handler struct {
	Store *Store
	// Modules are the enabled modules, in registry order.
	Modules func() []Module
	Getenv  func(string) string
	Policy  moduleapi.Authz
}

type savedView struct {
	Value string `json:"value"`
	// Invalid says why the row is ignored: what the value must be.
	Invalid string    `json:"invalid,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

type settingView struct {
	Key     string                  `json:"key"`
	Label   string                  `json:"label"`
	Help    string                  `json:"help,omitempty"`
	Kind    moduleapi.SettingKind   `json:"kind"`
	Min     string                  `json:"min,omitempty"`
	Max     string                  `json:"max,omitempty"`
	Default string                  `json:"default"`
	Value   string                  `json:"value"`
	Source  moduleapi.SettingSource `json:"source"`
	Saved   *savedView              `json:"saved,omitempty"`
}

type moduleView struct {
	ID       string        `json:"id"`
	Title    string        `json:"title"`
	Failed   bool          `json:"failed,omitempty"`
	Settings []settingView `json:"settings"`
}

// List serves GET /api/settings/modules: every editable setting of the enabled modules the caller manages.
func (h Handler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	if user == nil || !h.Policy.Can(ctx, user.ID, moduleapi.PermManageModuleSettings) {
		moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "only people who manage module settings can")
		return
	}
	rows, err := h.Store.read(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "module settings: list failed", "error", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the saved settings")
		return
	}
	out := []moduleView{}
	for _, m := range h.Modules() {
		view := moduleView{ID: m.ID, Title: m.Title, Failed: m.Failed}
		for _, s := range m.Settings {
			if s.Editable {
				view.Settings = append(view.Settings, h.view(s, rows[m.ID]))
			}
		}
		if len(view.Settings) > 0 && h.Policy.CanOn(ctx, user.ID, moduleapi.PermManageModuleSettings, m.ID) {
			out = append(out, view)
		}
	}
	moduleapi.WriteJSON(w, out)
}

func (h Handler) view(s moduleapi.Setting, rows map[string]row) settingView {
	v := settingView{Key: s.Env, Label: s.Label, Help: s.Help, Kind: s.Kind, Min: s.Min, Max: s.Max, Default: s.Default}
	saved := map[string]string{}
	row, ok := rows[s.Env]
	if ok {
		saved[s.Env] = row.Value
		v.Saved = &savedView{Value: row.Value, By: row.By, At: row.At}
	}
	var invalid error
	v.Value, v.Source, invalid = s.Resolve(h.Getenv(s.Env), saved)
	if invalid != nil {
		v.Saved.Invalid = invalid.Error()
	}
	return v
}

// Save serves PUT /api/settings/modules/{id} with {key: text, or null to remove the row}: all of it is saved or none.
// A save under a Helm value waits until Helm stops setting the key.
func (h Handler) Save(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	user := auth.UserFromContext(ctx)
	if user == nil || !h.Policy.CanOn(ctx, user.ID, moduleapi.PermManageModuleSettings, id) {
		moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "only people who manage this module's settings can")
		return
	}
	modules := h.Modules()
	i := slices.IndexFunc(modules, func(m Module) bool { return m.ID == id })
	if i < 0 {
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no enabled module has this id")
		return
	}
	var in map[string]*string
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil || len(in) == 0 {
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "send an object of setting to text or null")
		return
	}
	if modules[i].Failed && slices.ContainsFunc(slices.Collect(maps.Values(in)), func(t *string) bool { return t != nil }) {
		moduleapi.WriteError(w, http.StatusConflict, "module_failed", "This module failed to start. Its settings can only be reset.")
		return
	}
	texts, removed, keys, problems := map[string]string{}, []string{}, []string{}, map[string]string{}
	for key, text := range in {
		keys = append(keys, key)
		s := slices.IndexFunc(modules[i].Settings, func(s moduleapi.Setting) bool { return s.Env == key && s.Editable })
		switch {
		case s < 0:
			problems[key] = "Not an editable setting."
		case text == nil:
			removed = append(removed, key)
		default:
			if err := modules[i].Settings[s].CheckSaved(*text); err != nil {
				msg := err.Error()
				problems[key] = strings.ToUpper(msg[:1]) + msg[1:] + "."
			}
			texts[key] = *text
		}
	}
	slices.Sort(keys)
	if len(problems) > 0 {
		moduleapi.WriteJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "invalid_settings",
			"message": "Nothing was saved. Check the marked settings.", "settings": problems})
		return
	}
	if err := h.Store.save(ctx, id, texts, removed, user.ID); err != nil {
		slog.ErrorContext(ctx, "module settings: save failed", "module", id, "error", err)
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to save the settings")
		return
	}
	accessaudit.Emit(ctx, "module settings changed", accessaudit.EventSettingsChanged,
		slog.String(accessaudit.KeyActor, accessaudit.User(user.Email)), slog.String(accessaudit.KeyModule, id),
		slog.String(accessaudit.KeySettings, strings.Join(keys, ",")))
	w.WriteHeader(http.StatusNoContent)
}
