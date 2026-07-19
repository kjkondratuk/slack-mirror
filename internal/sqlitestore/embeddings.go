package sqlitestore

import (
	"context"
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// vecJSON serializes a float32 vector into vec1's expected JSON-array literal.
// Used as the argument to vec1_from_json(?).
func vecJSON(v []float32) string {
	var b []byte
	b = append(b, '[')
	for i, x := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, "%g", x)
	}
	b = append(b, ']')
	return string(b)
}

// UpsertEmbedding inserts or replaces the embedding for one message. vec1's
// virtual table has a fixed (rowid, vector) schema and doesn't support
// ON CONFLICT, so we (a) upsert the metadata row and get its rowid, then
// (b) delete + insert the vector at that rowid. Both in one transaction.
func (s *Store) UpsertEmbedding(ctx context.Context, e model.Embedding) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Upsert metadata (channel_id, ts is UNIQUE) and read back the rowid.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO message_embedding_meta (channel_id, ts, model)
		VALUES (?, ?, ?)
		ON CONFLICT (channel_id, ts) DO UPDATE SET
			model=excluded.model,
			embedded_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		e.ChannelID, e.TS, e.Model,
	); err != nil {
		return fmt.Errorf("upsert meta: %w", err)
	}
	var rowid int64
	if err := tx.QueryRowContext(ctx,
		`SELECT rowid FROM message_embedding_meta WHERE channel_id=? AND ts=?`,
		e.ChannelID, e.TS,
	).Scan(&rowid); err != nil {
		return fmt.Errorf("read meta rowid: %w", err)
	}
	// vec1: delete any existing vector for this rowid, then insert.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM message_embeddings WHERE rowid=?`, rowid,
	); err != nil {
		return fmt.Errorf("delete existing vector: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO message_embeddings (rowid, vector) VALUES (?, vec1_from_json(?))`,
		rowid, vecJSON(e.Vector),
	); err != nil {
		return fmt.Errorf("insert vector: %w", err)
	}
	return tx.Commit()
}

// UnembeddedMessages returns up to limit messages that don't yet have an
// embedding for the given model. Used by the startup backfill sweeper.
// Sidecar meta table is the source of truth for "has an embedding".
func (s *Store) UnembeddedMessages(ctx context.Context, model_ string, limit int) ([]model.PendingEmbed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.channel_id, m.ts, coalesce(m.text,'')
		FROM messages m
		LEFT JOIN message_embedding_meta e
		  ON e.channel_id = m.channel_id AND e.ts = m.ts AND e.model = ?
		WHERE e.ts IS NULL AND coalesce(m.text,'') != ''
		LIMIT ?`, model_, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PendingEmbed
	for rows.Next() {
		var p model.PendingEmbed
		if err := rows.Scan(&p.ChannelID, &p.TS, &p.Text); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// deleteEmbedding is called from DeleteMessage. Deletes both the vector (by
// rowid looked up via meta) and the meta row itself. Idempotent no-op if
// no row exists.
func deleteEmbedding(ctx context.Context, tx querier, channelID, ts string) error {
	// vec1 has no FK, and virtual tables can't be joined-deleted, so we
	// look up the rowid and delete from both tables explicitly.
	var rowid int64
	row := tx.QueryRowContext(ctx,
		`SELECT rowid FROM message_embedding_meta WHERE channel_id=? AND ts=?`,
		channelID, ts)
	if err := row.Scan(&rowid); err != nil {
		// sql.ErrNoRows is fine — nothing to delete.
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM message_embeddings WHERE rowid=?`, rowid,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`DELETE FROM message_embedding_meta WHERE rowid=?`, rowid)
	return err
}
