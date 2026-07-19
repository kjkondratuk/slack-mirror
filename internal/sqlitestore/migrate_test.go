package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrationsCreateBotTables(t *testing.T) {
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	// All three tables must exist after migrations run.
	for _, tbl := range []string{"message_embeddings", "message_embedding_meta", "pending_shares"} {
		var name string
		err = st.db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE name=?`, tbl).Scan(&name)
		if err != nil {
			t.Fatalf("%s not created: %v", tbl, err)
		}
	}
}
