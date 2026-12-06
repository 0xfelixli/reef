package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/store"
)

func newTrafficCmd(resolveCfgPath func() string, jsonOut *bool) *cobra.Command {
	var (
		limit      int
		agent      string
		providerID string
		model      string
		since      string
		onlyErrors bool
		follow     bool
	)
	cmd := &cobra.Command{
		Use:   "traffic",
		Short: "Show recent requests, or follow live traffic with --follow",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 || limit > 500 {
				return fmt.Errorf("--limit must be between 1 and 500")
			}
			sinceAt, err := parseSince(since, time.Now())
			if err != nil {
				return err
			}
			filter := store.ListFilter{
				Agent:      strings.TrimSpace(agent),
				ProviderID: strings.TrimSpace(providerID),
				Model:      strings.TrimSpace(model),
				OnlyErrors: onlyErrors,
				Since:      sinceAt,
				Limit:      limit,
			}
			if follow {
				return followTraffic(cmd.Context(), resolveCfgPath(), filter, os.Stdout, *jsonOut)
			}
			return listTraffic(filter, os.Stdout, *jsonOut)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum records to show (1-500)")
	cmd.Flags().StringVar(&agent, "agent", "", "only requests from this agent")
	cmd.Flags().StringVar(&providerID, "provider", "", "only requests served by this provider")
	cmd.Flags().StringVar(&model, "model", "", "only requests for this model (requested or resolved)")
	cmd.Flags().StringVar(&since, "since", "", "only requests newer than: today, 90m, 24h, 7d, 2026-12-01, or RFC3339")
	cmd.Flags().BoolVar(&onlyErrors, "errors", false, "only failed requests")
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new requests live from the running daemon (Ctrl+C to stop)")
	return cmd
}

// listTraffic reads the local metrics DB directly, so it also works while the
// daemon is stopped.
func listTraffic(filter store.ListFilter, out io.Writer, asJSON bool) error {
	if _, err := os.Stat(config.DBPath()); err != nil {
		if os.IsNotExist(err) {
			if asJSON {
				return writeTrafficJSON(out, []store.RequestRecord{})
			}
			fmt.Fprintln(out, "No requests recorded yet. Start the gateway with `reef up` and send some traffic.")
			return nil
		}
		return err
	}
	st, err := store.Open(config.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	recs, err := st.ListRecent(context.Background(), filter)
	if err != nil {
		return err
	}
	if asJSON {
		return writeTrafficJSON(out, recs)
	}
	if len(recs) == 0 {
		fmt.Fprintln(out, "No matching requests.")
		return nil
	}
	writeTrafficTable(out, recs)
	return nil
}

func followTraffic(parent context.Context, cfgPath string, filter store.ListFilter, out io.Writer, asJSON bool) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	client := admin.NewClient(cfg.Server.AdminListen, config.ResolveSecret(cfg.Server.AdminToken))
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	ch, err := client.SubscribeEvents(ctx)
	if err != nil {
		return fmt.Errorf("cannot reach the daemon at %s (run `reef up` first): %w", cfg.Server.AdminListen, err)
	}
	if !asJSON {
		fmt.Fprintln(out, "Following live traffic — Ctrl+C to stop.")
	}
	return followEvents(ctx, ch, filter, out, asJSON)
}

// followEvents renders matching request events until the stream closes or the
// context is cancelled.
func followEvents(ctx context.Context, ch <-chan gateway.Event, filter store.ListFilter, out io.Writer, asJSON bool) error {
	enc := json.NewEncoder(out)
	for {
		select {
		case <-ctx.Done():
			return nil
		case evt, ok := <-ch:
			if !ok {
				return nil
			}
			if evt.Type != "request" || evt.Request == nil {
				continue
			}
			if !matchesTrafficFilter(*evt.Request, filter) {
				continue
			}
			if asJSON {
				if err := enc.Encode(evt.Request); err != nil {
					return err
				}
				continue
			}
			fmt.Fprintln(out, formatTrafficRow(*evt.Request))
		}
	}
}

// parseSince accepts relative windows (90m, 24h, 7d), a local date, RFC3339,
// or "today". An empty value means no lower bound.
func parseSince(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if strings.EqualFold(raw, "today") {
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), nil
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("--since cannot be negative")
		}
		return now.Add(-d), nil
	}
	if days, ok := strings.CutSuffix(strings.ToLower(raw), "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n >= 0 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", raw, now.Location()); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q: use today, 90m, 24h, 7d, 2026-12-01, or RFC3339", raw)
}

func matchesTrafficFilter(r store.RequestRecord, f store.ListFilter) bool {
	if f.Agent != "" && r.Agent != f.Agent {
		return false
	}
	if f.ProviderID != "" && r.ProviderID != f.ProviderID {
		return false
	}
	if f.Model != "" && r.RequestedModel != f.Model && r.ResolvedModel != f.Model {
		return false
	}
	if f.OnlyErrors && !isTrafficError(r) {
		return false
	}
	if !f.Since.IsZero() && r.Timestamp.Before(f.Since) {
		return false
	}
	return true
}

func isTrafficError(r store.RequestRecord) bool {
	return r.StatusCode == 0 || r.StatusCode >= 400 || strings.TrimSpace(r.ErrorMsg) != ""
}

func writeTrafficTable(out io.Writer, recs []store.RequestRecord) {
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tSTATUS\tAGENT\tMODEL\tPROVIDER\tTTFT\tLAT\tTOKENS\tCOST\tERROR")
	for _, r := range recs {
		status := "-"
		if r.StatusCode > 0 {
			status = strconv.Itoa(r.StatusCode)
		}
		errText := ""
		if isTrafficError(r) {
			errText = compactCell(r.ErrorMsg, 48)
			if errText == "" {
				errText = "error"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Timestamp.Local().Format("01-02 15:04:05"),
			status,
			emptyCell(r.Agent),
			trafficModelLabel(r),
			emptyCell(r.ProviderID),
			formatMillis(r.TTFTMs),
			formatMillis(r.LatencyMs),
			formatTokens(r.InputTokens, r.OutputTokens),
			formatCost(r.CostUSD),
			errText,
		)
	}
	_ = tw.Flush()
}

// formatTrafficRow is the compact one-line form used by --follow.
func formatTrafficRow(r store.RequestRecord) string {
	status := "-"
	if r.StatusCode > 0 {
		status = strconv.Itoa(r.StatusCode)
	}
	line := fmt.Sprintf("%s %s %s %s %s %s",
		r.Timestamp.Local().Format("15:04:05"),
		status,
		emptyCell(r.Agent),
		trafficModelLabel(r),
		emptyCell(r.ProviderID),
		formatMillis(r.LatencyMs),
	)
	if r.InputTokens > 0 || r.OutputTokens > 0 {
		line += " " + formatTokens(r.InputTokens, r.OutputTokens)
	}
	if r.CostUSD > 0 {
		line += " " + formatCost(r.CostUSD)
	}
	if r.Retries > 0 {
		line += fmt.Sprintf(" retries=%d", r.Retries)
	}
	if errText := compactCell(r.ErrorMsg, 80); errText != "" {
		line += " " + errText
	}
	return line
}

func trafficModelLabel(r store.RequestRecord) string {
	model := emptyCell(r.RequestedModel)
	if r.ResolvedModel != "" && r.ResolvedModel != r.RequestedModel {
		model += " → " + r.ResolvedModel
	}
	return compactCell(model, 44)
}

func writeTrafficJSON(out io.Writer, recs []store.RequestRecord) error {
	if recs == nil {
		recs = []store.RequestRecord{}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(recs)
}

func formatMillis(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	if ms < 1000 {
		return strconv.FormatInt(ms, 10) + "ms"
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

func formatTokens(in, out int64) string {
	if in == 0 && out == 0 {
		return "-"
	}
	return humanCount(in) + "/" + humanCount(out)
}

func humanCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func formatCost(usd float64) string {
	if usd <= 0 {
		return "-"
	}
	return fmt.Sprintf("$%.4f", usd)
}

func emptyCell(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	return compactCell(s, 32)
}

func compactCell(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}
