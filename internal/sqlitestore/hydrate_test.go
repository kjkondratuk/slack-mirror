package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestHydrateReturnsFullHits(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "h.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "technical"})
	_ = st.UpsertUser(ctx, model.User{ID: "U1", Username: "caleb", RealName: "Caleb Hamilton"})
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", UserID: "U1", Text: "hello", Raw: []byte(`{}`),
	})
	// Threaded reply
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "2.0", ThreadTS: "1.0", UserID: "U1", Text: "reply", Raw: []byte(`{}`),
	})

	hits, err := st.Hydrate(ctx, []model.MessageKey{{ChannelID: "C1", TS: "2.0"}, {ChannelID: "C1", TS: "1.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	if hits[0].TS != "2.0" || hits[0].AuthorName != "Caleb Hamilton" || hits[0].ChannelName != "technical" {
		t.Errorf("hit[0] = %+v", hits[0])
	}
	if hits[0].ThreadParent == nil || hits[0].ThreadParent.TS != "1.0" {
		t.Errorf("expected parent 1.0, got %+v", hits[0].ThreadParent)
	}
}
