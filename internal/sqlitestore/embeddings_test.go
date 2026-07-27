package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func mkVec(n int, seed float32) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = seed + float32(i)*0.001
	}
	return v
}

func TestUpsertAndFetchEmbedding(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "e.db"))
	defer st.Close()
	ctx := context.Background()

	// Preconditions: message row must exist for FK-like joining.
	if err := st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", Text: "hello", Raw: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004",
		Vector: mkVec(768, 0.1),
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// A second upsert with a different vector should replace, not duplicate.
	if err := st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004",
		Vector: mkVec(768, 0.2),
	}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx,
		`SELECT count(*) FROM message_embedding_meta WHERE channel_id='C1' AND ts='1.0'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expected 1 meta row after re-upsert, got %d", n)
	}
	// vec1 table should have exactly one vector at that rowid.
	if err := st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embeddings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expected 1 vec1 row after re-upsert, got %d", n)
	}
}

func TestUnembeddedMessages(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "u.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	for i, ts := range []string{"1.0", "2.0", "3.0"} {
		_ = st.UpsertMessage(ctx, model.MessageRow{
			ChannelID: "C1", TS: ts, Text: "m" + ts, Raw: []byte(`{}`),
		})
		if i == 0 {
			_ = st.UpsertEmbedding(ctx, model.Embedding{
				ChannelID: "C1", TS: ts, Model: "text-embedding-004", Vector: mkVec(768, 0.1),
			})
		}
	}
	rows, err := st.UnembeddedMessages(ctx, "text-embedding-004", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Expect the two un-embedded messages.
	if len(rows) != 2 {
		t.Errorf("expected 2 unembedded, got %d", len(rows))
	}
}

func TestDeleteMessageAlsoDeletesEmbedding(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "d.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", Text: "hi", Raw: []byte(`{}`),
	})
	_ = st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004", Vector: mkVec(768, 0.1),
	})
	if err := st.DeleteMessage(ctx, "C1", "1.0"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embedding_meta WHERE channel_id='C1' AND ts='1.0'`).Scan(&n)
	if n != 0 {
		t.Errorf("embedding meta not deleted: %d rows", n)
	}
	_ = st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embeddings`).Scan(&n)
	if n != 0 {
		t.Errorf("vec1 row not deleted: %d rows", n)
	}
}
