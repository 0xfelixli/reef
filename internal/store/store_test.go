package store

import (
	"context"
	"testing"
	"time"
)

func TestStoreRecordAndStats(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	err = st.RecordRequest(ctx, &RequestRecord{
		Agent:          "claude-code",
		Protocol:       "anthropic",
		RequestedModel: "claude-sonnet-4-6",
		ResolvedModel:  "claude-sonnet-4-6",
		ProviderID:     "anthropic-main",
		StatusCode:     200,
		Stream:         true,
		TTFTMs:         320,
		LatencyMs:      1400,
		InputTokens:    10000,
		OutputTokens:   2000,
	})
	if err != nil {
		t.Fatalf("record 1: %v", err)
	}
	err = st.RecordRequest(ctx, &RequestRecord{
		Agent:          "codex",
		Protocol:       "openai",
		RequestedModel: "gpt-4.1",
		ResolvedModel:  "gpt-4.1",
		ProviderID:     "openai-main",
		StatusCode:     500,
		LatencyMs:      500,
		ErrorMsg:       "upstream 500",
	})
	if err != nil {
		t.Fatalf("record 2: %v", err)
	}

	recs, err := st.ListRecent(ctx, ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 records, got %d", len(recs))
	}

	errsOnly, err := st.ListRecent(ctx, ListFilter{OnlyErrors: true, Limit: 10})
	if err != nil || len(errsOnly) != 1 {
		t.Fatalf("expected 1 error record, got %d (err=%v)", len(errsOnly), err)
	}

	sum, err := st.StatsSummary(ctx, time.Now().Add(-1*time.Hour))
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if sum.Requests != 2 || sum.Errors != 1 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if sum.TotalCostUSD <= 0 {
		t.Fatalf("expected positive estimated cost, got %f", sum.TotalCostUSD)
	}
}

func TestListRecentSinceFiltersByTimestamp(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, rec := range []*RequestRecord{
		{Timestamp: old, Agent: "codex", RequestedModel: "m-old", ProviderID: "p", StatusCode: 200},
		{Timestamp: now, Agent: "codex", RequestedModel: "m-new", ProviderID: "p", StatusCode: 200},
	} {
		if err := st.RecordRequest(ctx, rec); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	all, err := st.ListRecent(ctx, ListFilter{Limit: 10})
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 records, got %d (err=%v)", len(all), err)
	}
	recent, err := st.ListRecent(ctx, ListFilter{Since: now.Add(-24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatalf("list since: %v", err)
	}
	if len(recent) != 1 || recent[0].RequestedModel != "m-new" {
		t.Fatalf("expected only m-new, got %+v", recent)
	}
}
