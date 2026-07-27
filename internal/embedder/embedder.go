// Package embedder produces vector embeddings for mirrored messages via
// Vertex AI and persists them to the store. Runs as one goroutine driven
// by an in-process channel; failures are logged and do not block mirroring.
package embedder

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

// Store is the subset of the store this package needs.
type Store interface {
	UpsertEmbedding(ctx context.Context, e model.Embedding) error
	UnembeddedMessages(ctx context.Context, model string, limit int) ([]model.PendingEmbed, error)
}

type item struct{ ChannelID, TS, Text string }

type Embedder struct {
	client    vertex.Client
	store     Store
	model     string
	batchSize int
	queue     chan item
	log       *slog.Logger
}

func New(client vertex.Client, store Store, model string, batchSize int) *Embedder {
	return &Embedder{
		client: client, store: store, model: model, batchSize: batchSize,
		queue: make(chan item, 1024),
		log:   slog.Default(),
	}
}

func (e *Embedder) WithLogger(l *slog.Logger) *Embedder { e.log = l; return e }

// Enqueue is non-blocking: if the queue is full we drop and log. Missed
// items are picked up by the next Backfill sweep.
func (e *Embedder) Enqueue(ctx context.Context, channelID, ts, text string) {
	if text == "" {
		return
	}
	select {
	case e.queue <- item{ChannelID: channelID, TS: ts, Text: text}:
	default:
		e.log.Warn("embedder queue full; dropping (will be picked up by backfill)",
			"channel", channelID, "ts", ts)
	}
}

// Run drains the queue until ctx is cancelled. Batches items up to batchSize
// or every 500ms, whichever hits first.
func (e *Embedder) Run(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	buf := make([]item, 0, e.batchSize)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if err := e.embedBatch(ctx, buf); err != nil {
			e.log.Warn("embed batch failed", "n", len(buf), "err", err)
		}
		buf = buf[:0]
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case it := <-e.queue:
			buf = append(buf, it)
			if len(buf) >= e.batchSize {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}

func (e *Embedder) embedBatch(ctx context.Context, items []item) error {
	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.Text
	}
	vecs, err := e.client.Embed(ctx, texts)
	if err != nil {
		return fmt.Errorf("embed: %w", err)
	}
	if len(vecs) != len(items) {
		return fmt.Errorf("embed: got %d vectors for %d texts", len(vecs), len(items))
	}
	for i, it := range items {
		if err := e.store.UpsertEmbedding(ctx, model.Embedding{
			ChannelID: it.ChannelID, TS: it.TS, Model: e.model, Vector: vecs[i],
		}); err != nil {
			e.log.Warn("upsert embedding failed", "channel", it.ChannelID, "ts", it.TS, "err", err)
		}
	}
	return nil
}

// Backfill embeds every currently-unembedded message. Safe to call at startup
// and periodically. Runs until nothing is left or the context is cancelled.
func (e *Embedder) Backfill(ctx context.Context) error {
	total := 0
	for {
		pend, err := e.store.UnembeddedMessages(ctx, e.model, e.batchSize)
		if err != nil {
			return fmt.Errorf("scan unembedded: %w", err)
		}
		if len(pend) == 0 {
			break
		}
		items := make([]item, len(pend))
		for i, p := range pend {
			items[i] = item{ChannelID: p.ChannelID, TS: p.TS, Text: p.Text}
		}
		if err := e.embedBatch(ctx, items); err != nil {
			return err
		}
		total += len(pend)
		e.log.Info("embed backfill progress", "batch", len(pend), "total", total)
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	e.log.Info("embed backfill complete", "total", total)
	return nil
}
