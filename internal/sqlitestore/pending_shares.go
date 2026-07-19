package sqlitestore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func (s *Store) CreatePendingShare(ctx context.Context, channelID string, blocksJSON []byte, fileIDs []string, expiresAt time.Time) (string, error) {
	id := shortID()
	filesJSON, _ := json.Marshal(fileIDs)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO pending_shares (id, channel_id, blocks_json, file_ids, expires_at)
		 VALUES (?, ?, ?, ?, ?)`,
		id, channelID, string(blocksJSON), string(filesJSON), expiresAt.UTC().Format(time.RFC3339),
	); err != nil {
		return "", fmt.Errorf("insert pending_share: %w", err)
	}
	return id, nil
}

func (s *Store) GetPendingShare(ctx context.Context, id string) (*model.PendingShare, error) {
	var (
		p       model.PendingShare
		blocks  string
		files   string
		expires string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, channel_id, blocks_json, file_ids, expires_at FROM pending_shares WHERE id=?`, id,
	).Scan(&p.ID, &p.ChannelID, &blocks, &files, &expires)
	if err != nil {
		return nil, nil // caller treats nil,nil as "not found"
	}
	p.BlocksJSON = []byte(blocks)
	_ = json.Unmarshal([]byte(files), &p.FileIDs)
	if t, err := time.Parse(time.RFC3339, expires); err == nil {
		p.ExpiresAt = t
	}
	return &p, nil
}

func (s *Store) DeletePendingShare(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_shares WHERE id=?`, id)
	return err
}

func (s *Store) PurgeExpiredPendingShares(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM pending_shares WHERE expires_at < strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
	)
	return err
}

func shortID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
