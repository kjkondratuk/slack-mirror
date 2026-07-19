package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestVectorSearchOrdersByDistance(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "v.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	for _, tt := range []struct {
		ts  string
		vec []float32
	}{
		{"1.0", mkVec(768, 0.1)},
		{"2.0", mkVec(768, 0.9)},
		{"3.0", mkVec(768, 0.11)},
	} {
		_ = st.UpsertMessage(ctx, model.MessageRow{ChannelID: "C1", TS: tt.ts, Text: "x", Raw: []byte(`{}`)})
		_ = st.UpsertEmbedding(ctx, model.Embedding{ChannelID: "C1", TS: tt.ts, Model: "text-embedding-004", Vector: tt.vec})
	}
	hits, err := st.VectorSearch(ctx, mkVec(768, 0.1), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 || hits[0].TS != "1.0" {
		t.Fatalf("expected TS 1.0 closest; got %+v", hits)
	}
	// TS 3.0 (0.11) should be closer than TS 2.0 (0.9)
	if hits[1].TS != "3.0" {
		t.Fatalf("expected TS 3.0 second; got %+v", hits)
	}
}
