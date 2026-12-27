package ghclient

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's object id, not a security hash
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"

	"golang.org/x/sync/errgroup"
)

// FileCommit is one commit CommitFiles writes: Files are written at their paths, Deletes removed.
type FileCommit struct {
	// Base is the branch the commit builds on; Branch is created from it, or moved when it exists.
	Base, Branch string
	Message      string
	Files        map[string][]byte
	Deletes      []string
}

// blobUploads caps the blob POSTs in flight: GitHub throttles concurrent content creation.
const blobUploads = 4

// BlobSHA is the id git gives a blob holding data.
func BlobSHA(data []byte) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(data))
	_, _ = h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// CommitFiles writes one commit with c.Files on top of c.Base and points c.Branch at it, through the
// git data API, so nothing is cloned; a file the base already holds byte for byte is not uploaded.
// It returns the new commit's SHA.
func (c *Client) CommitFiles(ctx context.Context, repo string, fc FileCommit) (string, error) {
	if repo == "" || fc.Base == "" || fc.Branch == "" || fc.Message == "" {
		return "", fmt.Errorf("ghclient: repo, base, branch and message are required")
	}
	parent, err := c.CommitSHA(ctx, repo, fc.Base)
	if err != nil {
		return "", err
	}
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	repoURL := func(path string) string { return fmt.Sprintf("%s/repos/%s%s", c.baseURL, repo, path) }
	if err := c.getJSON(ctx, repoURL("/git/commits/"+parent), &commit); err != nil {
		return "", err
	}
	type entry struct {
		Path string  `json:"path"`
		Mode string  `json:"mode"`
		Type string  `json:"type"`
		SHA  *string `json:"sha"`
	}
	held := map[string]string{}
	if base, err := c.Tree(ctx, repo, commit.Tree.SHA); err == nil {
		for _, e := range base {
			held[e.Path] = e.SHA
		}
	} else if !errors.Is(err, ErrTreeTruncated) {
		return "", err
	}
	tree := make([]entry, 0, len(fc.Files)+len(fc.Deletes))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(blobUploads)
	for path, data := range fc.Files {
		if held[path] == BlobSHA(data) {
			continue
		}
		g.Go(func() error {
			var blob struct {
				SHA string `json:"sha"`
			}
			body := map[string]string{"content": base64.StdEncoding.EncodeToString(data), "encoding": "base64"}
			if err := c.sendJSON(gctx, http.MethodPost, repoURL("/git/blobs"), body, &blob); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			tree = append(tree, entry{Path: path, Mode: "100644", Type: "blob", SHA: &blob.SHA})
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return "", err
	}
	for _, path := range fc.Deletes {
		tree = append(tree, entry{Path: path, Mode: "100644", Type: "blob"})
	}
	var newTree struct {
		SHA string `json:"sha"`
	}
	treeBody := map[string]any{"base_tree": commit.Tree.SHA, "tree": tree}
	if err := c.sendJSON(ctx, http.MethodPost, repoURL("/git/trees"), treeBody, &newTree); err != nil {
		return "", err
	}
	var made struct {
		SHA string `json:"sha"`
	}
	body := map[string]any{"message": fc.Message, "tree": newTree.SHA, "parents": []string{parent}}
	if err := c.sendJSON(ctx, http.MethodPost, repoURL("/git/commits"), body, &made); err != nil {
		return "", err
	}
	ref := map[string]any{"sha": made.SHA, "force": true}
	refURL := repoURL("/git/refs/heads/" + url.PathEscape(fc.Branch))
	if err := c.sendJSON(ctx, http.MethodPatch, refURL, ref, nil); err == nil {
		return made.SHA, nil
	}
	create := map[string]string{"ref": "refs/heads/" + fc.Branch, "sha": made.SHA}
	if err := c.sendJSON(ctx, http.MethodPost, repoURL("/git/refs"), create, nil); err != nil {
		return "", err
	}
	return made.SHA, nil
}
