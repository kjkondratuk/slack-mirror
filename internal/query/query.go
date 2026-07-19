package query

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

// Store is the subset of the sqlitestore surface used by the query engine.
type Store interface {
	Search(ctx context.Context, query string, limit int) ([]model.SearchHit, error)
	VectorSearch(ctx context.Context, query []float32, k int) ([]model.RankedHit, error)
	// Hydrate returns full Hit rows in the order of `keys` (drops missing).
	Hydrate(ctx context.Context, keys []model.MessageKey) ([]model.Hit, error)
}

type Engine struct {
	client vertex.Client
	store  Store
}

func NewEngine(client vertex.Client, store Store) *Engine {
	return &Engine{client: client, store: store}
}

// Answer runs the pipeline and returns up to topN hydrated hits.
func (e *Engine) Answer(ctx context.Context, userQuery string, topN int) ([]model.Hit, error) {
	plan, err := e.rewrite(ctx, userQuery)
	if err != nil {
		// Fallback: use raw text, no filters.
		plan = model.QueryPlan{SemanticQuery: userQuery}
	}
	// Parallel retrievals.
	type ftsResult struct {
		hits []model.SearchHit
		err  error
	}
	type vecResult struct {
		hits []model.RankedHit
		err  error
	}
	ftsCh := make(chan ftsResult, 1)
	vecCh := make(chan vecResult, 1)

	go func() {
		hits, err := e.store.Search(ctx, ftsQuery(plan.SemanticQuery), 30)
		ftsCh <- ftsResult{hits, err}
	}()
	go func() {
		vecs, err := e.client.Embed(ctx, []string{plan.SemanticQuery})
		if err != nil || len(vecs) == 0 {
			vecCh <- vecResult{nil, err}
			return
		}
		hits, err := e.store.VectorSearch(ctx, vecs[0], 100)
		vecCh <- vecResult{hits, err}
	}()

	fts := <-ftsCh
	vec := <-vecCh

	var lists [][]model.RankedHit
	if fts.err == nil {
		lists = append(lists, toRanked(fts.hits, "fts"))
	}
	if vec.err == nil {
		lists = append(lists, vec.hits)
	}

	fused := ReciprocalRankFusion(lists, 60)

	// Filter by plan filters after fusion via hydration + post-filter.
	keys := make([]model.MessageKey, 0, len(fused))
	for _, h := range fused {
		keys = append(keys, model.MessageKey{ChannelID: h.ChannelID, TS: h.TS})
	}
	hits, err := e.store.Hydrate(ctx, keys)
	if err != nil {
		return nil, err
	}
	hits = filterHits(hits, plan)
	if len(hits) > topN {
		hits = hits[:topN]
	}
	return hits, nil
}

func (e *Engine) rewrite(ctx context.Context, userQuery string) (model.QueryPlan, error) {
	raw, err := e.client.Rewrite(ctx, userQuery)
	if err != nil {
		return model.QueryPlan{}, err
	}
	return ParsePlan(raw)
}

func ParsePlan(raw string) (model.QueryPlan, error) {
	var v struct {
		SemanticQuery string `json:"semantic_query"`
		Author        string `json:"author"`
		Channel       string `json:"channel"`
		After         string `json:"after"`
		Before        string `json:"before"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return model.QueryPlan{}, fmt.Errorf("parse plan: %w", err)
	}
	if v.SemanticQuery == "" {
		return model.QueryPlan{}, fmt.Errorf("plan missing semantic_query")
	}
	p := model.QueryPlan{SemanticQuery: v.SemanticQuery, Author: v.Author, Channel: v.Channel}
	if v.After != "" {
		t, err := time.Parse("2006-01-02", v.After)
		if err != nil {
			return p, fmt.Errorf("after date: %w", err)
		}
		p.After = t
	}
	if v.Before != "" {
		t, err := time.Parse("2006-01-02", v.Before)
		if err != nil {
			return p, fmt.Errorf("before date: %w", err)
		}
		p.Before = t
	}
	return p, nil
}

// ftsQuery is a very light sanitizer that keeps the free-form query safe for FTS5.
func ftsQuery(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '"', '(', ')', ':', '*':
			out = append(out, ' ')
		default:
			out = append(out, r)
		}
	}
	return string(out)
}

func toRanked(hits []model.SearchHit, source string) []model.RankedHit {
	out := make([]model.RankedHit, len(hits))
	for i, h := range hits {
		out[i] = model.RankedHit{ChannelID: h.ChannelID, TS: h.TS, Source: source}
	}
	return out
}

// filterHits applies plan.Author/Channel/After/Before to hydrated hits.
// Empty filter fields are wildcards. Case-insensitive substring match on names.
func filterHits(hits []model.Hit, p model.QueryPlan) []model.Hit {
	out := hits[:0]
	for _, h := range hits {
		if p.Author != "" && !containsFold(h.AuthorName, p.Author) {
			continue
		}
		if p.Channel != "" && !containsFold(h.ChannelName, p.Channel) {
			continue
		}
		if !p.After.IsZero() && h.PostedAt.Before(p.After) {
			continue
		}
		if !p.Before.IsZero() && h.PostedAt.After(p.Before.Add(24*time.Hour)) {
			// Inclusive "before <date>" = strictly less than date+1d.
			continue
		}
		out = append(out, h)
	}
	return out
}

func containsFold(hay, needle string) bool {
	return len(needle) == 0 || indexFold(hay, needle) >= 0
}

func indexFold(s, sub string) int {
	if sub == "" {
		return 0
	}
	ls := lower(s)
	lsub := lower(sub)
	for i := 0; i+len(lsub) <= len(ls); i++ {
		if ls[i:i+len(lsub)] == lsub {
			return i
		}
	}
	return -1
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
