package packs

import (
	"testing"
)

// One list for every pinned pack: a heading per pack in layer order, unlisted skills left out.
func TestRenderSkillListByPackAndHides(t *testing.T) {
	fm := func(desc string, listed ...string) *Frontmatter {
		f := &Frontmatter{Description: desc}
		if len(listed) > 0 {
			f.Listed = listed[0]
		}
		return f
	}
	got := RenderSkillList([]Installed{
		{Name: "cloud-costs", Pack: "user/riley", Frontmatter: fm("Cloud spend.")},
		{Name: "query-warehouse", Pack: "org/example", Frontmatter: fm("Query prod.")},
		{Name: "share-files", Pack: "platform", Frontmatter: fm("Upload a file.")},
		{Name: "triage-renovate-pr", Pack: "org/example", Frontmatter: fm("Triage.", "false")},
		{Name: "metrics", Pack: "org/example", Frontmatter: fm("Metrics.")},
	})
	want := skillListHeader + `
## platform

- **` + "`skills/share-files/`" + `** — Upload a file.

## org/example

- **` + "`skills/metrics/`" + `** — Metrics.
- **` + "`skills/query-warehouse/`" + `** — Query prod.

## user/riley

- **` + "`skills/cloud-costs/`" + `** — Cloud spend.
`
	if got != want {
		t.Errorf("list =\n%s\nwant\n%s", got, want)
	}
	if RenderSkillList([]Installed{{Name: "x", Frontmatter: fm("X.", "false")}}) != "" {
		t.Error("no listed skill renders a list")
	}
}

func TestStripCatalogDropsTheGeneratedBlock(t *testing.T) {
	doc := "# Growth\n\n" + CatalogBegin + "\n- **`skills/old/`** — Gone.\n" + CatalogEnd + "\n\ntail\n"
	if got := StripCatalog(doc); got != "# Growth\n\n\ntail\n" {
		t.Errorf("StripCatalog = %q", got)
	}
}
