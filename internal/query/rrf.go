// Package query is the natural-language retrieval engine: query rewrite,
// hybrid FTS5+vector retrieval, RRF fusion, and hydration.
package query

import (
	"sort"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// ReciprocalRankFusion combines multiple ranked lists into one, dedupe by
// (channel_id, ts). k is the standard RRF constant (60 typical).
func ReciprocalRankFusion(lists [][]model.RankedHit, k int) []model.RankedHit {
	type key struct{ ch, ts string }
	scores := map[key]float64{}
	first := map[key]model.RankedHit{} // preserve first-seen metadata (source, etc.)
	for _, list := range lists {
		for rank, h := range list {
			kk := key{h.ChannelID, h.TS}
			scores[kk] += 1.0 / float64(k+rank+1) // rank is 0-indexed; RRF uses 1-indexed
			if _, ok := first[kk]; !ok {
				first[kk] = h
			}
		}
	}
	out := make([]model.RankedHit, 0, len(scores))
	for kk, s := range scores {
		h := first[kk]
		h.Score = s
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}
