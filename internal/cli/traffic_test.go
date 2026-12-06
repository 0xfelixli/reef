package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/store"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		raw     string
		want    time.Time
		wantErr bool
	}{
		{raw: "", want: time.Time{}},
		{raw: "today", want: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)},
		{raw: "24h", want: now.Add(-24 * time.Hour)},
		{raw: "90m", want: now.Add(-90 * time.Minute)},
		{raw: "7d", want: now.AddDate(0, 0, -7)},
		{raw: "1d", want: now.AddDate(0, 0, -1)},
		{raw: "2026-12-01", want: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{raw: "2026-12-05T08:30:00Z", want: time.Date(2026, 12, 5, 8, 30, 0, 0, time.UTC)},
		{raw: "yesterday", wantErr: true},
		{raw: "-1h", wantErr: true},
		{raw: "d7", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseSince(tc.raw, now)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseSince(%q) expected error, got %v", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseSince(%q): %v", tc.raw, err)
		}
		if !got.Equal(tc.want) {
			t.Fatalf("parseSince(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestMatchesTrafficFilter(t *testing.T) {
	now := time.Now()
	rec := store.RequestRecord{
		Timestamp:      now,
		Agent:          "codex",
		RequestedModel: "gpt-x",
		ResolvedModel:  "gpt-x-2026",
		ProviderID:     "relay-a",
		StatusCode:     200,
	}
	cases := []struct {
		name   string
		filter store.ListFilter
		want   bool
	}{
		{"empty", store.ListFilter{}, true},
		{"agent match", store.ListFilter{Agent: "codex"}, true},
		{"agent mismatch", store.ListFilter{Agent: "claude"}, false},
		{"provider match", store.ListFilter{ProviderID: "relay-a"}, true},
		{"requested model", store.ListFilter{Model: "gpt-x"}, true},
		{"resolved model", store.ListFilter{Model: "gpt-x-2026"}, true},
		{"model mismatch", store.ListFilter{Model: "other"}, false},
		{"errors only on success", store.ListFilter{OnlyErrors: true}, false},
		{"since before record", store.ListFilter{Since: now.Add(-time.Minute)}, true},
		{"since after record", store.ListFilter{Since: now.Add(time.Minute)}, false},
	}
	for _, tc := range cases {
		if got := matchesTrafficFilter(rec, tc.filter); got != tc.want {
			t.Fatalf("%s: matchesTrafficFilter() = %v, want %v", tc.name, got, tc.want)
		}
	}

	failed := rec
	failed.StatusCode = 502
	failed.ErrorMsg = "upstream 502"
	if !matchesTrafficFilter(failed, store.ListFilter{OnlyErrors: true}) {
		t.Fatal("expected failed request to match OnlyErrors")
	}
}

func TestWriteTrafficTable(t *testing.T) {
	recs := []store.RequestRecord{
		{
			Timestamp:      time.Date(2026, 12, 6, 12, 30, 1, 0, time.Local),
			Agent:          "codex",
			RequestedModel: "gpt-x",
			ResolvedModel:  "gpt-x-2026",
			ProviderID:     "relay-a",
			StatusCode:     200,
			TTFTMs:         320,
			LatencyMs:      1400,
			InputTokens:    1200,
			OutputTokens:   300,
			CostUSD:        0.0123,
		},
		{
			Timestamp:      time.Date(2026, 12, 6, 12, 31, 0, 0, time.Local),
			Agent:          "claude",
			RequestedModel: "claude-x",
			ProviderID:     "relay-b",
			StatusCode:     502,
			ErrorMsg:       "upstream\n  exploded",
		},
	}
	var buf bytes.Buffer
	writeTrafficTable(&buf, recs)
	out := buf.String()
	for _, want := range []string{
		"TIME", "STATUS", "AGENT", "MODEL", "PROVIDER", "COST", "ERROR",
		"12:30:01", "200", "codex", "gpt-x → gpt-x-2026", "relay-a",
		"320ms", "1.4s", "1.2k/300", "$0.0123",
		"502", "claude", "upstream exploded",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("table missing %q:\n%s", want, out)
		}
	}
}

func TestWriteTrafficJSONEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := writeTrafficJSON(&buf, nil); err != nil {
		t.Fatalf("writeTrafficJSON: %v", err)
	}
	var got []store.RequestRecord
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("expected empty array, got %v", got)
	}
}

func TestFollowEventsFiltersAndRenders(t *testing.T) {
	ch := make(chan gateway.Event, 3)
	ch <- gateway.Event{Type: "config"}
	ch <- gateway.Event{Type: "request", Request: &store.RequestRecord{
		Timestamp: time.Now(), Agent: "codex", RequestedModel: "gpt-x",
		ProviderID: "relay-a", StatusCode: 200, LatencyMs: 900, InputTokens: 10, OutputTokens: 5,
	}}
	ch <- gateway.Event{Type: "request", Request: &store.RequestRecord{
		Timestamp: time.Now(), Agent: "claude", RequestedModel: "claude-x", StatusCode: 200,
	}}
	close(ch)

	var buf bytes.Buffer
	err := followEvents(context.Background(), ch, store.ListFilter{Agent: "codex"}, &buf, false)
	if err != nil {
		t.Fatalf("followEvents: %v", err)
	}
	out := buf.String()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("expected exactly one rendered request, got:\n%s", out)
	}
	if !strings.Contains(out, "codex") || !strings.Contains(out, "gpt-x") {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if strings.Contains(out, "claude-x") {
		t.Fatalf("filtered request leaked into output:\n%s", out)
	}
}

func TestFollowEventsJSONStream(t *testing.T) {
	ch := make(chan gateway.Event, 1)
	ch <- gateway.Event{Type: "request", Request: &store.RequestRecord{
		Timestamp: time.Now(), Agent: "codex", RequestedModel: "gpt-x", StatusCode: 200,
	}}
	close(ch)

	var buf bytes.Buffer
	if err := followEvents(context.Background(), ch, store.ListFilter{}, &buf, true); err != nil {
		t.Fatalf("followEvents: %v", err)
	}
	var rec store.RequestRecord
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("decode streamed JSON: %v", err)
	}
	if rec.Agent != "codex" || rec.RequestedModel != "gpt-x" {
		t.Fatalf("unexpected record: %+v", rec)
	}
}
