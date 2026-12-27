package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	packspkg "github.com/RapidataAI/poseidon-core/pkg/packs"
)

// AgentProfileSource is a running module's profile, as the profile row in Settings lists it.
type AgentProfileSource struct {
	Module, Title string
	Profile       moduleapi.Profile
}

var (
	profileModels = []string{"opus", "sonnet", "haiku"}
	profileTools  = []string{"Bash", "Edit", "Write", "WebFetch", "WebSearch", "Task"}
)

type profileSkill struct {
	Name        string `json:"name"`
	Pack        string `json:"pack"`
	Description string `json:"description"`
}

type agentProfile struct {
	Name        string               `json:"name"`
	Module      string               `json:"module"`
	ModuleTitle string               `json:"moduleTitle"`
	Pack        string               `json:"pack"`
	Rev         int64                `json:"rev"`
	Web         bool                 `json:"web"`
	Allow       profileAllow         `json:"allow"`
	Spec        packspkg.ProfileSpec `json:"spec"`
	Agents      string               `json:"agents"`
	CanEdit     bool                 `json:"canEdit"`
	Available   []profileSkill       `json:"available"`
	UpdatedBy   string               `json:"updatedBy,omitempty"`
	UpdatedAt   string               `json:"updatedAt,omitempty"`
}

type profileAllow struct {
	MCP     []string `json:"mcp"`
	Secrets []string `json:"secrets"`
}

// HandleAgentProfiles routes GET /api/agent-profiles and PUT /api/agent-profiles/{name}: every
// profile a running module keeps in a pack, and a person's edit of one as a revision of that pack.
func (h *Handler) HandleAgentProfiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.profileCaller(w, r)
	if !ok {
		return
	}
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/agent-profiles"), "/")
	switch {
	case name == "" && r.Method == http.MethodGet:
		h.listAgentProfiles(w, r, userID)
	case name != "" && r.Method == http.MethodPut:
		h.saveAgentProfile(w, r, userID, name)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) sources() []AgentProfileSource {
	if h.agentProfiles == nil {
		return nil
	}
	return slices.DeleteFunc(h.agentProfiles(), func(s AgentProfileSource) bool { return s.Profile.Pack == "" })
}

func (h *Handler) listAgentProfiles(w http.ResponseWriter, r *http.Request, userID string) {
	ctx := r.Context()
	cat, _ := h.packCatalog.Overlay(ctx, h.members)
	entries := cat.Entries(h.packs.OrgName(), "")

	out := []agentProfile{}
	for _, src := range h.sources() {
		p := src.Profile
		ap := agentProfile{Name: p.Name, Module: src.Module, ModuleTitle: src.Title, Pack: p.Pack, Web: p.Web,
			Allow:     profileAllow{MCP: nonNil(p.Allow.MCP), Secrets: nonNil(p.Allow.Secrets)},
			CanEdit:   h.members.CanPublish(ctx, userID, p.Pack),
			Available: profileSkills(entries, p.Pack)}
		if err := h.fillProfile(r, &ap); err != nil {
			slog.ErrorContext(ctx, "agent profiles: read failed", "profile", p.Name, "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to load profiles")
			return
		}
		ap.Spec = listedSpec(ap.Spec)
		out = append(out, ap)
	}
	writeJSON(w, map[string]any{"profiles": out, "models": profileModels, "tools": profileTools,
		"catalog": h.grantCatalog(r, userID)})
}

// fillProfile reads ap's profile.yaml and AGENTS.md at its pack's newest revision.
func (h *Handler) fillProfile(r *http.Request, ap *agentProfile) error {
	ctx := r.Context()
	live, err := h.members.LatestLive(ctx, []string{ap.Pack})
	if err != nil {
		return err
	}
	rev, ok := live[ap.Pack]
	if !ok {
		return nil
	}
	tree, _, err := h.members.Tree(ctx, ap.Pack, rev.Rev)
	if err != nil {
		return err
	}
	ap.Rev = rev.Rev
	dir := packspkg.ProfilesDir + "/" + ap.Name + "/"
	if b, ok := tree[dir+"profile.yaml"]; ok {
		if ap.Spec, err = packspkg.ParseProfileSpec(b); err != nil {
			return fmt.Errorf("%sprofile.yaml: %w", dir, err)
		}
	}
	ap.Agents = string(tree[dir+"AGENTS.md"])
	if revs, err := h.members.Revisions(ctx, ap.Pack); err == nil && len(revs) > 0 {
		ap.UpdatedBy, ap.UpdatedAt = revs[0].AuthorEmail, revs[0].CreatedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return nil
}

// profileSkills are the skills a profile in home may name: platform's, org's and home's.
func profileSkills(entries []packs.Entry, home string) []profileSkill {
	out := []profileSkill{}
	for _, e := range entries {
		if e.Scope != string(packspkg.ScopePlatform) && e.Scope != string(packspkg.ScopeOrg) && e.Name != home {
			continue
		}
		for _, s := range e.Skills {
			out = append(out, profileSkill{Name: s.Name, Pack: e.Name, Description: s.Description})
		}
	}
	return out
}

func (h *Handler) saveAgentProfile(w http.ResponseWriter, r *http.Request, userID, name string) {
	ctx := r.Context()
	i := slices.IndexFunc(h.sources(), func(s AgentProfileSource) bool { return s.Profile.Name == name })
	if i < 0 {
		writeJSONError(w, http.StatusNotFound, "not_found", "no running module keeps a profile by that name in a pack")
		return
	}
	pack := h.sources()[i].Profile.Pack
	if !h.members.CanPublish(ctx, userID, pack) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(pack))
		return
	}
	var req struct {
		BaseRev int64                `json:"baseRev"`
		Spec    packspkg.ProfileSpec `json:"spec"`
		Agents  string               `json:"agents"`
		Message string               `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, packspkg.MaxPackBytes)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	for _, l := range []*[]string{&req.Spec.Skills, &req.Spec.MCP, &req.Spec.Secrets, &req.Spec.Deny} {
		sort.Strings(*l)
	}
	y, err := yaml.Marshal(req.Spec)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	dir := packspkg.ProfilesDir + "/" + name + "/"
	yamlBody, agents := string(y), req.Agents
	rev, err := h.members.Publish(ctx, pack, req.BaseRev,
		map[string]*string{dir + "profile.yaml": &yamlBody, dir + "AGENTS.md": &agents},
		packs.Author{ID: userID, Kind: packs.KindHuman}, req.Message, h.packCatalog.ImageTree)
	writePublishResult(w, r, pack, userID, dir, rev, err)
}

// listedSpec sends a list profile.yaml leaves out as [], never null: the dashboard reads its length.
func listedSpec(s packspkg.ProfileSpec) packspkg.ProfileSpec {
	s.Skills, s.MCP, s.Secrets, s.Deny = nonNil(s.Skills), nonNil(s.MCP), nonNil(s.Secrets), nonNil(s.Deny)
	return s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// grantCatalog is every secret name and MCP server the caller's own sessions get, so a profile's
// page shows what its module does not allow too; the values never leave the gateway.
func (h *Handler) grantCatalog(r *http.Request, userID string) profileAllow {
	ctx := r.Context()
	out := profileAllow{MCP: []string{}, Secrets: []string{}}
	if h.secrets.Enabled() {
		if es, err := h.secrets.List(ctx, userID); err == nil {
			for _, e := range es {
				out.Secrets = append(out.Secrets, e.Name)
			}
		}
	}
	if h.mcp != nil {
		if servers, err := h.mcp.ForUser(ctx, userID); err == nil {
			for id := range servers {
				out.MCP = append(out.MCP, id)
			}
		}
	}
	slices.Sort(out.Secrets)
	slices.Sort(out.MCP)
	out.Secrets, out.MCP = slices.Compact(out.Secrets), slices.Compact(out.MCP)
	return out
}
