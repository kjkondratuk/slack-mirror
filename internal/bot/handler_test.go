package bot

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
)

type fakeEngine struct{ answer []model.Hit }

func (f *fakeEngine) Answer(_ context.Context, _ string, _ int) ([]model.Hit, error) {
	return f.answer, nil
}

type fakeStore struct {
	shares map[string]*model.PendingShare
	files  map[string]*model.FileRow
	// hits keyed by "channelID/ts" — Hydrate returns the matching rows in the
	// input key order (mirrors the real Store.Hydrate contract).
	hits map[string]model.Hit
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		shares: map[string]*model.PendingShare{},
		files:  map[string]*model.FileRow{},
		hits:   map[string]model.Hit{},
	}
}

func (f *fakeStore) CreatePendingShare(_ context.Context, channelID string, blocksJSON []byte, fileIDs []string, expiresAt time.Time) (string, error) {
	id := "id-" + channelID
	f.shares[id] = &model.PendingShare{ID: id, ChannelID: channelID, BlocksJSON: blocksJSON, FileIDs: fileIDs, ExpiresAt: expiresAt}
	return id, nil
}
func (f *fakeStore) GetPendingShare(_ context.Context, id string) (*model.PendingShare, error) {
	return f.shares[id], nil
}
func (f *fakeStore) DeletePendingShare(_ context.Context, id string) error {
	delete(f.shares, id)
	return nil
}
func (f *fakeStore) PurgeExpiredPendingShares(_ context.Context) error { return nil }
func (f *fakeStore) Hydrate(_ context.Context, keys []model.MessageKey) ([]model.Hit, error) {
	out := make([]model.Hit, 0, len(keys))
	for _, k := range keys {
		if h, ok := f.hits[k.ChannelID+"/"+k.TS]; ok {
			out = append(out, h)
		}
	}
	return out, nil
}
func (f *fakeStore) FileByID(_ context.Context, id string) (*model.FileRow, error) {
	return f.files[id], nil
}

type fakeAPI struct {
	posted    []string
	ephemeral []string
}

func (f *fakeAPI) PostMessageContext(_ context.Context, ch string, _ ...slack.MsgOption) (string, string, error) {
	f.posted = append(f.posted, ch)
	return "", "", nil
}
func (f *fakeAPI) PostEphemeralContext(_ context.Context, ch, u string, _ ...slack.MsgOption) (string, error) {
	f.ephemeral = append(f.ephemeral, ch+","+u)
	return "", nil
}

type fakeUploader struct{ uploaded []string }

func (u *fakeUploader) UploadFileV2Context(_ context.Context, p SlackUploadParams) error {
	u.uploaded = append(u.uploaded, p.Filename)
	_, _ = io.Copy(io.Discard, p.Reader)
	return nil
}

type fakeBlobReader struct{}

func (fakeBlobReader) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("bytes")), nil
}

func TestHandleAppMentionPostsEphemeral(t *testing.T) {
	engine := &fakeEngine{answer: []model.Hit{{
		MessageRow: model.MessageRow{ChannelID: "C1", TS: "1.0", Text: "hi"},
		AuthorName: "A", ChannelName: "c",
	}}}
	store := newFakeStore()
	api := &fakeAPI{}
	up := &fakeUploader{}
	h := NewHandler(engine, store, fakeBlobReader{}, up, api, nil, Identity{UserID: "UBOT"}, 10, 3)
	if err := h.HandleAppMention(context.Background(), &slackevents.AppMentionEvent{
		Text: "<@UBOT> find something", Channel: "C1", User: "U9",
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.ephemeral) != 1 {
		t.Errorf("expected 1 ephemeral post, got %d", len(api.ephemeral))
	}
	if len(store.shares) != 1 {
		t.Errorf("expected 1 pending_share, got %d", len(store.shares))
	}
}

func TestHandleAppMentionEmptyQueryPostsHelp(t *testing.T) {
	api := &fakeAPI{}
	h := NewHandler(&fakeEngine{}, newFakeStore(), fakeBlobReader{}, &fakeUploader{}, api, nil, Identity{UserID: "UBOT"}, 10, 3)
	if err := h.HandleAppMention(context.Background(), &slackevents.AppMentionEvent{
		Text: "<@UBOT>", Channel: "C1", User: "U9",
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.ephemeral) != 1 {
		t.Errorf("expected 1 help ephemeral, got %d", len(api.ephemeral))
	}
}

func TestHandleDMPostsAndUploads(t *testing.T) {
	engine := &fakeEngine{answer: []model.Hit{{
		MessageRow:  model.MessageRow{ChannelID: "C1", TS: "1.0", Text: "hi"},
		AuthorName:  "A",
		ChannelName: "c",
		Files: []model.FileRow{{
			FileRef:       model.FileRef{ID: "F1", Name: "a.txt", Size: 5},
			StorageURI:    "gs://b/F1",
			DownloadState: "stored",
		}},
	}}}
	store := newFakeStore()
	api := &fakeAPI{}
	up := &fakeUploader{}
	h := NewHandler(engine, store, fakeBlobReader{}, up, api, nil, Identity{UserID: "UBOT"}, 10, 3)
	if err := h.HandleDM(context.Background(), &slackevents.MessageEvent{
		Text: "find X", Channel: "D1", User: "U9",
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.posted) != 1 {
		t.Errorf("expected 1 posted, got %d", len(api.posted))
	}
	if len(up.uploaded) != 1 {
		t.Errorf("expected 1 upload, got %d", len(up.uploaded))
	}
}

func TestHandleDMIgnoresOwnEcho(t *testing.T) {
	api := &fakeAPI{}
	h := NewHandler(&fakeEngine{}, newFakeStore(), fakeBlobReader{}, &fakeUploader{}, api, nil, Identity{UserID: "UBOT", BotID: "BBOT"}, 10, 3)
	if err := h.HandleDM(context.Background(), &slackevents.MessageEvent{
		Text: "x", Channel: "D1", User: "UBOT",
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.posted) != 0 {
		t.Errorf("expected 0 posted for own echo, got %d", len(api.posted))
	}
}

func TestHandleBlockActionsShareToChannel(t *testing.T) {
	store := newFakeStore()
	// Seed a hit so Hydrate returns something meaningful at share time.
	store.hits["C1/1.0"] = model.Hit{
		MessageRow:  model.MessageRow{ChannelID: "C1", TS: "1.0", Text: "hello"},
		AuthorName:  "Rukmini",
		ChannelName: "technical",
	}
	store.files["F1"] = &model.FileRow{
		FileRef:       model.FileRef{ID: "F1", Name: "a.txt", Size: 5},
		StorageURI:    "gs://b/F1",
		DownloadState: "stored",
	}
	// Stage a share payload in the new format (query + hit keys), matching
	// what HandleAppMention writes today.
	payload, _ := json.Marshal(sharePayload{
		Query: "hi",
		Keys:  []model.MessageKey{{ChannelID: "C1", TS: "1.0"}},
	})
	id, _ := store.CreatePendingShare(context.Background(), "C1", payload, []string{"F1"}, time.Now().Add(time.Hour))
	api := &fakeAPI{}
	up := &fakeUploader{}
	h := NewHandler(nil, store, fakeBlobReader{}, up, api, nil, Identity{UserID: "UBOT"}, 10, 3)
	cb := &slack.InteractionCallback{User: slack.User{ID: "U9"}}
	cb.ActionCallback.BlockActions = []*slack.BlockAction{
		{ActionID: "share_to_channel", Value: "share:" + id},
	}
	if err := h.HandleBlockActions(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	if len(api.posted) != 1 || api.posted[0] != "C1" {
		t.Errorf("expected 1 post to C1, got %v", api.posted)
	}
	if len(up.uploaded) != 1 {
		t.Errorf("expected 1 upload, got %d", len(up.uploaded))
	}
	if len(store.shares) != 0 {
		t.Errorf("expected share deleted, got %d", len(store.shares))
	}
}

// TestShareBlocksReencode guards against the interface-marshaling bug we saw
// in prod: json.Marshal([]slack.Block{...}) succeeds, but the inverse
// json.Unmarshal into []slack.Block fails because Block is an interface.
// The current handler avoids this by staging keys+query instead of blocks
// and re-rendering at share time; this test just codifies the invariant so
// we don't regress by reintroducing block staging.
func TestShareEncodedPayloadIsRoundTrippable(t *testing.T) {
	in := sharePayload{
		Query: "what did we decide about DrugBank",
		Keys: []model.MessageKey{
			{ChannelID: "C1", TS: "1.0"},
			{ChannelID: "C2", TS: "2.5"},
		},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out sharePayload
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("round-trip failed: %v", err)
	}
	if out.Query != in.Query || len(out.Keys) != 2 || out.Keys[1].TS != "2.5" {
		t.Errorf("round-trip mismatch: %+v", out)
	}
}

func TestHandleBlockActionsDismissNoop(t *testing.T) {
	api := &fakeAPI{}
	h := NewHandler(nil, newFakeStore(), fakeBlobReader{}, &fakeUploader{}, api, nil, Identity{UserID: "UBOT"}, 10, 3)
	cb := &slack.InteractionCallback{User: slack.User{ID: "U9"}}
	cb.ActionCallback.BlockActions = []*slack.BlockAction{{ActionID: "dismiss", Value: "dismiss"}}
	if err := h.HandleBlockActions(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	if len(api.posted) != 0 {
		t.Errorf("expected 0 posts for dismiss, got %d", len(api.posted))
	}
}

func TestStripMention(t *testing.T) {
	if got := stripMention("<@UBOT> hello", "UBOT"); got != "hello" {
		t.Errorf("stripMention with prefix = %q", got)
	}
	if got := stripMention("  <@UBOT>   hello world  ", "UBOT"); got != "hello world" {
		t.Errorf("stripMention with padding = %q", got)
	}
	if got := stripMention("plain text", "UBOT"); got != "plain text" {
		t.Errorf("stripMention no-op = %q", got)
	}
}
