-- +goose Up
-- vec1 has a fixed schema (rowid + vector). Metadata lives in a sidecar.
CREATE VIRTUAL TABLE message_embeddings USING vec1;

-- +goose StatementBegin
-- Configure vec1 to use the flat index (deterministic, no training needed).
-- Idempotent: safe to run at startup even if the config already exists.
INSERT INTO message_embeddings(cmd, vector) VALUES('rebuild', '{index:"flat"}');
-- +goose StatementEnd

CREATE TABLE message_embedding_meta (
    rowid       INTEGER PRIMARY KEY,
    channel_id  TEXT NOT NULL,
    ts          TEXT NOT NULL,
    model       TEXT NOT NULL,
    embedded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    UNIQUE (channel_id, ts)
);
CREATE INDEX message_embedding_meta_channel_ts_idx
    ON message_embedding_meta(channel_id, ts);

CREATE TABLE pending_shares (
    id           TEXT PRIMARY KEY,
    channel_id   TEXT NOT NULL,
    blocks_json  TEXT NOT NULL,
    file_ids     TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    expires_at   TEXT NOT NULL
);
CREATE INDEX pending_shares_expires_idx ON pending_shares(expires_at);

-- +goose Down
DROP INDEX pending_shares_expires_idx;
DROP TABLE pending_shares;
DROP INDEX message_embedding_meta_channel_ts_idx;
DROP TABLE message_embedding_meta;
DROP TABLE message_embeddings;
