package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Renovate triage fires only on a head commit a triaged bot wrote: a failing push from the triage
// session is that session's to handle, and the per-PR budget lives in Postgres.

const (
	// MaxRenovateTriages is the lifetime number of triage sessions per PR.
	MaxRenovateTriages = 2
)

// RenovatePR is one PR a failing commit belongs to.
type RenovatePR struct {
	Number  int
	State   string // open | closed
	Author  string
	Title   string
	URL     string
	HeadRef string
	HeadSHA string
}

// RenovateOwners are the logins a repo names as its Renovate owners, in the
// order the triage owner is resolved: renovate.json reviewers, then assignees,
// then the CODEOWNERS `*` owners.
type RenovateOwners struct {
	Reviewers  []string
	Assignees  []string
	CodeOwners []string
}

// RenovateGitHub is the GitHub read surface the trigger needs.
type RenovateGitHub interface {
	PullRequestsForCommit(ctx context.Context, repo, sha string) ([]RenovatePR, error)
	CommitAuthorLogin(ctx context.Context, repo, sha string) (string, error)
	RenovateOwners(ctx context.Context, repo string) (RenovateOwners, error)
}

// TriageLedger is the persisted per-PR budget (renovatetriage.Store).
type TriageLedger interface {
	Claim(ctx context.Context, repo string, number int, headSHA string, maxSessions int) (bool, error)
	Release(ctx context.Context, repo string, number int, headSHA string) error
	Bind(ctx context.Context, repo string, number int, headSHA, vessel string) error
	LastVessel(ctx context.Context, repo string, number int) (string, error)
}

// RenovateTriage is the trigger for failing PRs of Renovate and other bots; its CheckSuiteCompleted
// subscribes to the VCS bus, which the webhook publishes every completed check suite to.
type RenovateTriage struct {
	GitHub RenovateGitHub
	Ledger TriageLedger
	// Spawn starts the triage session, as the webhook's mention spawns do.
	Spawn SessionSpawner
	// Identity resolves the Renovate owners' logins to the people who linked them; nil resolves none.
	Identity GitHubIdentity
	// SessionReachable reports whether a prompt can still reach the PR's earlier triage vessel, asleep
	// or idle too: it is linked to the PR, so the PR alert wakes it and a second session would duplicate it.
	SessionReachable func(ctx context.Context, vessel string) bool
	// LinkSpawned links the new vessel to the PR so reviews and comments on it
	// route back into the session. Optional.
	LinkSpawned func(ctx context.Context, vessel, repo string, number int, url string) error
	// DefaultOwner is who owns the session when no Renovate owner linked their account; ok false
	// (or nil) skips such a PR.
	DefaultOwner func(ctx context.Context) (userID string, ok bool)
	// BotLogins are the logins whose PRs are triaged.
	BotLogins []string
}

func (t *RenovateTriage) isTriagedBot(login string) bool {
	return slices.ContainsFunc(t.BotLogins, func(bot string) bool { return strings.EqualFold(login, bot) })
}

// failedSuiteConclusions are the check_suite conclusions that mean "CI is red".
// cancelled is left out: it is what a superseded run reports when the bot
// pushes again.
var failedSuiteConclusions = map[string]bool{"failure": true, "timed_out": true, "startup_failure": true}

// CheckSuiteCompleted triages each open bot PR a failed suite's commit heads. Only a
// failed suite GitHub ties to a PR reaches the GitHub API: green suites and main pushes stay off it.
func (t *RenovateTriage) CheckSuiteCompleted(ctx context.Context, ev moduleapi.CheckSuiteEvent) error {
	if failedSuiteConclusions[ev.Conclusion] && len(ev.PRNumbers) > 0 {
		t.triage(ctx, ev.Repo, ev.SHA, ev.App)
	}
	return nil
}

// triage resolves the failing commit's PRs and spawns a session for each open bot PR
// it heads.
func (t *RenovateTriage) triage(ctx context.Context, repo, sha, suite string) {
	prs, err := t.GitHub.PullRequestsForCommit(ctx, repo, sha)
	if err != nil {
		slog.ErrorContext(ctx, "renovate-triage: list PRs for commit failed", "error", err, "repo", repo, "sha", sha)
		return
	}
	var targets []RenovatePR
	for _, pr := range prs {
		// A PR whose head moved on is judged by the newer commit's own suites.
		if pr.State == "open" && t.isTriagedBot(pr.Author) && pr.HeadSHA == sha {
			targets = append(targets, pr)
		}
	}
	if len(targets) == 0 {
		return
	}
	author, err := t.GitHub.CommitAuthorLogin(ctx, repo, sha)
	if err != nil {
		slog.ErrorContext(ctx, "renovate-triage: read commit author failed", "error", err, "repo", repo, "sha", sha)
		return
	}
	if !t.isTriagedBot(author) {
		slog.InfoContext(ctx, "renovate-triage: head commit not a triaged bot's; skipping",
			"repo", repo, "sha", sha, "author", author)
		return
	}
	for _, pr := range targets {
		t.triagePR(ctx, repo, sha, suite, pr)
	}
}

func (t *RenovateTriage) triagePR(ctx context.Context, repo, sha, suite string, pr RenovatePR) {
	log := slog.With("repo", repo, "number", pr.Number, "sha", sha)

	last, err := t.Ledger.LastVessel(ctx, repo, pr.Number)
	if err != nil {
		log.ErrorContext(ctx, "renovate-triage: ledger read failed", "error", err)
		return
	}
	if last != "" && t.SessionReachable != nil && t.SessionReachable(ctx, last) {
		log.InfoContext(ctx, "renovate-triage: PR already has a triage session; skipping", "vessel", last)
		return
	}

	owners, err := t.GitHub.RenovateOwners(ctx, repo)
	if err != nil {
		log.WarnContext(ctx, "renovate-triage: reading Renovate owners failed; using default owner", "error", err)
	}
	owner, ok := resolveTriageOwner(ctx, owners, t.Identity, t.DefaultOwner)
	if !ok {
		log.WarnContext(ctx, "renovate-triage: no linked owner and no default owner configured; skipping")
		return
	}

	claimed, err := t.Ledger.Claim(ctx, repo, pr.Number, sha, MaxRenovateTriages)
	if err != nil {
		log.ErrorContext(ctx, "renovate-triage: claim failed", "error", err)
		return
	}
	if !claimed {
		log.InfoContext(ctx, "renovate-triage: budget spent or commit already triaged; skipping")
		return
	}

	prompt := buildRenovateTriagePrompt(repo, pr, sha, suite, owner.Reviewers)
	name, err := t.Spawn(ctx, prompt, owner.ID)
	if err != nil {
		log.ErrorContext(ctx, "renovate-triage: spawn failed", "error", err, "owner", owner.ID)
		if rerr := t.Ledger.Release(ctx, repo, pr.Number, sha); rerr != nil {
			log.ErrorContext(ctx, "renovate-triage: releasing claim failed", "error", rerr)
		}
		return
	}
	log.InfoContext(ctx, "renovate-triage: session spawned", "vessel", name, "owner", owner.ID)
	if err := t.Ledger.Bind(ctx, repo, pr.Number, sha, name); err != nil {
		log.ErrorContext(ctx, "renovate-triage: binding vessel failed", "error", err, "vessel", name)
	}
	if t.LinkSpawned != nil {
		if err := t.LinkSpawned(ctx, name, repo, pr.Number, pr.URL); err != nil {
			log.ErrorContext(ctx, "renovate-triage: linking vessel to PR failed", "error", err, "vessel", name)
		}
	}
}

// triageOwner is who a triage session belongs to and whom it asks for review.
type triageOwner struct {
	ID        string
	Reviewers []string
}

// resolveTriageOwner picks the first linked login across reviewers, assignees and CODEOWNERS, in
// that order, falling back to defaultOwner. The review list is the first non-empty tier, teams included.
func resolveTriageOwner(
	ctx context.Context, o RenovateOwners, id GitHubIdentity, defaultOwner func(context.Context) (string, bool),
) (triageOwner, bool) {
	var owner triageOwner
	for _, tier := range [][]string{o.Reviewers, o.Assignees, o.CodeOwners} {
		if len(tier) > 0 && owner.Reviewers == nil {
			owner.Reviewers = tier
		}
		for _, login := range tier {
			if owner.ID != "" || id == nil || strings.Contains(login, "/") {
				continue
			}
			if userID, ok := id.Person(ctx, login, 0); ok {
				owner.ID = userID
			}
		}
	}
	if owner.ID == "" {
		if defaultOwner == nil {
			return owner, false
		}
		userID, ok := defaultOwner(ctx)
		if !ok {
			return owner, false
		}
		owner.ID = userID
	}
	return owner, true
}

func buildRenovateTriagePrompt(repo string, pr RenovatePR, sha, suite string, reviewers []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CI failed on `%s`'s PR %s#%d (%q): %s\n\n", pr.Author, repo, pr.Number, pr.Title, pr.URL)
	fmt.Fprintf(&b, "Branch: `%s`, failing head commit: `%s`", pr.HeadRef, sha)
	if suite != "" {
		fmt.Fprintf(&b, ", failing check suite: %s", suite)
	}
	b.WriteString("\n\n")
	if len(reviewers) > 0 {
		fmt.Fprintf(&b, "Owners to request review from: %s\n\n", strings.Join(reviewers, ", "))
	} else {
		b.WriteString("This repo names no owners for bot PRs; mention the session owner in your PR comment " +
			"instead of requesting review.\n\n")
	}
	b.WriteString("If a skill for triaging bot PRs (Renovate's or another's) is available, read it in full first. " +
		"Then triage the PR: re-run a flake once, make a small fix, or post a verdict comment and push nothing. " +
		"Before you push a fix, check how this bot updates its branch. If it keeps commits that are not its own, " +
		"push onto the branch. If it rewrites the branch by force-push, your fix would be lost and could stop " +
		"auto-merge: put it in a PR of its own, carrying the bot's change too if the fix does not work without it, " +
		"and link that in a comment here. Never approve the PR.")
	return b.String()
}

// ParseRenovateOwners reads reviewers and assignees out of a Renovate config
// (JSON or JSON5). `team:x` entries become `<org>/x` team slugs.
func ParseRenovateOwners(raw []byte, org string) (reviewers, assignees []string, err error) {
	var cfg struct {
		Reviewers []string `json:"reviewers"`
		Assignees []string `json:"assignees"`
	}
	if err := json.Unmarshal(json5ToJSON(raw), &cfg); err != nil {
		return nil, nil, err
	}
	norm := func(in []string) []string {
		var out []string
		for _, s := range in {
			s = strings.TrimPrefix(strings.TrimSpace(s), "@")
			if team, ok := strings.CutPrefix(s, "team:"); ok {
				s = org + "/" + team
			}
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return norm(cfg.Reviewers), norm(cfg.Assignees), nil
}

// ParseCodeOwnersDefault returns the owners of the last `*` rule in a
// CODEOWNERS file (the last matching rule wins), with the leading @ stripped.
// Email owners are dropped: they cannot be requested as reviewers.
func ParseCodeOwnersDefault(raw []byte) []string {
	var owners []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "*" {
			continue
		}
		owners = nil
		for _, f := range fields[1:] {
			if login, ok := strings.CutPrefix(f, "@"); ok && login != "" {
				owners = append(owners, login)
			}
		}
	}
	return owners
}

// RenovateConfigPaths are the Renovate config locations read, first hit wins.
var RenovateConfigPaths = []string{"renovate.json", "renovate.json5", ".github/renovate.json", ".renovaterc.json"}

// CodeOwnersPaths are the CODEOWNERS locations GitHub reads, in its order.
var CodeOwnersPaths = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// LoadRenovateOwners reads a repo's Renovate owners from its default branch
// through read, which returns an error for a missing file.
func LoadRenovateOwners(
	ctx context.Context, read func(ctx context.Context, repo, path string) ([]byte, error), repo string,
) (RenovateOwners, error) {
	var o RenovateOwners
	org, _, _ := strings.Cut(repo, "/")
	var parseErr error
	for _, p := range RenovateConfigPaths {
		raw, err := read(ctx, repo, p)
		if err != nil {
			continue
		}
		o.Reviewers, o.Assignees, parseErr = ParseRenovateOwners(raw, org)
		if parseErr != nil {
			parseErr = fmt.Errorf("parse %s: %w", p, parseErr)
		}
		break
	}
	for _, p := range CodeOwnersPaths {
		if raw, err := read(ctx, repo, p); err == nil {
			o.CodeOwners = ParseCodeOwnersDefault(raw)
			break
		}
	}
	return o, parseErr
}

// json5ToJSON rewrites the JSON5 a Renovate config uses — comments, trailing
// commas, single-quoted strings, unquoted keys — into plain JSON. Plain JSON
// passes through unchanged.
func json5ToJSON(raw []byte) []byte {
	in := stripJSONComments(raw)
	var out bytes.Buffer
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case c == '"' || c == '\'':
			i = copyJSONString(&out, in, i)
		case c == ',' && closesNext(in, i+1):
		case isIdentByte(c) && (c < '0' || c > '9'):
			i = copyIdent(&out, in, i)
		default:
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// closesNext reports whether the next non-whitespace byte closes an object or
// array, i.e. the comma before it is a trailing one.
func closesNext(in []byte, j int) bool {
	for j < len(in) && (in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r') {
		j++
	}
	return j < len(in) && (in[j] == '}' || in[j] == ']')
}

// copyJSONString writes the string literal opening at in[i] as a
// double-quoted JSON string and returns the index of its closing quote.
func copyJSONString(out *bytes.Buffer, in []byte, i int) int {
	quote := in[i]
	out.WriteByte('"')
	for i++; i < len(in) && in[i] != quote; i++ {
		switch {
		case in[i] == '\\' && i+1 < len(in):
			if in[i+1] == '\'' {
				out.WriteByte('\'')
			} else {
				out.Write(in[i : i+2])
			}
			i++
		case in[i] == '"':
			out.WriteString(`\"`)
		default:
			out.WriteByte(in[i])
		}
	}
	out.WriteByte('"')
	return i
}

// copyIdent writes the bare word at in[i], quoted when it is an object key,
// and returns the index of its last byte.
func copyIdent(out *bytes.Buffer, in []byte, i int) int {
	j := i
	for j < len(in) && isIdentByte(in[j]) {
		j++
	}
	k := j
	for k < len(in) && (in[k] == ' ' || in[k] == '\t') {
		k++
	}
	if k < len(in) && in[k] == ':' {
		out.WriteByte('"')
		out.Write(in[i:j])
		out.WriteByte('"')
	} else {
		out.Write(in[i:j])
	}
	return j - 1
}

// stripJSONComments drops // and /* */ comments outside string literals.
func stripJSONComments(in []byte) []byte {
	var out bytes.Buffer
	var quote byte
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case quote != 0:
			out.WriteByte(c)
			if c == '\\' && i+1 < len(in) {
				i++
				out.WriteByte(in[i])
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
			out.WriteByte(c)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			end := bytes.Index(in[i+2:], []byte("*/"))
			if end < 0 {
				return out.Bytes()
			}
			i += end + 3
		default:
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}
