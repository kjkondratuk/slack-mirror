package consumer

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/dispatch"
	"github.com/kjkondratuk/slack-mirror/internal/files"
	"github.com/kjkondratuk/slack-mirror/internal/health"
	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// FileHandler downloads + records a message's file attachments. *files.Downloader implements it.
type FileHandler interface {
	Handle(ctx context.Context, channelID, messageTS string, refs []model.FileRef) error
}

// BotHandler dispatches bot-facing Slack events (mentions, DMs, block actions).
// May be nil when BOT_ENABLED is false; the Run loop guards accordingly.
type BotHandler interface {
	HandleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) error
	HandleDM(ctx context.Context, ev *slackevents.MessageEvent) error
	HandleBlockActions(ctx context.Context, cb *slack.InteractionCallback) error
}

type Consumer struct {
	client     *socketmode.Client
	store      Writer
	resolver   Resolver
	filter     dispatch.Filter
	log        *slog.Logger
	state      *health.State
	downloader FileHandler
	embedder   EmbedEnqueuer
	bot        BotHandler
}

func NewConsumer(sm *socketmode.Client, store Writer, r Resolver, f dispatch.Filter, log *slog.Logger, state *health.State, downloader FileHandler, embedder EmbedEnqueuer, bot BotHandler) *Consumer {
	return &Consumer{client: sm, store: store, resolver: r, filter: f, log: log, state: state, downloader: downloader, embedder: embedder, bot: bot}
}

// handleMessage maps one message event to an action and applies it.
func (c *Consumer) handleMessage(ctx context.Context, ev *slackevents.MessageEvent, rawPayload []byte) error {
	channelID := ev.Channel
	act, err := dispatch.Dispatch(channelID, ev, c.filter)
	if err != nil {
		return err
	}
	if c.log != nil {
		c.log.Info("event", "channel", channelID, "ts", act.TS, "action", act.Kind.String())
	}
	if err := Apply(ctx, c.store, c.resolver, act); err != nil {
		if c.state != nil {
			c.state.WriteErrors.Add(1)
		}
		return err
	}
	if c.state != nil {
		c.state.MarkEvent(time.Now())
	}
	// Push to embedder on live upserts with non-empty text; non-blocking.
	// Anything dropped (queue full) is caught by the next Backfill sweep.
	if c.embedder != nil && act.Kind == model.ActionUpsert && act.Message != nil && act.Message.Text != "" {
		c.embedder.Enqueue(ctx, act.ChannelID, act.TS, act.Message.Text)
	}
	// File attachments: only for upserted messages (FK requires the message row to exist).
	// Handle is called even with zero refs so reconcile can GC files dropped by an edit.
	if c.downloader != nil && act.Kind == model.ActionUpsert {
		if msg := fileMsg(ev, rawPayload); msg != nil {
			if err := c.downloader.Handle(ctx, act.ChannelID, act.TS, files.FromMsg(msg)); err != nil {
				c.log.Error("file handle", "channel", act.ChannelID, "ts", act.TS, "err", err)
			}
		}
	}
	return nil
}

// fileMsg returns the slack.Msg carrying file attachments for a message event.
// For message_changed the inner ev.Message holds the files; for a new message we
// parse the raw payload's event object into a slack.Msg (slackevents.MessageEvent
// does not surface files at the top level).
func fileMsg(ev *slackevents.MessageEvent, rawPayload []byte) *slack.Msg {
	if ev.SubType == "message_changed" {
		return ev.Message
	}
	if len(rawPayload) == 0 {
		return nil
	}
	var p struct {
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(rawPayload, &p); err != nil || len(p.Event) == 0 {
		return nil
	}
	var m slack.Msg
	if err := json.Unmarshal(p.Event, &m); err != nil {
		return nil
	}
	return &m
}

// Run consumes Socket Mode events until ctx is cancelled. It acks each envelope
// immediately (Slack retries within ~3s) and then performs the idempotent write.
func (c *Consumer) Run(ctx context.Context) error {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case evt, ok := <-c.client.Events:
				if !ok {
					return
				}
				switch evt.Type {
				case socketmode.EventTypeConnecting:
					c.log.Info("socketmode connecting")
				case socketmode.EventTypeConnected:
					c.log.Info("socketmode connected")
					if c.state != nil {
						c.state.SetConnected(true)
					}
				case socketmode.EventTypeDisconnect:
					c.log.Info("socketmode disconnected")
					if c.state != nil {
						c.state.SetConnected(false)
					}
				case socketmode.EventTypeConnectionError, socketmode.EventTypeInvalidAuth,
					socketmode.EventTypeErrorBadMessage, socketmode.EventTypeErrorWriteFailed,
					socketmode.EventTypeIncomingError:
					if c.log != nil {
						c.log.Warn("socketmode error", "type", evt.Type)
					}
				case socketmode.EventTypeEventsAPI:
					eventsAPI, ok := evt.Data.(slackevents.EventsAPIEvent)
					if !ok {
						continue
					}
					var payload []byte
					if evt.Request != nil {
						c.client.Ack(*evt.Request) // ack first, then write
						payload = evt.Request.Payload
					}
					if eventsAPI.Type == slackevents.CallbackEvent {
						switch inner := eventsAPI.InnerEvent.Data.(type) {
						case *slackevents.AppMentionEvent:
							// Bot handles mentions; skip mirror pipeline for these.
							if c.bot != nil {
								if err := c.bot.HandleAppMention(ctx, inner); err != nil {
									c.log.Warn("bot app_mention", "err", err)
								}
							}
						case *slackevents.MessageEvent:
							// DMs to the bot go to the bot handler instead of the mirror.
							if inner.ChannelType == "im" {
								if c.bot != nil {
									if err := c.bot.HandleDM(ctx, inner); err != nil {
										c.log.Warn("bot dm", "err", err)
									}
								}
								continue
							}
							if err := c.handleMessage(ctx, inner, payload); err != nil {
								c.log.Error("handle message", "err", err)
							}
						}
					}
				case socketmode.EventTypeInteractive:
					cb, ok := evt.Data.(slack.InteractionCallback)
					if !ok {
						continue
					}
					if evt.Request != nil {
						c.client.Ack(*evt.Request)
					}
					if c.bot != nil {
						if err := c.bot.HandleBlockActions(ctx, &cb); err != nil {
							c.log.Warn("bot block_actions", "err", err)
						}
					}
				}
			}
		}
	}()
	return c.client.RunContext(ctx)
}
