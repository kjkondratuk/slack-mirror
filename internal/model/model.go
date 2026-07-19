// Package model holds the leaf data types shared across the service. It has no
// dependencies on other internal packages to keep the import graph acyclic.
package model

import "time"

type ActionKind int

const (
	ActionSkip ActionKind = iota
	ActionUpsert
	ActionDelete
)

func (k ActionKind) String() string {
	switch k {
	case ActionUpsert:
		return "upsert"
	case ActionDelete:
		return "delete"
	default:
		return "skip"
	}
}

// Action is the result of dispatching a single Slack message event.
type Action struct {
	Kind      ActionKind
	ChannelID string
	TS        string      // message ts (the storage key within a channel)
	Message   *MessageRow // non-nil only when Kind == ActionUpsert
}

// MessageRow is one row of the current-state mirror.
type MessageRow struct {
	ChannelID string
	TS        string
	ThreadTS  string // empty if not a thread reply
	UserID    string // empty for some system/bot messages
	Text      string
	Subtype   string     // empty for normal messages
	Raw       []byte     // latest full message payload (JSON)
	PostedAt  time.Time  // derived from TS
	EditedAt  *time.Time // from message.edited.ts when present
}

type Channel struct {
	ID        string
	Name      string
	IsPrivate bool
}

type User struct {
	ID       string
	Username string
	RealName string
	IsBot    bool
}

// FileRef is the metadata extracted from a message's files[] entry.
type FileRef struct {
	ID          string
	Name        string
	Title       string
	Mimetype    string
	Filetype    string
	Size        int64
	UserID      string
	Mode        string // hosted|external|snippet|…
	IsExternal  bool
	URLDownload string // url_private_download
	Raw         []byte
}

// FileRow is the persisted file record (FileRef + storage state).
type FileRow struct {
	FileRef
	StorageURI    string
	SHA256        string
	DownloadState string // pending|stored|skipped|failed
}

// SearchHit is one full-text search result.
type SearchHit struct {
	ChannelID string
	TS        string
	Text      string
}

// Embedding is a persisted vector for one message.
type Embedding struct {
	ChannelID  string
	TS         string
	Model      string
	EmbeddedAt time.Time
	Vector     []float32 // 768 elements for text-embedding-004
}

// PendingEmbed is a message row awaiting an embedding.
type PendingEmbed struct {
	ChannelID string
	TS        string
	Text      string
}

// MessageKey is a stable pointer to one mirrored message.
type MessageKey struct {
	ChannelID string
	TS        string
}

// RankedHit is one retrieval result before hydration.
type RankedHit struct {
	ChannelID string
	TS        string
	Score     float64 // higher = better after RRF fusion
	Source    string  // "fts" or "vec"; kept for debug/logging
}

// Hit is a hydrated result ready to be rendered into a Slack response.
type Hit struct {
	MessageRow   // embedded — text, user_id, thread_ts, posted_at, etc.
	ChannelName  string
	AuthorName   string      // resolved from users table; falls back to user_id
	ThreadParent *MessageRow // non-nil when the hit is a threaded reply
	Files        []FileRow
}

// QueryPlan is the result of LLM query rewrite.
type QueryPlan struct {
	SemanticQuery string    // required
	Author        string    // optional, matches users.real_name/username (case-insensitive substring)
	Channel       string    // optional, matches channels.name (case-insensitive substring)
	After         time.Time // zero if not set
	Before        time.Time // zero if not set
}

// PendingShare is a staged response body waiting for a Share-to-Channel click.
type PendingShare struct {
	ID         string
	ChannelID  string
	BlocksJSON []byte
	FileIDs    []string
	ExpiresAt  time.Time
}
