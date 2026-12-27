package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const (
	coreModule     = "core"
	viewSummary    = "summary"
	summaryWorkers = 4
)

// MarshalJSON writes the struct's fields, then the overlay keys in extra.
func (r sessionResponse) MarshalJSON() ([]byte, error) {
	e := newJSONObjectEncoder()
	if err := e.writeObject((*sessionFields)(&r), r.extra); err != nil {
		return nil, err
	}
	return e.buf.Bytes(), nil
}

// sessionFields is sessionResponse without its MarshalJSON.
type sessionFields sessionResponse

// jsonObjectEncoder writes JSON objects with spliced overlay keys into one buffer.
type jsonObjectEncoder struct {
	buf  bytes.Buffer
	enc  *json.Encoder
	keys []string
}

func newJSONObjectEncoder() *jsonObjectEncoder {
	e := &jsonObjectEncoder{}
	e.enc = json.NewEncoder(&e.buf)
	return e
}

// writeObject writes v (a struct without a custom MarshalJSON, or a map), then extra's sorted keys.
func (e *jsonObjectEncoder) writeObject(v any, extra map[string]json.RawMessage) error {
	if err := e.enc.Encode(v); err != nil {
		return err
	}
	e.buf.Truncate(e.buf.Len() - 1) // Encode's newline
	if len(extra) == 0 {
		return nil
	}
	e.buf.Truncate(e.buf.Len() - 1) // the closing brace
	empty := e.buf.Bytes()[e.buf.Len()-1] == '{'
	e.keys = e.keys[:0]
	for k := range extra {
		e.keys = append(e.keys, k)
	}
	slices.Sort(e.keys)
	for _, k := range e.keys {
		if !empty {
			e.buf.WriteByte(',')
		}
		empty = false
		e.buf.Write(strconv.AppendQuote(e.buf.AvailableBuffer(), k))
		e.buf.WriteByte(':')
		e.buf.Write(extra[k])
	}
	e.buf.WriteByte('}')
	return nil
}

// writeObjectList writes {"items":[...]} splicing each item's overlay keys in one buffer.
func writeObjectList[T any](w http.ResponseWriter, items []T, errMsg string, write func(*jsonObjectEncoder, *T) error) {
	e := newJSONObjectEncoder()
	e.buf.WriteString(`{"items":[`)
	for i := range items {
		if i > 0 {
			e.buf.WriteByte(',')
		}
		if err := write(e, &items[i]); err != nil {
			http.Error(w, errMsg, http.StatusInternalServerError)
			return
		}
	}
	e.buf.WriteString("]}\n")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(e.buf.Bytes())
}

// writeSessionList writes l card by card.
func writeSessionList(w http.ResponseWriter, l sessionListResponse) {
	writeObjectList(w, l.Items, "failed to encode sessions", func(e *jsonObjectEncoder, r *sessionResponse) error {
		return e.writeObject((*sessionFields)(r), r.extra)
	})
}

// setExtra sets one overlay key on resp; a nil value removes it.
func (r *sessionResponse) setExtra(key string, value any) error {
	if value == nil {
		delete(r.extra, key)
		return nil
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if r.extra == nil {
		r.extra = map[string]json.RawMessage{}
	}
	r.extra[key] = b
	return nil
}

// coreSessionKeys are the wire keys sessionResponse's own fields own; no overlay may use one.
func coreSessionKeys() []string { return jsonKeys(reflect.TypeFor[sessionResponse]()) }

// row is one card being rendered: from a live vessel (live set) or a work record.
type row struct {
	resp    sessionResponse
	created time.Time
	live    *poseidonv1alpha1.Vessel
	itemID  string
}

func liveRow(v *poseidonv1alpha1.Vessel, ready bool) *row {
	return &row{resp: vesselToResponse(v, ready), created: v.ReadCreationTime(), live: v}
}

// recordRow renders a card with no live vessel: the core half of a board card.
func recordRow(rec *moduleapi.RecordCard, withItemID bool) *row {
	resp := sessionResponse{
		Name:       rec.VesselName,
		Summary:    rec.Title,
		Prompt:     rec.Brief,
		WorkState:  workStateForStatus(rec.Status),
		OwnerID:    rec.Owner.ID,
		OwnerName:  rec.Owner.Name,
		OwnerEmail: rec.Owner.Email,
		ParentRef:  rec.ParentID,
		CreatedAt:  rec.CreatedAt.Format(time.RFC3339),
	}
	if rec.VesselName == "" || withItemID {
		resp.ItemID = rec.ItemID
	}
	if rec.VesselName == "" && rec.Status == "todo" {
		resp.Draft = true
	}
	for _, k := range slices.Sorted(maps.Keys(rec.Extra)) {
		if err := resp.setExtra(k, rec.Extra[k]); err != nil {
			slog.Warn("sessions: dropping a record's unencodable key", "key", k, "err", err)
		}
	}
	return &row{resp: resp, created: rec.CreatedAt, itemID: rec.ItemID}
}

type renderOpts struct {
	moduleapi.CardOptions
	crOnly  bool
	card    bool
	summary bool
	feed    string
	work    map[string]productitems.WorkRecord // pre-loaded; nil fetches from DB
}

// phase times one phase of feed's read; no feed, no timing.
func (d *deps) phase(ctx context.Context, feed, phase string) (context.Context, func()) {
	if feed == "" {
		return ctx, func() {}
	}
	return d.ext.Metrics().FeedPhase(ctx, feed, phase)
}

// viewerFrom is the signed-in dashboard caller as modules see them.
func viewerFrom(ctx context.Context) moduleapi.Viewer {
	v := moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard}
	if u := auth.UserFromContext(ctx); u != nil {
		v.UserID, v.Email, v.Name = u.ID, u.Email, u.Name
	}
	return v
}

// DashboardViewer is a dashboard request's signed-in caller; ok is false without one.
func DashboardViewer(r *http.Request) (moduleapi.Viewer, bool) {
	return viewerFrom(r.Context()), auth.UserFromContext(r.Context()) != nil
}

func vesselNames(rows []*row) []string {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.resp.Name != "" {
			names = append(names, r.resp.Name)
		}
	}
	return names
}

func applyWorkRecords(rows []*row, work map[string]productitems.WorkRecord) {
	for _, r := range rows {
		if w, ok := work[r.resp.Name]; ok && r.resp.Name != "" {
			applyWorkRecord(&r.resp, w)
			if r.itemID == "" {
				r.itemID = w.CardID
			}
		}
	}
}

func buildOverlayRows(rows []*row, owned []string, card, work, crOnly bool) []moduleapi.OverlayRow {
	in := make([]moduleapi.OverlayRow, len(rows))
	for i, r := range rows {
		in[i].Live, in[i].Card, in[i].Work = r.live != nil, card, work
		if !crOnly {
			in[i].Vessel, in[i].ItemID = r.resp.Name, r.itemID
		}
		if r.live != nil && len(owned) > 0 {
			in[i].Annotations = map[string]string{}
			for _, k := range owned {
				if val, ok := r.live.Annotations[k]; ok {
					in[i].Annotations[k] = val
				}
			}
		}
	}
	return in
}

// render loads requested data in parallel, applies it sequentially to rows, and runs overlays.
func (d *deps) render(ctx context.Context, v moduleapi.Viewer, rows []*row, o renderOpts) {
	d.loadRowData(ctx, v, rows, o)
	if o.summary {
		for _, r := range rows {
			compactSummary(&r.resp)
		}
		octx, done := d.phase(ctx, o.feed, "overlays")
		d.applySummaryOverlays(octx, v, rows)
		done()
		return
	}
	octx, done := d.phase(ctx, o.feed, "overlays")
	d.applyOverlays(octx, v, rows, o)
	done()
}

// loadRowData fetches work records, card texts of the modules v may open, lineage, and chat membership
// concurrently into local maps, then merges them sequentially so goroutines never mutate rows.
func (d *deps) loadRowData(ctx context.Context, v moduleapi.Viewer, rows []*row, o renderOpts) {
	names := vesselNames(rows)
	var (
		work    = o.work
		texts   []map[string]moduleapi.CardText
		lineage map[string]moduleapi.Lineage
		hasLin  bool
		chats   map[string]bool
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(summaryWorkers)
	if o.WorkRecord && len(names) > 0 {
		g.Go(func() error {
			ctx, done := d.phase(gctx, o.feed, "work")
			defer done()
			if work == nil {
				var err error
				if work, err = d.items.WorkRecordByVessels(ctx, names); err != nil {
					slog.WarnContext(ctx, "sessions: read work records failed", "error", err)
				}
			}
			for _, src := range d.items.WorkHooks().CardTexts() {
				if !d.opensModule(ctx, v.UserID, src.Module) {
					continue
				}
				start := time.Now()
				m, timedOut, err := runHookWithTimeout(ctx, sessionContributionTimeout, func(tctx context.Context) (map[string]moduleapi.CardText, error) {
					return src.Texts(tctx, slices.Clone(names))
				})
				if err != nil || timedOut {
					outcome := obs.HookError
					if timedOut {
						outcome = obs.HookTimeout
					}
					slog.WarnContext(ctx, "sessions: card texts failed", "module", src.Module, "err", err, "timedOut", timedOut)
					d.ext.Metrics().RecordModuleHook(ctx, src.Module, "card_texts", outcome, time.Since(start))
					continue
				}
				d.ext.Metrics().RecordModuleHook(ctx, src.Module, "card_texts", obs.HookOK, time.Since(start))
				texts = append(texts, m)
			}
			return nil
		})
	}
	g.Go(func() error {
		ctx, done := d.phase(gctx, o.feed, "lineage")
		defer done()
		lineage, hasLin = d.items.Lineages(ctx, names)
		return nil
	})
	if o.HasChat && len(names) > 0 {
		g.Go(func() error {
			ctx, done := d.phase(gctx, o.feed, "chats")
			defer done()
			var err error
			if chats, err = d.chatStore.DashboardChatVessels(ctx, names); err != nil {
				slog.WarnContext(ctx, "sessions: read dashboard chat set failed", "error", err)
			}
			return nil
		})
	}
	_ = g.Wait()

	if o.WorkRecord && len(names) > 0 {
		applyWorkRecords(rows, work)
		for _, m := range texts {
			for _, r := range rows {
				if t, ok := m[r.resp.Name]; ok && r.resp.Name != "" {
					r.resp.Summary = cmp.Or(t.Title, r.resp.Summary)
					r.resp.Prompt = cmp.Or(t.Brief, r.resp.Prompt)
				}
			}
		}
	}
	if hasLin {
		for _, r := range rows {
			if r.live != nil {
				l := lineage[r.resp.Name]
				r.resp.ParentRef, r.resp.FeatureRef = l.Parent, l.Feature
			}
		}
	}
	if len(chats) > 0 {
		for _, r := range rows {
			if chats[r.resp.Name] {
				r.resp.HasChat = true
			}
		}
	}
}

// compactSummary drops detail-only fields and seeds NeedsYou before summary overlays run. A card names
// its owner by ownerId only: the dashboard holds everyone's name and email from /api/users.
func compactSummary(c *sessionResponse) {
	needsYou := len(c.PendingQuestions) > 0
	c.NeedsYou = &needsYou
	if !c.Draft {
		c.Prompt = ""
	}
	c.StartTime = nil
	c.OwnerName, c.OwnerEmail = "", ""
	c.Machine = ""
	c.LastOOMKill = nil
	c.FailureReason = ""
	c.Packs, c.Logins, c.CredentialStale = nil, nil, false
	c.PendingQuestions = nil
	c.ExposedURLs = nil
	c.IdleTimeoutMinutes = 0
	c.RetainUntil = nil
	c.StorageSizeGi = 0
	c.Caps = nil
	if len(c.Chats) > 0 {
		trimmed := make(map[string]chatStateResponse, len(c.Chats))
		for k, a := range c.Chats {
			a.WaitingReason, a.Undelivered, a.Model, a.Effort = "", "", nil, nil
			trimmed[k] = a
		}
		c.Chats = trimmed
	}
}

func recoverHook[T any](fn func() (T, error)) (out T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			out, err = zero, fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return fn()
}

func runHookWithTimeout[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) (T, bool, error) {
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		val T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := recoverHook(func() (T, error) { return fn(hctx) })
		ch <- result{val: v, err: err}
	}()
	select {
	case res := <-ch:
		timedOut := res.err != nil && hctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		return res.val, timedOut, res.err
	case <-hctx.Done():
		select {
		case res := <-ch:
			timedOut := res.err != nil && hctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
			return res.val, timedOut, res.err
		default:
		}
		var zero T
		return zero, hctx.Err() == context.DeadlineExceeded && ctx.Err() == nil, hctx.Err()
	}
}

func wantRows[T any](res []T, want int, err error) ([]T, error) {
	if err == nil && len(res) != want {
		return nil, fmt.Errorf("returned %d rows for %d", len(res), want)
	}
	return res, err
}

func (d *deps) applyOverlays(ctx context.Context, v moduleapi.Viewer, rows []*row, o renderOpts) {
	if len(rows) == 0 {
		return
	}
	overlays := d.ext.Overlays()
	outs := make([][]map[string]any, len(overlays))
	g := errgroup.Group{}
	g.SetLimit(summaryWorkers)
	for i, ov := range overlays {
		if ov.Overlay.Pending && !o.Pending || !d.opensModule(ctx, v.UserID, ov.Module) {
			continue
		}
		in := buildOverlayRows(rows, d.ext.Owned(ov.Module), o.card, o.WorkRecord, o.crOnly)
		g.Go(func() error {
			start := time.Now()
			out, timedOut, err := runHookWithTimeout(ctx, sessionContributionTimeout, func(octx context.Context) ([]map[string]any, error) {
				res, err := ov.Overlay.Read(moduleapi.WithViewer(octx, v), v, in)
				return wantRows(res, len(in), err)
			})
			if err != nil || timedOut {
				outcome := obs.HookError
				if timedOut {
					outcome = obs.HookTimeout
				}
				slog.WarnContext(ctx, "sessions: overlay failed; its keys keep their values", "module", ov.Module, "err", err, "timedOut", timedOut)
				d.ext.Metrics().RecordModuleHook(ctx, ov.Module, "overlay", outcome, time.Since(start))
				return nil
			}
			d.ext.Metrics().RecordModuleHook(ctx, ov.Module, "overlay", obs.HookOK, time.Since(start))
			outs[i] = out
			return nil
		})
	}
	_ = g.Wait()
	// Merged here, in registration order, so no read goroutine writes a row.
	for oi, ov := range overlays {
		for i, m := range outs[oi] {
			for k, val := range m {
				if !slices.Contains(ov.Overlay.Keys, k) {
					slog.WarnContext(ctx, "sessions: dropping an overlay key it did not declare", "module", ov.Module, "key", k)
					continue
				}
				if err := rows[i].resp.setExtra(k, val); err != nil {
					slog.WarnContext(ctx, "sessions: dropping an unencodable overlay value", "module", ov.Module, "key", k, "err", err)
				}
			}
		}
	}
}

func (d *deps) applySummaryOverlays(ctx context.Context, v moduleapi.Viewer, rows []*row) {
	if len(rows) == 0 {
		return
	}
	overlays := d.ext.Overlays()
	patches := make([][]moduleapi.SessionSummaryPatch, len(overlays))
	g := errgroup.Group{}
	g.SetLimit(summaryWorkers)
	for i, ov := range overlays {
		if ov.Overlay.ReadSummary == nil || !d.opensModule(ctx, v.UserID, ov.Module) {
			continue
		}
		in := buildOverlayRows(rows, d.ext.Owned(ov.Module), false, true, false)
		g.Go(func() error {
			start := time.Now()
			p, timedOut, err := runHookWithTimeout(ctx, sessionContributionTimeout, func(sctx context.Context) ([]moduleapi.SessionSummaryPatch, error) {
				res, err := ov.Overlay.ReadSummary(moduleapi.WithViewer(sctx, v), v, in)
				return wantRows(res, len(in), err)
			})
			outcome := obs.HookOK
			if err != nil || timedOut {
				slog.WarnContext(ctx, "sessions: summary overlay failed; its keys are absent", "module", ov.Module, "err", err, "timedOut", timedOut)
				if timedOut {
					outcome = obs.HookTimeout
				} else {
					outcome = obs.HookError
				}
			} else {
				patches[i] = p
			}
			d.ext.Metrics().RecordModuleHook(ctx, ov.Module, "summary", outcome, time.Since(start))
			return nil
		})
	}
	_ = g.Wait()
	for i, ov := range overlays {
		for j, p := range patches[i] {
			if p.NeedsYou {
				*rows[j].resp.NeedsYou = true
			}
			for k, val := range p.Fields {
				trimmed := bytes.TrimSpace(val)
				switch {
				case !slices.Contains(ov.Overlay.Keys, k):
					slog.WarnContext(ctx, "sessions: dropping a summary key the overlay did not declare", "module", ov.Module, "key", k)
				case bytes.Equal(trimmed, []byte("null")):
					delete(rows[j].resp.extra, k)
				case len(trimmed) == 0 || !json.Valid(trimmed):
					slog.WarnContext(ctx, "sessions: dropping invalid summary JSON", "module", ov.Module, "key", k)
				default:
					if rows[j].resp.extra == nil {
						rows[j].resp.extra = map[string]json.RawMessage{}
					}
					rows[j].resp.extra[k] = trimmed
				}
			}
		}
	}
	for _, r := range rows {
		for k := range r.resp.extra {
			if !summaryKey(overlays, k) {
				delete(r.resp.extra, k)
			}
		}
	}
}

func summaryKey(overlays []extpoints.NamedOverlay, k string) bool {
	for _, ov := range overlays {
		if ov.Overlay.ReadSummary != nil && slices.Contains(ov.Overlay.Keys, k) {
			return true
		}
	}
	return false
}

// applyWorkRecord overlays the vessel's work record (work-state, PRs) onto a card rendered
// from its CR.
func applyWorkRecord(resp *sessionResponse, w productitems.WorkRecord) {
	if w.WorkState != "" {
		resp.WorkState = workStateForStatus(w.WorkState)
	}
	resp.PRs = nil
	for _, pr := range w.PRs {
		resp.PRs = append(resp.PRs, prResponse{Repo: pr.Repo, Number: pr.Number, State: pr.State, Draft: pr.Draft, URL: pr.URL})
	}
}
