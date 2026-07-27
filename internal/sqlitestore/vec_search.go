package sqlitestore

import (
	"context"
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// VectorSearch returns up to k message pointers ordered by ascending L2
// distance. vec1's virtual table does NOT accept `MATCH … AND k = ?` (that's
// sqlite-vec syntax); it uses an explicit distance function in ORDER BY with
// a LIMIT. vec1's HIDDEN `distance` column returns diagnostic JSON, so we
// alias vec1_l2_distance() directly.
//
// Score = 1 - distance so higher = better (matches the FTS5 rank convention
// used by the fusion step). L2 distance is unbounded but for text-embedding
// vectors (near-unit-norm) distances typically stay under 2, keeping the
// score sign-consistent with FTS5 rank.
func (s *Store) VectorSearch(ctx context.Context, query []float32, k int) ([]model.RankedHit, error) {
	q := vecJSON(query)
	rows, err := s.db.QueryContext(ctx, `
		SELECT meta.channel_id, meta.ts,
		       vec1_l2_distance(vec1_from_json(?), e.vector) AS d
		FROM message_embeddings e
		JOIN message_embedding_meta meta ON meta.rowid = e.rowid
		ORDER BY d
		LIMIT ?`, q, k)
	if err != nil {
		return nil, fmt.Errorf("vec search: %w", err)
	}
	defer rows.Close()
	var out []model.RankedHit
	for rows.Next() {
		var h model.RankedHit
		var dist float64
		if err := rows.Scan(&h.ChannelID, &h.TS, &dist); err != nil {
			return nil, err
		}
		h.Score = 1.0 - dist
		h.Source = "vec"
		out = append(out, h)
	}
	return out, rows.Err()
}
