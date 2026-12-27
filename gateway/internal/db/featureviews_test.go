package db

import (
	"context"
	"slices"
	"testing"
)

// featureViewColumns is the contract core's views keep for module SQL: a later column may
// be appended, none renamed or retyped; a drop recreates the views built on it.
var featureViewColumns = map[string][]string{
	"work_v": {"vessel text", "work_state text", "owner_email text", "owner_name text"},
}

// Module SQL reads features through these views, so their columns only grow, and a module
// can only read through them. Needs POSEIDON_TEST_DATABASE_URL.
func TestFeatureViewsKeepTheirContract(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	for view, want := range featureViewColumns {
		rows, err := d.Pool.Query(ctx, `SELECT column_name || ' ' || data_type FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 ORDER BY ordinal_position`, view)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				t.Fatal(err)
			}
			got = append(got, col)
		}
		if rows.Close(); rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
			t.Errorf("public.%s columns = %q, want them to start with %q", view, got, want)
		}
		var insertable, updatable string
		if err := d.Pool.QueryRow(ctx, `SELECT is_insertable_into, is_updatable FROM information_schema.views
			WHERE table_schema = 'public' AND table_name = $1`, view).Scan(&insertable, &updatable); err != nil {
			t.Fatalf("public.%s: %v", view, err)
		}
		if insertable != "NO" || updatable != "NO" {
			t.Errorf("public.%s is insertable %s, updatable %s; a module writes features through Features()", view, insertable, updatable)
		}
	}
}
