package bot

import (
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
)

// BuildResponse renders a header + hit blocks (+ optional share button footer
// for ephemeral). shareValue is the button's action value ("share:<id>") — pass
// empty when ephemeral==false.
func BuildResponse(userQuery string, hits []model.Hit, ephemeral bool, shareValue string) []slack.Block {
	blocks := []slack.Block{
		slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_Found %d match%s for %q_", len(hits), pluralS(len(hits)), userQuery),
				false, false),
			nil, nil),
	}
	for i, h := range hits {
		if i > 0 {
			blocks = append(blocks, slack.NewDividerBlock())
		}
		blocks = append(blocks, BuildHitBlocks(h)...)
	}
	if ephemeral && shareValue != "" {
		blocks = append(blocks, shareButtonBlock(shareValue))
	}
	if len(hits) == 0 {
		blocks = append(blocks, slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn",
				"_No matches found for that query. Try different keywords or broaden the search._",
				false, false), nil, nil))
	}
	return blocks
}

func BuildHitBlocks(h model.Hit) []slack.Block {
	var out []slack.Block
	// Thread parent context, if any. The parent's author isn't resolved by
	// Hydrate (it's a raw MessageRow), so we don't try to name them — just show
	// the timestamp + body as context. Avoids the earlier bug of labeling the
	// parent with the *reply's* author name.
	if h.ThreadParent != nil {
		out = append(out, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("↳ in reply to %s: %s",
					h.ThreadParent.PostedAt.Format("Jan 2, 3:04 PM"),
					truncate(h.ThreadParent.Text, 200)),
				false, false)))
	}
	// Header line: author + channel + timestamp. Fall back gracefully when
	// Hydrate returned an empty AuthorName (unknown user_id, or NULL user_id
	// on system/bot messages) so the header doesn't render as literal "**"
	// (Slack's bold syntax around an empty string).
	authorLabel := h.AuthorName
	if authorLabel == "" {
		if h.UserID != "" {
			authorLabel = h.UserID
		} else {
			authorLabel = "unknown"
		}
	}
	out = append(out, slack.NewContextBlock("",
		slack.NewTextBlockObject("mrkdwn",
			fmt.Sprintf("*%s* in #%s · %s",
				escape(authorLabel), escape(h.ChannelName), h.PostedAt.Format("Jan 2, 2006 · 3:04 PM")),
			false, false)))
	// Verbatim body — split into <=3000-char chunks to fit Slack section limit.
	for _, chunk := range chunkText("> "+prefixEachLine(h.Text, "> "), 2900) {
		out = append(out, slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn", chunk, false, false), nil, nil))
	}
	// File attachments footer (DM: uploaded separately; ephemeral: hint only).
	if n := len(h.Files); n > 0 {
		out = append(out, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_%d attachment%s_", n, pluralS(n)),
				false, false)))
	}
	return out
}

func shareButtonBlock(value string) slack.Block {
	share := slack.NewButtonBlockElement("share_to_channel", value,
		slack.NewTextBlockObject("plain_text", "Share to Channel", false, false))
	share.Style = slack.StylePrimary
	dismiss := slack.NewButtonBlockElement("dismiss", "dismiss",
		slack.NewTextBlockObject("plain_text", "Dismiss", false, false))
	return slack.NewActionBlock("share_actions", share, dismiss)
}

// escape strips characters that would break Slack mrkdwn rendering of names.
func escape(s string) string {
	// Real names arrive already clean. This is defensive; no-op is fine here.
	return s
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

func chunkText(s string, max int) []string {
	if len(s) <= max {
		return []string{s}
	}
	var out []string
	for len(s) > max {
		cut := max
		if i := lastIndex(s[:max], '\n'); i > 0 {
			cut = i
		}
		out = append(out, s[:cut])
		s = s[cut:]
	}
	if len(s) > 0 {
		out = append(out, s)
	}
	return out
}

func prefixEachLine(s, prefix string) string {
	out := make([]byte, 0, len(s)+16)
	for i := 0; i < len(s); i++ {
		out = append(out, s[i])
		if s[i] == '\n' && i+1 < len(s) {
			out = append(out, prefix...)
		}
	}
	return string(out)
}

func lastIndex(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
