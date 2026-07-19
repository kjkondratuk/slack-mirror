package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestVec1ExtensionLoaded(t *testing.T) {
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "vec.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	// Create a throwaway vec1 table; only succeeds if extension is registered.
	if _, err := st.db.ExecContext(ctx, `
		CREATE VIRTUAL TABLE t USING vec1;
		INSERT INTO t(cmd, vector) VALUES('rebuild', '{index:"flat"}');
	`); err != nil {
		t.Fatalf("CREATE/rebuild vec1 failed (extension not loaded?): %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO t (rowid, vector) VALUES (1, vec1_from_json('[1,2,3,4]'))`,
	); err != nil {
		t.Fatalf("insert vec row: %v", err)
	}
	var rowid int
	var distance float64
	err = st.db.QueryRowContext(ctx,
		`SELECT rowid, vec1_l2_distance(vec1_from_json('[1,2,3,4]'), vector) AS d
		 FROM t
		 ORDER BY d
		 LIMIT 1`,
	).Scan(&rowid, &distance)
	if err != nil {
		t.Fatalf("KNN query: %v", err)
	}
	if rowid != 1 {
		t.Fatalf("expected rowid 1, got %d", rowid)
	}
}
