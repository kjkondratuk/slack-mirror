package bot

import (
	"context"
	"errors"
	"testing"
)

type stubAuthTest struct {
	userID string
	botID  string
	err    error
}

func (s stubAuthTest) AuthTestContext(ctx context.Context) (*authTestResp, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &authTestResp{UserID: s.userID, BotID: s.botID}, nil
}

func TestResolveIdentity(t *testing.T) {
	id, err := ResolveIdentity(context.Background(), stubAuthTest{userID: "UBOT", botID: "B1"})
	if err != nil {
		t.Fatal(err)
	}
	if id.UserID != "UBOT" || id.BotID != "B1" {
		t.Fatalf("got %+v", id)
	}
}

func TestResolveIdentityErrorPropagates(t *testing.T) {
	_, err := ResolveIdentity(context.Background(), stubAuthTest{err: errors.New("boom")})
	if err == nil {
		t.Fatal("expected error")
	}
}
