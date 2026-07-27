package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingShareRoundtrip(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "p.db"))
	defer st.Close()
	ctx := context.Background()

	id, err := st.CreatePendingShare(ctx, "C1", []byte(`[{"type":"section"}]`), []string{"F1", "F2"}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("id empty")
	}
	got, err := st.GetPendingShare(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.ChannelID != "C1" || len(got.FileIDs) != 2 || got.FileIDs[1] != "F2" {
		t.Fatalf("got: %+v", got)
	}
	if err := st.DeletePendingShare(ctx, id); err != nil {
		t.Fatal(err)
	}
	got2, _ := st.GetPendingShare(ctx, id)
	if got2 != nil {
		t.Fatal("expected nil after delete")
	}
}

func TestPurgeExpiredPendingShares(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "p2.db"))
	defer st.Close()
	ctx := context.Background()

	past, _ := st.CreatePendingShare(ctx, "C1", []byte(`[]`), nil, time.Now().Add(-1*time.Minute))
	future, _ := st.CreatePendingShare(ctx, "C1", []byte(`[]`), nil, time.Now().Add(time.Hour))
	if err := st.PurgeExpiredPendingShares(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ := st.GetPendingShare(ctx, past); p != nil {
		t.Error("past share not purged")
	}
	if f, _ := st.GetPendingShare(ctx, future); f == nil {
		t.Error("future share purged incorrectly")
	}
}
