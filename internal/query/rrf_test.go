package query

import (
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestRRFDedupsAndFuses(t *testing.T) {
	a := []model.RankedHit{{ChannelID: "C1", TS: "1.0"}, {ChannelID: "C1", TS: "2.0"}}
	b := []model.RankedHit{{ChannelID: "C1", TS: "2.0"}, {ChannelID: "C1", TS: "3.0"}}
	fused := ReciprocalRankFusion([][]model.RankedHit{a, b}, 60)
	if len(fused) != 3 {
		t.Fatalf("expected 3 unique, got %d", len(fused))
	}
	// TS 2.0 appears in both lists, so it should rank first after fusion.
	if fused[0].TS != "2.0" {
		t.Fatalf("expected 2.0 top; got %+v", fused)
	}
}
