package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type RequestRecord struct {
	ID               int64     `json:"id"`
	Timestamp        time.Time `json:"timestamp"`
	Agent            string    `json:"agent"`
	Protocol         string    `json:"protocol"`
	RequestedModel   string    `json:"requested_model"`
	ResolvedModel    string    `json:"resolved_model"`
	ProviderID       string    `json:"provider_id"`
	StatusCode       int       `json:"status_code"`
	Stream           bool      `json:"stream"`
	TTFTMs           int64     `json:"ttft_ms"`
	LatencyMs        int64     `json:"latency_ms"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	Retries          int       `json:"retries"`
	ErrorMsg         string    `json:"error_msg,omitempty"`
	FailoverTrace    string    `json:"failover_trace,omitempty"`
	RequestPreview   string    `json:"request_preview,omitempty"`
	ResponsePreview  string    `json:"response_preview,omitempty"`
}

type ListFilter struct {
	Agent      string
	ProviderID string
	Model      string
	OnlyErrors bool
	Since      time.Time
	Limit      int
}

type GroupStat struct {
	Key          string  `json:"key"`
	Requests     int64   `json:"requests"`
	Errors       int64   `json:"errors"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheTokens  int64   `json:"cache_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	AvgTTFTMs    float64 `json:"avg_ttft_ms"`
}

type StatsSummary struct {
	Since            time.Time   `json:"since"`
	Requests         int64       `json:"requests"`
	Errors           int64       `json:"errors"`
	InputTokens      int64       `json:"input_tokens"`
	OutputTokens     int64       `json:"output_tokens"`
	CacheReadTokens  int64       `json:"cache_read_tokens"`
	CacheWriteTokens int64       `json:"cache_write_tokens"`
	TotalCostUSD     float64     `json:"total_cost_usd"`
	AvgTTFTMs        float64     `json:"avg_ttft_ms"`
	AvgLatencyMs     float64     `json:"avg_latency_ms"`
	ByAgent          []GroupStat `json:"by_agent"`
	ByProvider       []GroupStat `json:"by_provider"`
	ByModel          []GroupStat `json:"by_model"`
	RecentBuckets    []int64     `json:"recent_buckets"` // last 24 5-min request counts for sparkline
}

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(1) // SQLite single-writer friendly
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS requests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	agent TEXT NOT NULL DEFAULT 'unknown',
	protocol TEXT NOT NULL DEFAULT 'openai',
	requested_model TEXT NOT NULL DEFAULT '',
	resolved_model TEXT NOT NULL DEFAULT '',
	provider_id TEXT NOT NULL DEFAULT '',
	status_code INTEGER NOT NULL DEFAULT 0,
	stream INTEGER NOT NULL DEFAULT 0,
	ttft_ms INTEGER NOT NULL DEFAULT 0,
	latency_ms INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd REAL NOT NULL DEFAULT 0,
	retries INTEGER NOT NULL DEFAULT 0,
	error_msg TEXT NOT NULL DEFAULT '',
	failover_trace TEXT NOT NULL DEFAULT '',
	request_preview TEXT NOT NULL DEFAULT '',
	response_preview TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_requests_ts ON requests(ts_ms DESC);
CREATE INDEX IF NOT EXISTS idx_requests_agent ON requests(agent);
CREATE INDEX IF NOT EXISTS idx_requests_provider ON requests(provider_id);
`
	_, err := s.db.Exec(schema)
	return err
}

func (s *Store) RecordRequest(ctx context.Context, r *RequestRecord) error {
	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now()
	}
	if r.CostUSD == 0 && (r.InputTokens > 0 || r.OutputTokens > 0 || r.CacheReadTokens > 0 || r.CacheWriteTokens > 0) {
		model := r.ResolvedModel
		if model == "" {
			model = r.RequestedModel
		}
		r.CostUSD = EstimateCost(model, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens)
	}
	streamInt := 0
	if r.Stream {
		streamInt = 1
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO requests (
	ts_ms, agent, protocol, requested_model, resolved_model, provider_id,
	status_code, stream, ttft_ms, latency_ms,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
	cost_usd, retries, error_msg, failover_trace, request_preview, response_preview
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		r.Timestamp.UnixMilli(), r.Agent, r.Protocol, r.RequestedModel, r.ResolvedModel, r.ProviderID,
		r.StatusCode, streamInt, r.TTFTMs, r.LatencyMs,
		r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens,
		r.CostUSD, r.Retries, r.ErrorMsg, r.FailoverTrace, r.RequestPreview, r.ResponsePreview,
	)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		r.ID = id
	}
	return nil
}

func (s *Store) ListRecent(ctx context.Context, f ListFilter) ([]RequestRecord, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var where []string
	var args []any
	if f.Agent != "" {
		where = append(where, "agent = ?")
		args = append(args, f.Agent)
	}
	if f.ProviderID != "" {
		where = append(where, "provider_id = ?")
		args = append(args, f.ProviderID)
	}
	if f.Model != "" {
		where = append(where, "(requested_model = ? OR resolved_model = ?)")
		args = append(args, f.Model, f.Model)
	}
	if f.OnlyErrors {
		where = append(where, "(status_code >= 400 OR status_code = 0 OR error_msg != '')")
	}
	if !f.Since.IsZero() {
		where = append(where, "ts_ms >= ?")
		args = append(args, f.Since.UnixMilli())
	}

	q := `SELECT id, ts_ms, agent, protocol, requested_model, resolved_model, provider_id,
		status_code, stream, ttft_ms, latency_ms,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		cost_usd, retries, error_msg, failover_trace, request_preview, response_preview
		FROM requests`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY ts_ms DESC, id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RequestRecord
	for rows.Next() {
		var r RequestRecord
		var tsMs int64
		var streamInt int
		if err := rows.Scan(
			&r.ID, &tsMs, &r.Agent, &r.Protocol, &r.RequestedModel, &r.ResolvedModel, &r.ProviderID,
			&r.StatusCode, &streamInt, &r.TTFTMs, &r.LatencyMs,
			&r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens,
			&r.CostUSD, &r.Retries, &r.ErrorMsg, &r.FailoverTrace, &r.RequestPreview, &r.ResponsePreview,
		); err != nil {
			return nil, err
		}
		r.Timestamp = time.UnixMilli(tsMs)
		r.Stream = streamInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) TodayCost(ctx context.Context) (float64, error) {
	now := time.Now()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var total sql.NullFloat64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(SUM(cost_usd), 0) FROM requests WHERE ts_ms >= ?", startOfDay.UnixMilli()).Scan(&total)
	if err != nil {
		return 0, err
	}
	return total.Float64, nil
}

func (s *Store) StatsSummary(ctx context.Context, since time.Time) (*StatsSummary, error) {
	sum := &StatsSummary{Since: since}
	sinceMs := since.UnixMilli()

	err := s.db.QueryRowContext(ctx, `
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN status_code >= 400 OR status_code = 0 OR error_msg != '' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_tokens), 0),
	COALESCE(SUM(cost_usd), 0),
	COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms END), 0),
	COALESCE(AVG(CASE WHEN latency_ms > 0 THEN latency_ms END), 0)
FROM requests WHERE ts_ms >= ?`, sinceMs).Scan(
		&sum.Requests, &sum.Errors,
		&sum.InputTokens, &sum.OutputTokens, &sum.CacheReadTokens, &sum.CacheWriteTokens,
		&sum.TotalCostUSD, &sum.AvgTTFTMs, &sum.AvgLatencyMs,
	)
	if err != nil {
		return nil, err
	}

	var errGroup error
	if sum.ByAgent, errGroup = s.groupStats(ctx, "agent", sinceMs); errGroup != nil {
		return nil, errGroup
	}
	if sum.ByProvider, errGroup = s.groupStats(ctx, "provider_id", sinceMs); errGroup != nil {
		return nil, errGroup
	}
	if sum.ByModel, errGroup = s.groupStats(ctx, "requested_model", sinceMs); errGroup != nil {
		return nil, errGroup
	}
	sum.RecentBuckets, _ = s.recentSparkline(ctx, 24, 5*time.Minute)
	return sum, nil
}

func (s *Store) groupStats(ctx context.Context, col string, sinceMs int64) ([]GroupStat, error) {
	column, ok := groupColumn(col)
	if !ok {
		return nil, fmt.Errorf("unsupported stats group %q", col)
	}
	q := fmt.Sprintf(`
SELECT
	%s,
	COUNT(*),
	COALESCE(SUM(CASE WHEN status_code >= 400 OR status_code = 0 OR error_msg != '' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(SUM(cache_read_tokens + cache_write_tokens), 0),
	COALESCE(SUM(cost_usd), 0),
	COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms END), 0)
FROM requests
WHERE ts_ms >= ?
GROUP BY %s
ORDER BY SUM(cost_usd) DESC, COUNT(*) DESC
LIMIT 20`, column, column)

	rows, err := s.db.QueryContext(ctx, q, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupStat
	for rows.Next() {
		var g GroupStat
		if err := rows.Scan(&g.Key, &g.Requests, &g.Errors, &g.InputTokens, &g.OutputTokens, &g.CacheTokens, &g.CostUSD, &g.AvgTTFTMs); err != nil {
			return nil, err
		}
		if g.Key == "" {
			g.Key = "(none)"
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func groupColumn(name string) (string, bool) {
	switch name {
	case "agent":
		return "agent", true
	case "provider_id":
		return "provider_id", true
	case "requested_model":
		return "requested_model", true
	default:
		return "", false
	}
}

func (s *Store) recentSparkline(ctx context.Context, buckets int, step time.Duration) ([]int64, error) {
	now := time.Now()
	start := now.Add(-time.Duration(buckets) * step)
	res := make([]int64, buckets)
	rows, err := s.db.QueryContext(ctx, "SELECT ts_ms FROM requests WHERE ts_ms >= ?", start.UnixMilli())
	if err != nil {
		return res, err
	}
	defer rows.Close()
	startMs := start.UnixMilli()
	stepMs := step.Milliseconds()
	for rows.Next() {
		var tsMs int64
		if err := rows.Scan(&tsMs); err != nil {
			continue
		}
		idx := int((tsMs - startMs) / stepMs)
		if idx >= 0 && idx < buckets {
			res[idx]++
		}
	}
	return res, nil
}

func (s *Store) PruneOlderThan(ctx context.Context, days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	cutoff := time.Now().AddDate(0, 0, -days).UnixMilli()
	res, err := s.db.ExecContext(ctx, "DELETE FROM requests WHERE ts_ms < ?", cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
