package sqlitestore

import (
	"context"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// Hydrate returns full Hit rows in the same order as keys. Missing rows are
// silently dropped (they may have been deleted between retrieval and hydration).
// For threaded replies, ThreadParent is populated from the same DB.
func (s *Store) Hydrate(ctx context.Context, keys []model.MessageKey) ([]model.Hit, error) {
	out := make([]model.Hit, 0, len(keys))
	for _, k := range keys {
		row := s.db.QueryRowContext(ctx, `
			SELECT m.channel_id, m.ts, coalesce(m.thread_ts,''), coalesce(m.user_id,''),
			       coalesce(m.text,''), coalesce(m.subtype,''), m.posted_at, m.edited_at,
			       coalesce(c.name,''), coalesce(u.real_name, u.username, m.user_id, '')
			FROM messages m
			LEFT JOIN channels c ON c.id = m.channel_id
			LEFT JOIN users u ON u.id = m.user_id
			WHERE m.channel_id=? AND m.ts=?`, k.ChannelID, k.TS)
		var h model.Hit
		var postedAt, editedAt *string
		if err := row.Scan(
			&h.ChannelID, &h.TS, &h.ThreadTS, &h.UserID, &h.Text, &h.Subtype,
			&postedAt, &editedAt, &h.ChannelName, &h.AuthorName,
		); err != nil {
			continue
		}
		if postedAt != nil {
			if t, err := time.Parse(time.RFC3339Nano, *postedAt); err == nil {
				h.PostedAt = t
			}
		}
		if editedAt != nil {
			if t, err := time.Parse(time.RFC3339Nano, *editedAt); err == nil {
				h.EditedAt = &t
			}
		}
		if h.ThreadTS != "" && h.ThreadTS != h.TS {
			parent, _ := s.getParent(ctx, h.ChannelID, h.ThreadTS)
			h.ThreadParent = parent
		}
		files, err := s.filesForMessage(ctx, h.ChannelID, h.TS)
		if err != nil {
			return nil, fmt.Errorf("hydrate files %s/%s: %w", h.ChannelID, h.TS, err)
		}
		h.Files = files
		out = append(out, h)
	}
	return out, nil
}

func (s *Store) getParent(ctx context.Context, ch, ts string) (*model.MessageRow, error) {
	var r model.MessageRow
	var postedAt *string
	err := s.db.QueryRowContext(ctx, `
		SELECT channel_id, ts, coalesce(thread_ts,''), coalesce(user_id,''),
		       coalesce(text,''), coalesce(subtype,''), posted_at
		FROM messages WHERE channel_id=? AND ts=?`, ch, ts,
	).Scan(&r.ChannelID, &r.TS, &r.ThreadTS, &r.UserID, &r.Text, &r.Subtype, &postedAt)
	if err != nil {
		return nil, err
	}
	if postedAt != nil {
		if t, err := time.Parse(time.RFC3339Nano, *postedAt); err == nil {
			r.PostedAt = t
		}
	}
	return &r, nil
}

func (s *Store) filesForMessage(ctx context.Context, ch, ts string) ([]model.FileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, coalesce(f.name,''), coalesce(f.title,''), coalesce(f.mimetype,''),
		       coalesce(f.filetype,''), coalesce(f.size,0), coalesce(f.user_id,''),
		       coalesce(f.mode,''), coalesce(f.is_external,0),
		       coalesce(f.storage_uri,''), coalesce(f.sha256,''), f.download_state, coalesce(f.raw,'{}')
		FROM message_files mf JOIN files f ON f.id = mf.file_id
		WHERE mf.channel_id=? AND mf.message_ts=?`, ch, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FileRow
	for rows.Next() {
		var f model.FileRow
		var isExt int
		var raw string
		if err := rows.Scan(&f.ID, &f.Name, &f.Title, &f.Mimetype, &f.Filetype, &f.Size,
			&f.UserID, &f.Mode, &isExt, &f.StorageURI, &f.SHA256, &f.DownloadState, &raw); err != nil {
			return nil, err
		}
		f.IsExternal = isExt != 0
		f.Raw = []byte(raw)
		out = append(out, f)
	}
	return out, rows.Err()
}
