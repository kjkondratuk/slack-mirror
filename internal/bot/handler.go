// Package bot — this file wires the Slack event surface to the query engine.
// Three entry points:
//   - HandleAppMention: channel mention → ephemeral answer with Share button.
//   - HandleDM: direct message → in-channel answer with file uploads.
//   - HandleBlockActions: Share to Channel / Dismiss button clicks.
package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// Engine is the query pipeline that turns natural language into ranked hits.
type Engine interface {
	Answer(ctx context.Context, userQuery string, topN int) ([]model.Hit, error)
}

// Store is the persistence surface the handler needs for staged shares and
// file lookup on button click.
type Store interface {
	CreatePendingShare(ctx context.Context, channelID string, blocksJSON []byte, fileIDs []string, expiresAt time.Time) (string, error)
	GetPendingShare(ctx context.Context, id string) (*model.PendingShare, error)
	DeletePendingShare(ctx context.Context, id string) error
	PurgeExpiredPendingShares(ctx context.Context) error
	FileByID(ctx context.Context, id string) (*model.FileRow, error)
}

// Slack is the subset of slack.Client used by the handler. Kept narrow for
// unit-testing without a real Slack connection.
type Slack interface {
	PostMessageContext(ctx context.Context, ch string, opts ...slack.MsgOption) (string, string, error)
	PostEphemeralContext(ctx context.Context, ch, userID string, opts ...slack.MsgOption) (string, error)
}

type Handler struct {
	engine   Engine
	store    Store
	blobs    BlobReader
	uploader SlackUploader
	api      Slack
	sm       *socketmode.Client
	identity Identity
	maxDM    int
	maxEphem int
	log      *slog.Logger
}

func NewHandler(engine Engine, store Store, blobs BlobReader, uploader SlackUploader, api Slack, sm *socketmode.Client, identity Identity, maxDM, maxEphem int) *Handler {
	return &Handler{
		engine: engine, store: store, blobs: blobs, uploader: uploader, api: api, sm: sm,
		identity: identity, maxDM: maxDM, maxEphem: maxEphem, log: slog.Default(),
	}
}

// HandleAppMention answers with an ephemeral message plus a Share-to-Channel
// button. The DM-shaped blocks (without the button) are staged in
// pending_shares so the click handler can post them verbatim.
func (h *Handler) HandleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) error {
	query := stripMention(ev.Text, h.identity.UserID)
	if strings.TrimSpace(query) == "" {
		return h.postEphemeralHelp(ctx, ev.Channel, ev.User)
	}
	hits, err := h.engine.Answer(ctx, query, h.maxEphem)
	if err != nil {
		h.log.Warn("engine.Answer", "err", err)
	}
	dmBlocks := BuildResponse(query, hits, false, "")
	dmBlocksJSON, _ := json.Marshal(dmBlocks)
	fileIDs := collectFileIDs(hits)
	shareID, err := h.store.CreatePendingShare(ctx, ev.Channel, dmBlocksJSON, fileIDs, time.Now().Add(24*time.Hour))
	if err != nil {
		return fmt.Errorf("create pending share: %w", err)
	}
	ephemBlocks := BuildResponse(query, hits, true, "share:"+shareID)
	_, err = h.api.PostEphemeralContext(ctx, ev.Channel, ev.User, slack.MsgOptionBlocks(ephemBlocks...))
	return err
}

// HandleDM answers a direct message inline with any file uploads.
func (h *Handler) HandleDM(ctx context.Context, ev *slackevents.MessageEvent) error {
	// Ignore our own echoes. Guard against empty-string false-positives:
	// both identity.BotID and ev.BotID can be "" for real user messages.
	if h.identity.UserID != "" && ev.User == h.identity.UserID {
		return nil
	}
	if h.identity.BotID != "" && ev.BotID == h.identity.BotID {
		return nil
	}
	query := ev.Text
	if strings.TrimSpace(query) == "" {
		return h.postDMHelp(ctx, ev.Channel)
	}
	hits, err := h.engine.Answer(ctx, query, h.maxDM)
	if err != nil {
		h.log.Warn("engine.Answer", "err", err)
	}
	blocks := BuildResponse(query, hits, false, "")
	if _, _, err := h.api.PostMessageContext(ctx, ev.Channel, slack.MsgOptionBlocks(blocks...)); err != nil {
		return err
	}
	// Files are uploaded as separate messages so Slack renders them inline.
	for _, hit := range hits {
		if err := ReuploadFiles(ctx, h.uploader, h.blobs, ev.Channel, hit.Files); err != nil {
			h.log.Warn("reupload files", "channel", ev.Channel, "err", err)
		}
	}
	return nil
}

// HandleBlockActions handles the Share to Channel and Dismiss buttons.
func (h *Handler) HandleBlockActions(ctx context.Context, cb *slack.InteractionCallback) error {
	if len(cb.ActionCallback.BlockActions) == 0 {
		return nil
	}
	act := cb.ActionCallback.BlockActions[0]
	switch act.ActionID {
	case "dismiss":
		// Ephemeral messages self-dismiss on click; nothing to do here.
		return nil
	case "share_to_channel":
		id := strings.TrimPrefix(act.Value, "share:")
		share, err := h.store.GetPendingShare(ctx, id)
		if err != nil || share == nil {
			return fmt.Errorf("pending share not found: %s", id)
		}
		var blocks []slack.Block
		if err := json.Unmarshal(share.BlocksJSON, &blocks); err != nil {
			return fmt.Errorf("decode blocks: %w", err)
		}
		// Attribution footer added at share time so viewers see who shared.
		blocks = append(blocks, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_shared by <@%s>_", cb.User.ID), false, false)))
		if _, _, err := h.api.PostMessageContext(ctx, share.ChannelID, slack.MsgOptionBlocks(blocks...)); err != nil {
			return err
		}
		for _, fid := range share.FileIDs {
			f, err := h.store.FileByID(ctx, fid)
			if err != nil || f == nil {
				continue
			}
			if err := ReuploadFiles(ctx, h.uploader, h.blobs, share.ChannelID, []model.FileRow{*f}); err != nil {
				h.log.Warn("reupload file", "id", fid, "err", err)
			}
		}
		_ = h.store.DeletePendingShare(ctx, id)
	}
	return nil
}

func (h *Handler) postEphemeralHelp(ctx context.Context, ch, user string) error {
	_, err := h.api.PostEphemeralContext(ctx, ch, user,
		slack.MsgOptionText("Ask me in plain English — e.g. `@bot what did we decide about DrugBank?`", false))
	return err
}

func (h *Handler) postDMHelp(ctx context.Context, ch string) error {
	_, _, err := h.api.PostMessageContext(ctx, ch,
		slack.MsgOptionText("Ask me in plain English — e.g. `what did we decide about DrugBank?`", false))
	return err
}

func stripMention(text, selfUserID string) string {
	prefix := "<@" + selfUserID + ">"
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), prefix))
}

func collectFileIDs(hits []model.Hit) []string {
	var ids []string
	for _, h := range hits {
		for _, f := range h.Files {
			if f.DownloadState == "stored" {
				ids = append(ids, f.ID)
			}
		}
	}
	return ids
}
