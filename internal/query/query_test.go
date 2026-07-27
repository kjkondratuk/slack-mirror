package query

import (
	"context"
	"testing"
	"time"
)

func TestParsePlanBasic(t *testing.T) {
	p, err := ParsePlan(`{"semantic_query":"drug database","author":"Caleb"}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.SemanticQuery != "drug database" {
		t.Errorf("semantic: %q", p.SemanticQuery)
	}
	if p.Author != "Caleb" {
		t.Errorf("author: %q", p.Author)
	}
}

func TestParsePlanDates(t *testing.T) {
	p, err := ParsePlan(`{"semantic_query":"x","after":"2026-06-01","before":"2026-06-30"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !p.After.Equal(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after: %v", p.After)
	}
	if !p.Before.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("before: %v", p.Before)
	}
}

func TestParsePlanFallbackOnInvalidJSON(t *testing.T) {
	_, err := ParsePlan(`not json`)
	if err == nil {
		t.Fatal("expected error")
	}
	_ = context.Background()
}
