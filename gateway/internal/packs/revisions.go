package packs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// Revision states and author kinds, as stored in pack_revisions.
const (
	StateLive      = "live"
	StateProposed  = "proposed"
	StateRejected  = "rejected"
	StateApproved  = "approved"
	StateOutdated  = "outdated"
	StateWithdrawn = "withdrawn"
	KindHuman      = "human"
	KindAgent      = "agent"
	KindSystem     = "system"
)

var packName = regexp.MustCompile(`^(org|user)/[a-z0-9][a-z0-9-]*$`)

// ErrInvalidPack is a publish to a malformed pack name.
var ErrInvalidPack = errors.New("invalid pack")

// ErrAgentProposes refuses an agent's live publish that touches a Store.ApprovalPaths file: a person decides those.
var ErrAgentProposes = errors.New("an agent only proposes a change to these files; a person approves it")

// DefaultApprovalPaths are the pack files that decide what a session may reach. An agent's change to a
// file under Store.ApprovalPaths waits for a person (a proposal); its change to any other goes live at once.
var DefaultApprovalPaths = []string{"mcp/", packs.ProfilesDir + "/"}

// needsApproval reports whether next adds, changes or removes a file under paths, including any skill
// referenced by a profile in prev, next, or extra live packs when profiles/ is gated.
func needsApproval(paths []string, prev, next packs.Tree, extra ...packs.Tree) bool {
	if len(paths) == 0 {
		return false
	}
	prefixes := paths
	if slices.Contains(paths, packs.ProfilesDir+"/") {
		all := make([]packs.Tree, 0, 2+len(extra))
		all = append(all, prev, next)
		all = append(all, extra...)
		prefixes = appendProfileSkillPrefixes(paths, all...)
	}
	for p := range changedPaths(prev, next) {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(p, prefix) }) {
			return true
		}
	}
	return false
}

func loadOtherLiveOrgTrees(ctx context.Context, q *sqlc.Queries, skipPack string) ([]packs.Tree, error) {
	rows, err := q.AllLatestLiveRevisions(ctx)
	if err != nil {
		return nil, err
	}
	var out []packs.Tree
	for _, r := range rows {
		if r.Pack == skipPack || !strings.HasPrefix(r.Pack, "org/") {
			continue
		}
		t, err := revisionTree(ctx, q, r.Pack, r.Rev)
		if err != nil {
			return nil, err
		}
		if hasProfiles(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// appendProfileSkillPrefixes adds skills/<name>/ for every skill referenced by profiles/*/profile.yaml in trees.
func appendProfileSkillPrefixes(paths []string, trees ...packs.Tree) []string {
	out := slices.Clone(paths)
	seen := map[string]bool{}
	for _, t := range trees {
		for p, b := range t {
			rest, ok := strings.CutPrefix(p, packs.ProfilesDir+"/")
			if !ok {
				continue
			}
			name, file, ok := strings.Cut(rest, "/")
			if !ok || name == "" || file != "profile.yaml" {
				continue
			}
			spec, err := packs.ParseProfileSpec(b)
			if err != nil {
				continue
			}
			for _, sk := range spec.Skills {
				if sk = strings.TrimSpace(sk); sk != "" && !seen[sk] {
					seen[sk] = true
					out = append(out, "skills/"+sk+"/")
				}
			}
		}
	}
	return out
}

// ValidPackName reports whether name is an org or user pack name.
func ValidPackName(name string) bool { return packName.MatchString(name) }

// Author is who publishes a revision: a person's users.id, "" for Poseidon's own (KindSystem).
type Author struct {
	ID     string
	Kind   string // KindHuman | KindAgent | KindSystem
	Vessel string
}

// Revision is one pack_revisions row; AuthorEmail is the author's address when they wrote it.
type Revision struct {
	Pack        string    `json:"pack"`
	Rev         int64     `json:"rev"`
	ParentRev   int64     `json:"parentRev,omitempty"`
	State       string    `json:"state"`
	AuthorID    string    `json:"authorId,omitempty"`
	AuthorEmail string    `json:"authorEmail"`
	AuthorKind  string    `json:"authorKind"`
	Vessel      string    `json:"vessel,omitempty"`
	Message     string    `json:"message"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"createdAt"`
	// SessionKey is the chat a proposal came from; DecidedBy/DecidedAt settle it, and AppliedRev is
	// the live revision an approval published.
	SessionKey string     `json:"sessionKey,omitempty"`
	DecidedBy  string     `json:"decidedBy,omitempty"`
	DecidedAt  *time.Time `json:"decidedAt,omitempty"`
	AppliedRev int64      `json:"appliedRev,omitempty"`
	// Warnings are the lint warnings the published revision carries; none block it.
	Warnings []string `json:"warnings,omitempty"`
}

// StaleError is a publish whose base is not the newest live revision; the caller re-applies.
type StaleError struct {
	Current int64
	Files   packs.Tree
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("base revision is stale; newest live is %d", e.Current)
}

// LintError is a publish the pack linter refused.
type LintError struct{ Findings []packs.Finding }

func (e *LintError) Error() string {
	msgs := make([]string, 0, len(e.Findings))
	for _, f := range e.Findings {
		msgs = append(msgs, f.String())
	}
	return "lint: " + strings.Join(msgs, "; ")
}

// ImageTree returns the image's copy of a pack, the base of its first store revision.
type ImageTree func(pack string) (packs.Tree, bool)

// Publish writes a new live revision of pack: baseRev's files (0 = the image copy) with
// changes applied, a nil value deleting the path.
func (s *Store) Publish(ctx context.Context, pack string, baseRev int64, changes map[string]*string,
	a Author, message string, image ImageTree) (Revision, error) {
	for p := range changes {
		if !packs.ValidPath(p) {
			return Revision{}, &LintError{Findings: []packs.Finding{{Pack: pack, Path: p, Msg: "invalid path"}}}
		}
	}
	r, _, err := s.publish(ctx, pack, baseRev, func(t packs.Tree) packs.Tree { return applyChanges(t, changes) },
		a, message, image, StateLive, "")
	return r, err
}

// PublishAsAgent writes an agent's change: live at once, unless it touches a Store.ApprovalPaths file, when the
// whole change is a proposal no session loads until a person approves it (Decide). sessionKey names the
// chat to tell of the decision; earlier pending proposals from the same session on overlapping files are withdrawn.
func (s *Store) PublishAsAgent(ctx context.Context, pack string, baseRev int64, changes map[string]*string,
	a Author, sessionKey, message string, image ImageTree) (Revision, []int64, error) {
	for p := range changes {
		if !packs.ValidPath(p) {
			return Revision{}, nil, &LintError{Findings: []packs.Finding{{Pack: pack, Path: p, Msg: "invalid path"}}}
		}
	}
	return s.publish(ctx, pack, baseRev, func(t packs.Tree) packs.Tree { return applyChanges(t, changes) },
		a, message, image, stateByPath, sessionKey)
}

// ProposeAsAgent writes an agent's change as a proposal whatever it touches: the person it acts for may not
// publish the pack, so one who may decides it (CanPropose).
func (s *Store) ProposeAsAgent(ctx context.Context, pack string, baseRev int64, changes map[string]*string,
	a Author, sessionKey, message string, image ImageTree) (Revision, []int64, error) {
	for p := range changes {
		if !packs.ValidPath(p) {
			return Revision{}, nil, &LintError{Findings: []packs.Finding{{Pack: pack, Path: p, Msg: "invalid path"}}}
		}
	}
	return s.publish(ctx, pack, baseRev, func(t packs.Tree) packs.Tree { return applyChanges(t, changes) },
		a, message, image, StateProposed, sessionKey)
}

// stateByPath lets publish pick live or proposed from what the change touches.
const stateByPath = ""

// Replace publishes tree as pack's whole new revision: files it lacks are deleted.
func (s *Store) Replace(ctx context.Context, pack string, baseRev int64, tree packs.Tree,
	a Author, message string, image ImageTree) (Revision, error) {
	for p := range tree {
		if !packs.ValidPath(p) {
			return Revision{}, &LintError{Findings: []packs.Finding{{Pack: pack, Path: p, Msg: "invalid path"}}}
		}
	}
	r, _, err := s.publish(ctx, pack, baseRev, func(packs.Tree) packs.Tree { return maps.Clone(tree) }, a, message, image,
		StateLive, "")
	return r, err
}

func applyChanges(t packs.Tree, changes map[string]*string) packs.Tree {
	next := maps.Clone(t)
	for p, c := range changes {
		if c == nil {
			delete(next, p)
		} else {
			next[p] = []byte(trimExtraTrailingNewlines(*c))
		}
	}
	return next
}

// trimExtraTrailingNewlines keeps at most one final newline: agents read a file with `jq -r`, which adds
// one, and send it back verbatim, so without this every edit grows the file by a blank line.
func trimExtraTrailingNewlines(c string) string {
	if t := strings.TrimRight(c, "\n"); len(t) < len(c) {
		return t + "\n"
	}
	return c
}

func (s *Store) publish(ctx context.Context, pack string, baseRev int64, mutate func(packs.Tree) packs.Tree,
	a Author, message string, image ImageTree, state, sessionKey string) (Revision, []int64, error) {
	if !ValidPackName(pack) {
		return Revision{}, nil, fmt.Errorf("%w: %q is not an org or user pack", ErrInvalidPack, pack)
	}
	var r Revision
	var withdrawn []int64
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		latest, tree, err := liveTree(ctx, q, pack, image)
		if err != nil {
			return err
		}
		if baseRev != latest {
			return &StaleError{Current: latest, Files: tree}
		}
		next := mutate(tree)
		var protected bool
		if state == stateByPath || (a.Kind == KindAgent && state == StateLive) {
			var extra []packs.Tree
			if strings.HasPrefix(pack, "org/") && slices.Contains(s.ApprovalPaths, packs.ProfilesDir+"/") {
				extra, err = loadOtherLiveOrgTrees(ctx, q, pack)
				if err != nil {
					return err
				}
			}
			protected = needsApproval(s.ApprovalPaths, tree, next, extra...)
		}
		switch {
		case state == stateByPath && protected:
			state = StateProposed
		case state == stateByPath:
			state, sessionKey = StateLive, ""
		case a.Kind == KindAgent && state == StateLive && protected:
			return ErrAgentProposes
		}
		r, err = insertRevision(ctx, q, pack, latest, next, a, message, image, state, sessionKey)
		if err != nil || state != StateProposed || a.Vessel == "" {
			return err
		}
		withdrawn, err = supersedeProposals(ctx, q, pack, r.Rev, a.Vessel, sessionKey, changedPaths(tree, next), image)
		return err
	})
	return r, withdrawn, err
}

func (s *Store) inTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	tx, err := s.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// liveTree is pack's newest live revision and its files; with none, 0 and the image copy.
func liveTree(ctx context.Context, q *sqlc.Queries, pack string, image ImageTree) (int64, packs.Tree, error) {
	latest, err := latestLive(ctx, q, pack)
	if err != nil {
		return 0, nil, err
	}
	if latest > 0 {
		t, err := revisionTree(ctx, q, pack, latest)
		return latest, t, err
	}
	var t packs.Tree
	if image != nil {
		t, _ = image(pack)
	}
	if t == nil {
		t = packs.Tree{}
	}
	return 0, t, nil
}

// insertRevision lints next and records it as pack's next revision on parent, in state.
func insertRevision(ctx context.Context, q *sqlc.Queries, pack string, parent int64, next packs.Tree, a Author,
	message string, image ImageTree, state, sessionKey string) (Revision, error) {
	if next == nil {
		next = packs.Tree{}
	}
	next = next.WithoutCatalog()
	warnings, err := lintTree(pack, next)
	if err != nil {
		return Revision{}, err
	}
	if err := lintProfiles(ctx, q, image, pack, next); err != nil {
		return Revision{}, err
	}
	budget, err := lintContextBudget(ctx, q, image, pack, next)
	if err != nil {
		return Revision{}, err
	}
	author, err := authorUUID(a)
	if err != nil {
		return Revision{}, err
	}
	rev, err := q.NextRev(ctx, pack)
	if err != nil {
		return Revision{}, err
	}
	r := Revision{Pack: pack, Rev: rev, ParentRev: parent, State: state, AuthorID: a.ID,
		AuthorKind: a.Kind, Vessel: a.Vessel, Message: message, SHA256: next.Hash(), SessionKey: sessionKey}
	for _, f := range append(warnings, budget...) {
		r.Warnings = append(r.Warnings, f.String())
	}
	if r.AuthorEmail, err = q.InsertRevision(ctx, sqlc.InsertRevisionParams{
		Pack: pack, Rev: rev, ParentRev: nonZero(parent), State: state, AuthorID: author,
		AuthorKind: r.AuthorKind, Vessel: nonEmpty(a.Vessel), Message: message, Sha256: r.SHA256,
		SessionKey: nonEmpty(sessionKey),
	}); err != nil {
		return Revision{}, err
	}
	if err := insertTree(ctx, q, pack, rev, next); err != nil {
		return Revision{}, err
	}
	r.CreatedAt = time.Now()
	return r, nil
}

// insertTree stores rev's files and their blobs in two statements, whatever the tree's size.
func insertTree(ctx context.Context, q *sqlc.Queries, pack string, rev int64, t packs.Tree) error {
	paths, sums, contents := make([]string, 0, len(t)), make([]string, 0, len(t)), make([][]byte, 0, len(t))
	for p, b := range t {
		sum := sha256.Sum256(b)
		paths, sums, contents = append(paths, p), append(sums, hex.EncodeToString(sum[:])), append(contents, b)
	}
	if err := q.InsertBlobs(ctx, sqlc.InsertBlobsParams{Sha256s: sums, Contents: contents}); err != nil {
		return err
	}
	return q.InsertFiles(ctx, sqlc.InsertFilesParams{Pack: pack, Rev: rev, Paths: paths, Blobs: sums})
}

func nonZero(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// lintTree loads the tree as a pack, refuses it on any lint error and returns its warnings.
func lintTree(pack string, t packs.Tree) ([]packs.Finding, error) {
	dir, err := os.MkdirTemp("", "pack-lint-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = packs.RemoveTree(dir) }()
	root := filepath.Join(dir, "p")
	if err := packs.WriteTree(root, t); err != nil {
		return nil, &LintError{Findings: []packs.Finding{{Pack: pack, Msg: err.Error()}}}
	}
	p, err := packs.Load(root, pack)
	if err != nil {
		return nil, &LintError{Findings: []packs.Finding{{Pack: pack, Msg: err.Error()}}}
	}
	fs := packs.Lint(p)
	if errs := packs.Errors(fs); len(errs) > 0 {
		return nil, &LintError{Findings: errs}
	}
	return fs, nil
}

// lintContextBudget warns when the platform image, every live org pack and pack at next load more
// always-on text together than a harness takes.
func lintContextBudget(ctx context.Context, q *sqlc.Queries, image ImageTree, pack string, next packs.Tree) ([]packs.Finding, error) {
	rows, err := q.AllLatestLiveRevisions(ctx)
	if err != nil {
		return nil, err
	}
	trees := map[string]packs.Tree{pack: next}
	for _, r := range rows {
		if _, ok := trees[r.Pack]; ok || !strings.HasPrefix(r.Pack, "org/") {
			continue
		}
		if trees[r.Pack], err = revisionTree(ctx, q, r.Pack, r.Rev); err != nil {
			return nil, err
		}
	}
	if image != nil {
		if t, ok := image(string(packs.ScopePlatform)); ok {
			trees[string(packs.ScopePlatform)] = t
		}
	}
	dir, err := os.MkdirTemp("", "pack-budget-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = packs.RemoveTree(dir) }()
	for name, t := range trees {
		if err := packs.WriteTree(filepath.Join(dir, packs.RelDir(name)), t); err != nil {
			return nil, err
		}
	}
	ps, err := packs.LoadAll(dir)
	if err != nil {
		return nil, err
	}
	return packs.LintRenderedContext(ps), nil
}

// lintProfiles refuses a publish that would leave a profile in an org pack naming a skill no pack it
// reaches ships, with pack at next and every other org pack at its newest live revision.
func lintProfiles(ctx context.Context, q *sqlc.Queries, image ImageTree, pack string, next packs.Tree) error {
	if strings.HasPrefix(pack, "user/") {
		return nil
	}
	rows, err := q.AllLatestLiveRevisions(ctx)
	if err != nil {
		return err
	}
	trees := map[string]packs.Tree{pack: next}
	for _, r := range rows {
		if _, ok := trees[r.Pack]; ok || !strings.HasPrefix(r.Pack, "org/") {
			continue
		}
		if trees[r.Pack], err = revisionTree(ctx, q, r.Pack, r.Rev); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(trees)), hasProfiles) {
		return nil
	}
	if image != nil {
		if t, ok := image(string(packs.ScopePlatform)); ok {
			trees[string(packs.ScopePlatform)] = t
		}
	}
	dir, err := os.MkdirTemp("", "pack-profiles-")
	if err != nil {
		return err
	}
	defer func() { _ = packs.RemoveTree(dir) }()
	for name, t := range trees {
		if err := packs.WriteTree(filepath.Join(dir, packs.RelDir(name)), t); err != nil {
			return err
		}
	}
	ps, err := packs.LoadAll(dir)
	if err != nil {
		return err
	}
	if fs := packs.LintProfiles(ps); len(fs) > 0 {
		return &LintError{Findings: fs}
	}
	return nil
}

func hasProfiles(t packs.Tree) bool {
	for p := range t {
		if strings.HasPrefix(p, packs.ProfilesDir+"/") {
			return true
		}
	}
	return false
}

func latestLive(ctx context.Context, q *sqlc.Queries, pack string) (int64, error) {
	rows, err := q.LatestLiveRevisions(ctx, []string{pack})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].Rev, nil
}

func revisionTree(ctx context.Context, q *sqlc.Queries, pack string, rev int64) (packs.Tree, error) {
	rows, err := q.RevisionFiles(ctx, sqlc.RevisionFilesParams{Pack: pack, Rev: rev})
	if err != nil {
		return nil, err
	}
	t := packs.Tree{}
	for _, r := range rows {
		t[r.Path] = r.Content
	}
	return t, nil
}

// ErrNoRevision is a pack@rev the store does not hold.
var ErrNoRevision = packs.ErrNoRevision

// Tree returns one revision's files and its recorded sha256.
func (s *Store) Tree(ctx context.Context, pack string, rev int64) (packs.Tree, string, error) {
	row, err := s.q.GetRevision(ctx, sqlc.GetRevisionParams{Pack: pack, Rev: rev})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNoRevision
	}
	if err != nil {
		return nil, "", err
	}
	t, err := revisionTree(ctx, s.q, pack, rev)
	return t, row.Sha256, err
}

// Revisions lists a pack's history, newest first.
func (s *Store) Revisions(ctx context.Context, pack string) ([]Revision, error) {
	return listRevisions(ctx, s.q, pack)
}

func listRevisions(ctx context.Context, q *sqlc.Queries, pack string) ([]Revision, error) {
	rows, err := q.ListRevisions(ctx, pack)
	if err != nil {
		return nil, err
	}
	out := make([]Revision, 0, len(rows))
	for _, r := range rows {
		out = append(out, revisionFromRow(r))
	}
	return out, nil
}

// authorUUID is a's users.id; only Poseidon's own revisions have none.
func authorUUID(a Author) (pgtype.UUID, error) {
	if a.Kind == KindSystem && a.ID == "" {
		return pgtype.UUID{}, nil
	}
	id, err := db.ParseUUID(a.ID)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("packs: author %q is not a user id: %w", a.ID, err)
	}
	return id, nil
}

func revisionFromRow(r sqlc.PackRevision) Revision {
	rev := Revision{Pack: r.Pack, Rev: r.Rev, State: r.State, AuthorEmail: r.AuthorEmail,
		AuthorKind: r.AuthorKind, Message: r.Message, SHA256: r.Sha256, CreatedAt: r.CreatedAt.Time}
	for dst, src := range map[*string]*string{&rev.Vessel: r.Vessel, &rev.SessionKey: r.SessionKey, &rev.DecidedBy: r.DecidedBy} {
		if src != nil {
			*dst = *src
		}
	}
	if r.AuthorID.Valid {
		rev.AuthorID = db.FormatUUID(r.AuthorID)
	}
	if r.ParentRev != nil {
		rev.ParentRev = *r.ParentRev
	}
	if r.AppliedRev != nil {
		rev.AppliedRev = *r.AppliedRev
	}
	if r.DecidedAt.Valid {
		t := r.DecidedAt.Time
		rev.DecidedAt = &t
	}
	return rev
}

// FileChange is one file a revision added, removed or modified against its parent.
type FileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // added | removed | modified
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Binary bool   `json:"binary,omitempty"`
}

// Changes lists what rev changed against the revision it was published on; a first revision adds everything.
func (s *Store) Changes(ctx context.Context, pack string, rev int64) (Revision, []FileChange, error) {
	return revisionChanges(ctx, s.q, pack, rev)
}

func revisionChanges(ctx context.Context, q *sqlc.Queries, pack string, rev int64) (Revision, []FileChange, error) {
	row, err := q.GetRevision(ctx, sqlc.GetRevisionParams{Pack: pack, Rev: rev})
	if errors.Is(err, pgx.ErrNoRows) {
		return Revision{}, nil, ErrNoRevision
	}
	if err != nil {
		return Revision{}, nil, err
	}
	r := revisionFromRow(row)
	after, err := revisionTree(ctx, q, pack, rev)
	if err != nil {
		return Revision{}, nil, err
	}
	before := packs.Tree{}
	if row.ParentRev != nil {
		if before, err = revisionTree(ctx, q, pack, r.ParentRev); err != nil {
			return Revision{}, nil, err
		}
	}
	var out []FileChange
	for p, b := range after {
		a, had := before[p]
		switch {
		case !had:
			out = append(out, textChange(p, "added", nil, b))
		case !bytes.Equal(a, b):
			out = append(out, textChange(p, "modified", a, b))
		}
	}
	for p, a := range before {
		if _, ok := after[p]; !ok {
			out = append(out, textChange(p, "removed", a, nil))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return r, out, nil
}

func textChange(path, status string, before, after []byte) FileChange {
	if !utf8.Valid(before) || !utf8.Valid(after) {
		return FileChange{Path: path, Status: status, Binary: true}
	}
	return FileChange{Path: path, Status: status, Before: string(before), After: string(after)}
}

// LatestLive maps each named pack to its newest live revision; packs with none are absent.
func (s *Store) LatestLive(ctx context.Context, names []string) (map[string]Revision, error) {
	return latestLiveMap(ctx, s.q, names)
}

func latestLiveMap(ctx context.Context, q *sqlc.Queries, names []string) (map[string]Revision, error) {
	rows, err := q.LatestLiveRevisions(ctx, names)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Revision, len(rows))
	for _, r := range rows {
		out[r.Pack] = Revision{Pack: r.Pack, Rev: r.Rev, SHA256: r.Sha256, State: StateLive}
	}
	return out, nil
}

// CanPublish reports whether userID may publish pack live: an org pack core.manage-org-pack, a user pack only
// its owner. Every vessel loads the org pack, so it is not open to all.
func (s *Store) CanPublish(ctx context.Context, userID, pack string) bool {
	if strings.TrimSpace(userID) == "" {
		return false
	}
	if strings.HasPrefix(pack, "user/") {
		return pack == UserPack(userID)
	}
	if !strings.HasPrefix(pack, "org/") {
		return false
	}
	return s.can(ctx, userID, moduleapi.PermManageOrgPack)
}

// CanPropose reports whether an agent acting for userID may propose a change to pack it may not publish:
// anyone may to an org pack, and an admin decides it.
func CanPropose(userID, pack string) bool {
	return strings.TrimSpace(userID) != "" && strings.HasPrefix(pack, "org/")
}

// CanRead reports whether userID may read pack's files and history: a user or memory pack is its
// owner's alone.
func CanRead(userID, pack string) bool {
	if strings.TrimSpace(userID) == "" {
		return false
	}
	switch {
	case strings.HasPrefix(pack, "user/"):
		return pack == UserPack(userID)
	case strings.HasPrefix(pack, "memory/"):
		return pack == MemoryPack(userID)
	}
	return true
}

// ErrSkillExists refuses moving a skill into a pack that already ships one by that name.
var ErrSkillExists = errors.New("the target pack already has a skill by that name")

// ErrNoSkill is a move of a skill the source pack does not ship.
var ErrNoSkill = errors.New("no such skill in that pack")

// MoveSkill publishes skills/<skill>/ from one pack into another, then deletes it from the source
// unless keep. Two revisions, target first: a failure in between leaves a copy, never a loss.
func (s *Store) MoveSkill(ctx context.Context, from, to, skill string, fromBase, toBase int64, keep bool,
	a Author, image ImageTree) (Revision, Revision, error) {
	if !packs.ValidPath("skills/" + skill + "/SKILL.md") {
		return Revision{}, Revision{}, ErrNoSkill
	}
	src, err := s.LiveTree(ctx, from, image)
	if err != nil {
		return Revision{}, Revision{}, err
	}
	dst, err := s.LiveTree(ctx, to, image)
	if err != nil {
		return Revision{}, Revision{}, err
	}
	prefix := "skills/" + skill + "/"
	add, del := map[string]*string{}, map[string]*string{}
	for p, b := range src {
		if strings.HasPrefix(p, prefix) {
			c := string(b)
			add[p], del[p] = &c, nil
		}
	}
	if add[prefix+"SKILL.md"] == nil {
		return Revision{}, Revision{}, ErrNoSkill
	}
	for p := range dst {
		if strings.HasPrefix(p, prefix) {
			return Revision{}, Revision{}, ErrSkillExists
		}
	}
	verb := "move"
	if keep {
		verb = "copy"
	}
	in, err := s.Publish(ctx, to, toBase, add, a, fmt.Sprintf("%s %s from %s", verb, skill, from), image)
	if err != nil || keep {
		return Revision{}, in, err
	}
	out, err := s.Publish(ctx, from, fromBase, del, a, fmt.Sprintf("move %s to %s", skill, to), image)
	return out, in, err
}

// LiveTree is pack's newest live tree, else its image copy.
func (s *Store) LiveTree(ctx context.Context, pack string, image ImageTree) (packs.Tree, error) {
	rev, err := latestLive(ctx, s.q, pack)
	if err != nil {
		return nil, err
	}
	if rev > 0 {
		return revisionTree(ctx, s.q, pack, rev)
	}
	if image != nil {
		if t, ok := image(pack); ok {
			return t, nil
		}
	}
	return packs.Tree{}, nil
}
