package moduleapi

import "context"

// NavigationBadge is one top-bar destination's badge in GET /api/navigation. Available is
// false when its reader failed or missed the deadline: the tab then shows no count, never 0.
type NavigationBadge struct {
	Count     *int `json:"count,omitempty"`
	Highlight bool `json:"highlight,omitempty"`
	Available bool `json:"available"`
}

// NavigationSource reads one badge for a viewer. TabID is the response key, usually the
// frontend nav tab's id; Read runs beside the others under a short deadline and must use
// counts, never the tab's full list.
type NavigationSource struct {
	TabID string
	Read  func(ctx context.Context, v Viewer) (NavigationBadge, error)
}

// NavigationPoint is where a module adds a badge to the top bar.
type NavigationPoint interface {
	// Register adds src during Provision; a TabID another source has fails the module.
	Register(src NavigationSource)
}

// CountBadge is a badge showing n.
func CountBadge(n int) NavigationBadge { return NavigationBadge{Count: &n} }
