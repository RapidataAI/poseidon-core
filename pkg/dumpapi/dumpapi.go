// Package dumpapi is what the dump module offers the modules that use it: a file a vessel staged
// with publish=true, read by the gateway or, an image only, handed to a third party on a link that
// lives only minutes. A module lists "dump" in Manifest.Uses and checks Use's ok.
package dumpapi

import (
	"context"
	"io"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ServiceName is what the dump module offers its Publisher under.
const ServiceName = ModuleID + ".publish"

// ModuleID is the dump module's id, for Manifest.Requires and Uses.
const ModuleID = "dump"

// MaxLinkTTL bounds how far ahead a public link may expire.
const MaxLinkTTL = 10 * time.Minute

// Staged is the staged image one publishRef names.
type Staged struct {
	// Ref is the publishRef, verbatim.
	Ref string
	// Key is the object key, "_staged/<owner handle>/<path>".
	Key string
	// Owner is the handle of the person whose vessel staged it.
	Owner      string
	Generation int64
}

// File is a staged object's content headers and its owner-only serving path below the gateway.
type File struct {
	Staged
	Path        string
	Size        int64
	ContentType string
}

// Publisher turns publishRefs into public links.
type Publisher interface {
	// Candidate reports whether s could be meant as a publishRef; Parse decides whether it is one.
	Candidate(s string) bool
	// Parse reads a publishRef, accepting only the one form the upload returned.
	Parse(s string) (Staged, error)
	// Link is a public URL serving st's generation until exp, at most MaxLinkTTL away.
	Link(st Staged, exp time.Time) (string, error)
	// Discard deletes st's object while it is still that generation; one already gone is no error.
	Discard(ctx context.Context, st Staged) error
	// Host is the public host a link serves on.
	Host() string
	// Open reads st's generation; the caller closes it.
	Open(ctx context.Context, st Staged) (io.ReadCloser, File, error)
	// Stage stores r under ownerID's staged prefix at path, refusing more than limit bytes.
	Stage(ctx context.Context, ownerID, path, contentType string, r io.Reader, limit int64) (File, error)
	// StagedBy reports whether userID's vessel staged st; false when their handle cannot be read.
	StagedBy(ctx context.Context, st Staged, userID string) bool
}

// MaxStagedFile bounds a staged file that is not an image.
const MaxStagedFile = 1 << 30

// Offer publishes the dump module's Publisher, from its Provision.
func Offer(services moduleapi.ServicePoint, p Publisher) { service.Offer(services, p) }

var service = moduleapi.ServiceKey[Publisher]{Name: ServiceName}

// Use is the dump module's Publisher from services; ok is false while the dump or publishing is off.
func Use(services moduleapi.ServicePoint) (Publisher, bool) { return service.Use(services) }
