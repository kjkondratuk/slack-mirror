package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
)

func TestBuildHitBlocksVerbatim(t *testing.T) {
	h := model.Hit{
		MessageRow: model.MessageRow{
			ChannelID: "C1", TS: "1.0", Text: "<@U9> pls review",
			PostedAt: time.Date(2026, 7, 14, 21, 10, 40, 0, time.UTC),
		},
		ChannelName: "technical",
		AuthorName:  "Rukmini",
	}
	blocks := BuildHitBlocks(h)
	// The verbatim text must appear literally.
	found := false
	for _, b := range blocks {
		s := blockText(b)
		if strings.Contains(s, "<@U9> pls review") {
			found = true
		}
	}
	if !found {
		t.Fatalf("verbatim text not found in blocks")
	}
}

func TestBuildResponseIncludesHeader(t *testing.T) {
	blocks := BuildResponse("drug database", nil, false, "")
	found := false
	for _, b := range blocks {
		s := blockText(b)
		if strings.Contains(s, "drug database") {
			found = true
		}
	}
	if !found {
		t.Fatal("query not in header")
	}
}

func TestBuildResponseIncludesShareButtonWhenEphemeral(t *testing.T) {
	blocks := BuildResponse("q", nil, true, "share:abc123")
	has := false
	for _, b := range blocks {
		if isShareActions(b) {
			has = true
		}
	}
	if !has {
		t.Fatal("expected share_to_channel action block")
	}
}

// Helpers: extract text from any Block variant we care about; recognize the
// share-actions block by its ActionBlock ID.
func blockText(b slack.Block) string {
	switch v := b.(type) {
	case *slack.SectionBlock:
		if v.Text != nil {
			return v.Text.Text
		}
	case *slack.ContextBlock:
		var parts []string
		for _, e := range v.ContextElements.Elements {
			if t, ok := e.(*slack.TextBlockObject); ok {
				parts = append(parts, t.Text)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func isShareActions(b slack.Block) bool {
	if ab, ok := b.(*slack.ActionBlock); ok {
		return ab.BlockID == "share_actions"
	}
	return false
}
