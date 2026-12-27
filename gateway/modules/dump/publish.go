package dump

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

// stagedPrefix holds images staged for a public link; an owner key starts with a handle, never "_".
const stagedPrefix = "_staged/"

// SharePath is the one path the public link answers on, on the external host only.
const SharePath = "/dump/_share"

const (
	maxStagedBytes  = 50 << 20
	maxStagedPixels = 25_000_000
	// maxStagedKey keeps a link under the 2 KB Slides and Docs accept for an image URL.
	maxStagedKey = 900
	maxLinkURL   = 2048
	tokenAAD     = "dump public link"
)

// maxToken is the longest token Link can mint: nonce, tag, generation, expiry and the longest key.
var maxToken = base64.RawURLEncoding.EncodedLen(12 + 16 + 16 + maxStagedKey)

var errNotStaged = errors.New("dump: not a publishRef")

// stagedKey is where owner's image at userPath is staged; "" for a path Parse could not round-trip.
func stagedKey(owner, userPath string) string {
	return stagedKeyFor(owner, userPath, false)
}

// stagedKeyFor builds a staged key for prefix (owner, or owner/shared/vessel when shared).
func stagedKeyFor(prefix, userPath string, shared bool) string {
	if strings.ContainsAny(userPath, "?#%") {
		return ""
	}
	k := buildObjectKey(prefix, userPath, shared)
	if k == "" || !validStagedKey(stagedPrefix+k) {
		return ""
	}
	return stagedPrefix + k
}

func validStagedKey(key string) bool {
	rest, ok := strings.CutPrefix(key, stagedPrefix)
	owner, rel, _ := strings.Cut(rest, "/")
	return ok && len(key) <= maxStagedKey && owner != "" && !reservedOwner(owner) &&
		owner == OwnerPrefix(owner) &&
		rel != "" && cleanRelPath(rel) == rel &&
		!strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '?' || r == '#' || r == '%' })
}

// stagedOwner is the owner segment of a staged key; "" for any other key.
func stagedOwner(key string) string {
	rest, ok := strings.CutPrefix(key, stagedPrefix)
	if !ok {
		return ""
	}
	owner, _, _ := strings.Cut(rest, "/")
	return owner
}

// imageType names PNG, JPEG or GIF by their magic bytes; "" for anything else.
func imageType(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return "image/gif"
	}
	return ""
}

// Publisher is the dump's dumpapi.Publisher and the handler of its public path.
type Publisher struct {
	Store Store
	// RefBase is the internal serving URL a publishRef starts with, without a trailing slash.
	RefBase *url.URL
	// LinkURL is the public path's absolute URL, e.g. https://poseidon.example.com/dump/_share.
	LinkURL *url.URL
	// Handle resolves a person to the handle their staged keys start with.
	Handle HandleFunc
	aead   cipher.AEAD
	now    func() time.Time
}

// StagedBy implements dumpapi.Publisher.
func (p *Publisher) StagedBy(ctx context.Context, st dumpapi.Staged, userID string) bool {
	if p.Handle == nil {
		return false
	}
	h, err := p.Handle(ctx, userID)
	return err == nil && h != "" && st.Owner == h
}

var _ dumpapi.Publisher = (*Publisher)(nil)

// NewPublisher seals links under key, 32 bytes.
func NewPublisher(store Store, refBase, linkURL *url.URL, key []byte) (*Publisher, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Publisher{Store: store, RefBase: refBase, LinkURL: linkURL, aead: aead, now: time.Now}, nil
}

// parseLinkURL accepts only an https URL on another host than the gateway's, with exactly SharePath.
func parseLinkURL(raw, gatewayURL string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Port() != "" || u.User != nil ||
		u.Path != SharePath || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("%q is not https://<host>%s", raw, SharePath)
	}
	if strings.EqualFold(u.Hostname(), hostutil.Hostname(gatewayURL)) {
		return nil, fmt.Errorf("%q is on the gateway's own host; the external ingress must route it", raw)
	}
	return u, nil
}

// Ref is the publishRef of key's generation gen.
func (p *Publisher) Ref(key string, gen int64) string {
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return p.RefBase.String() + "/" + strings.Join(segs, "/") + "?publish=1&g=" + strconv.FormatInt(gen, 10)
}

// Candidate implements dumpapi.Publisher.
func (p *Publisher) Candidate(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "_staged") || strings.Contains(l, "%5fstaged")
}

// Parse implements dumpapi.Publisher.
func (p *Publisher) Parse(s string) (dumpapi.Staged, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != p.RefBase.Scheme || u.Host != p.RefBase.Host {
		return dumpapi.Staged{}, errNotStaged
	}
	key, ok := strings.CutPrefix(u.Path, p.RefBase.Path+"/")
	q, qerr := url.ParseQuery(u.RawQuery)
	gen, gerr := strconv.ParseInt(q.Get("g"), 10, 64)
	if !ok || qerr != nil || gerr != nil || gen <= 0 || len(q) != 2 || q.Get("publish") != "1" ||
		!validStagedKey(key) || p.Ref(key, gen) != s {
		return dumpapi.Staged{}, errNotStaged
	}
	return dumpapi.Staged{Ref: s, Key: key, Owner: stagedOwner(key), Generation: gen}, nil
}

// Link implements dumpapi.Publisher.
func (p *Publisher) Link(st dumpapi.Staged, exp time.Time) (string, error) {
	now := p.now()
	switch {
	case !validStagedKey(st.Key) || st.Generation <= 0 || stagedOwner(st.Key) != st.Owner:
		return "", errNotStaged
	case !exp.After(now) || exp.After(now.Add(dumpapi.MaxLinkTTL)):
		return "", fmt.Errorf("dump: a link expires within %s, not at %s", dumpapi.MaxLinkTTL, exp.UTC().Format(time.RFC3339))
	}
	plain := make([]byte, 16, 16+len(st.Key))
	binary.BigEndian.PutUint64(plain, uint64(st.Generation))
	binary.BigEndian.PutUint64(plain[8:], uint64(exp.Unix()))
	plain = append(plain, st.Key...)
	nonce := make([]byte, p.aead.NonceSize(), p.aead.NonceSize()+len(plain)+p.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	t := base64.RawURLEncoding.EncodeToString(p.aead.Seal(nonce, nonce, plain, []byte(tokenAAD)))
	link := p.LinkURL.String() + "?t=" + t
	if len(t) > maxToken || len(link) > maxLinkURL {
		return "", errors.New("dump: the link would be too long for Slides or Docs")
	}
	return link, nil
}

// ChatLink links ownerID's own publishRef for a chat channel, live as long as a link may be. The
// staged image stays: the channel may fetch it after the post returns.
func (p *Publisher) ChatLink(ctx context.Context, ownerID, ref string) (string, bool) {
	if !p.Candidate(ref) {
		return "", false
	}
	st, err := p.Parse(ref)
	if err != nil || !p.StagedBy(ctx, st, ownerID) {
		slog.WarnContext(ctx, "dump chat image refused", "owner", ownerID, "parsed", err == nil, "stagedBy", st.Owner)
		return "", false
	}
	link, err := p.Link(st, p.now().Add(dumpapi.MaxLinkTTL))
	if err != nil {
		slog.WarnContext(ctx, "dump chat image link failed", "key", st.Key, "err", err)
		return "", false
	}
	slog.InfoContext(ctx, "dump chat image linked", "key", st.Key, "generation", st.Generation)
	return link, true
}

// open reads a token Link minted; ok is false for anything else, expired included.
func (p *Publisher) open(t string) (key string, gen int64, ok bool) {
	if t == "" || len(t) > maxToken {
		return "", 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(t)
	ns := p.aead.NonceSize()
	if err != nil || len(raw) < ns {
		return "", 0, false
	}
	plain, err := p.aead.Open(nil, raw[:ns], raw[ns:], []byte(tokenAAD))
	if err != nil || len(plain) <= 16 {
		return "", 0, false
	}
	gen = int64(binary.BigEndian.Uint64(plain))
	exp := time.Unix(int64(binary.BigEndian.Uint64(plain[8:])), 0)
	key = string(plain[16:])
	if !p.now().Before(exp) || gen <= 0 || !validStagedKey(key) {
		return "", 0, false
	}
	return key, gen, true
}

// Discard implements dumpapi.Publisher.
func (p *Publisher) Discard(ctx context.Context, st dumpapi.Staged) error {
	if !validStagedKey(st.Key) {
		return errNotStaged
	}
	if err := p.Store.DeleteGeneration(ctx, st.Key, st.Generation); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	slog.InfoContext(ctx, "dump staged image discarded", "key", st.Key, "generation", st.Generation)
	return nil
}

// Host implements dumpapi.Publisher.
func (p *Publisher) Host() string { return p.LinkURL.Hostname() }

// Open implements dumpapi.Publisher.
func (p *Publisher) Open(ctx context.Context, st dumpapi.Staged) (io.ReadCloser, dumpapi.File, error) {
	if !validStagedKey(st.Key) || stagedOwner(st.Key) != st.Owner {
		return nil, dumpapi.File{}, errNotStaged
	}
	rc, blob, err := p.Store.OpenGeneration(ctx, st.Key, st.Generation)
	if err != nil {
		return nil, dumpapi.File{}, err
	}
	return rc, p.file(st, blob), nil
}

// Stage implements dumpapi.Publisher.
func (p *Publisher) Stage(ctx context.Context, ownerID, path, contentType string, r io.Reader, limit int64,
) (dumpapi.File, error) {
	if p.Handle == nil {
		return dumpapi.File{}, errNoHandle
	}
	owner, err := p.Handle(ctx, ownerID)
	if err != nil {
		return dumpapi.File{}, err
	}
	key := stagedKey(owner, path)
	if key == "" {
		return dumpapi.File{}, fmt.Errorf("dump: %q cannot be staged", path)
	}
	if contentType == "" {
		contentType = contentTypeForPath(key)
	}
	blob, err := putCapped(ctx, p.Store, key, contentType, r, limit)
	if err != nil {
		return dumpapi.File{}, err
	}
	st := dumpapi.Staged{Ref: p.Ref(key, blob.Generation), Key: key, Owner: stagedOwner(key), Generation: blob.Generation}
	slog.InfoContext(ctx, "dump staged", "key", key, "bytes", blob.Size, "generation", blob.Generation)
	return p.file(st, blob), nil
}

func (p *Publisher) file(st dumpapi.Staged, blob Blob) dumpapi.File {
	segs := strings.Split(st.Key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return dumpapi.File{Staged: st, Path: "/dump/" + strings.Join(segs, "/"), Size: blob.Size,
		ContentType: blob.ContentType}
}

// ServeHTTP answers SharePath: the staged image a live token names, to anyone, or one 404.
func (p *Publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	q := r.URL.Query()
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || len(q) != 1 || len(q["t"]) != 1 {
		shareNotFound(w)
		return
	}
	key, gen, ok := p.open(q.Get("t"))
	if !ok {
		shareNotFound(w)
		return
	}
	rc, blob, err := p.Store.OpenGeneration(r.Context(), key, gen)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			slog.ErrorContext(r.Context(), "dump link: open failed", "key", key, "generation", gen, "err", err)
		}
		shareNotFound(w)
		return
	}
	defer rc.Close()
	br := bufio.NewReader(rc)
	head, _ := br.Peek(8)
	ct := imageType(head)
	if ct == "" {
		shareNotFound(w)
		return
	}
	slog.InfoContext(r.Context(), "dump link served", "key", key, "generation", gen, "ip", accessaudit.SrcIP(r),
		"ua", r.UserAgent(), "method", r.Method)
	h.Set("Content-Type", ct)
	if blob.Size > 0 {
		h.Set("Content-Length", strconv.FormatInt(blob.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, br); err != nil {
		slog.WarnContext(r.Context(), "dump link: copy interrupted", "key", key, "err", err)
	}
}

func shareNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, "not found\n")
}

// refBase is the URL a publishRef starts with: the dump host, else the gateway's /dump/ mount.
func refBase(publicURL, gatewayURL string) (*url.URL, error) {
	base := strings.TrimRight(publicURL, "/")
	if base == "" {
		if gatewayURL == "" {
			return nil, errors.New("publishing needs GATEWAY_PUBLIC_URL or POSEIDON_DUMP_PUBLIC_URL")
		}
		base = strings.TrimRight(gatewayURL, "/") + "/dump"
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%q is not a base URL", base)
	}
	return u, nil
}
