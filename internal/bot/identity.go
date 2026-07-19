// Package bot implements the query-answering Slack bot layered on top of the
// mirror store. This file resolves the bot's own identity so the mirror can
// skip re-storing our own outbound messages.
package bot

import (
	"context"
	"fmt"

	"github.com/slack-go/slack"
)

type authTestResp struct {
	UserID string
	BotID  string
}

// authAPI is a narrow interface over slack.Client used only for AuthTest.
// Kept minimal so the resolver is unit-testable.
type authAPI interface {
	AuthTestContext(ctx context.Context) (*authTestResp, error)
}

// Identity is the bot's own Slack IDs. Used by the anti-mirror filter.
type Identity struct {
	UserID string // e.g. "U0BOTABCDEF" — appears in msg.User
	BotID  string // e.g. "B0XYZ"        — appears in msg.BotID
}

func ResolveIdentity(ctx context.Context, api authAPI) (Identity, error) {
	resp, err := api.AuthTestContext(ctx)
	if err != nil {
		return Identity{}, fmt.Errorf("auth.test: %w", err)
	}
	return Identity{UserID: resp.UserID, BotID: resp.BotID}, nil
}

// SlackAuthAdapter wraps a real *slack.Client into our narrow authAPI.
type SlackAuthAdapter struct{ Client *slack.Client }

func (a SlackAuthAdapter) AuthTestContext(ctx context.Context) (*authTestResp, error) {
	r, err := a.Client.AuthTestContext(ctx)
	if err != nil {
		return nil, err
	}
	return &authTestResp{UserID: r.UserID, BotID: r.BotID}, nil
}
