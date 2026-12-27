package moduletest

import (
	"context"
	"fmt"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Navigation implements moduleapi.Host: it records each badge source and panics on one the
// gateway would refuse.
func (h *Host) Navigation() moduleapi.NavigationPoint { return testNavigation{h} }

type testNavigation struct{ h *Host }

func (p testNavigation) Register(src moduleapi.NavigationSource) {
	if strings.TrimSpace(src.TabID) == "" || src.Read == nil {
		panic(fmt.Sprintf("moduletest: navigation source %q needs a TabID and a Read", src.TabID))
	}
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	for _, o := range p.h.nav {
		if o.TabID == src.TabID {
			panic(fmt.Sprintf("moduletest: navigation tab %q registered twice", src.TabID))
		}
	}
	p.h.nav = append(p.h.nav, src)
}

// NavigationBadge reads tab's badge for v, failing the test when it errors or when the
// module registered no such tab.
func (h *Host) NavigationBadge(ctx context.Context, tab string, v moduleapi.Viewer) moduleapi.NavigationBadge {
	h.t.Helper()
	h.mu.Lock()
	nav := append([]moduleapi.NavigationSource(nil), h.nav...)
	h.mu.Unlock()
	for _, s := range nav {
		if s.TabID != tab {
			continue
		}
		b, err := s.Read(moduleapi.WithViewer(ctx, v), v)
		if err != nil {
			h.t.Fatalf("navigation tab %s: %v", tab, err)
		}
		return b
	}
	h.t.Fatalf("no navigation tab %q", tab)
	return moduleapi.NavigationBadge{}
}
