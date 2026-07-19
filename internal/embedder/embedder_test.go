package embedder

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

type recStore struct {
	mu     sync.Mutex
	stored []model.Embedding
	pend   []struct{ ch, ts, text string }
}

func (s *recStore) UpsertEmbedding(ctx context.Context, e model.Embedding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = append(s.stored, e)
	return nil
}
func (s *recStore) UnembeddedMessages(ctx context.Context, m string, n int) ([]model.PendingEmbed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.PendingEmbed, 0, len(s.pend))
	for _, p := range s.pend {
		out = append(out, model.PendingEmbed{ChannelID: p.ch, TS: p.ts, Text: p.text})
	}
	// simulate "picked" — clear after returning so a second call gets empty
	s.pend = nil
	return out, nil
}

func TestEmbedderProcessesEnqueuedBatch(t *testing.T) {
	st := &recStore{}
	vc := &vertex.FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = make([]float32, 768)
				out[i][0] = float32(i + 1)
			}
			return out, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := New(vc, st, "text-embedding-004", 3)
	go e.Run(ctx)

	e.Enqueue(context.Background(), "C1", "1.0", "hello")
	e.Enqueue(context.Background(), "C1", "2.0", "world")
	e.Enqueue(context.Background(), "C1", "3.0", "batch")

	deadline := time.After(2 * time.Second)
	for {
		st.mu.Lock()
		n := len(st.stored)
		st.mu.Unlock()
		if n == 3 {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("timed out; stored=%d", n)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestBackfillEmbedsAllPending(t *testing.T) {
	st := &recStore{pend: []struct{ ch, ts, text string }{
		{"C1", "1.0", "a"}, {"C1", "2.0", "b"},
	}}
	vc := &vertex.FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = make([]float32, 768)
			}
			return out, nil
		},
	}
	e := New(vc, st, "text-embedding-004", 10)
	if err := e.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.stored) != 2 {
		t.Fatalf("stored=%d", len(st.stored))
	}
}
