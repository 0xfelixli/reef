package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/provider"
)

func renderHealthBadge(p provider.Snapshot) string {
	switch p.State {
	case provider.StateHealthy:
		return styleOK.Render("● healthy")
	case provider.StateCooldown:
		return styleErr.Render(fmt.Sprintf("◐ cd %ds", p.CooldownSec))
	case provider.StateDegraded:
		return styleWarn.Render("◐ degraded")
	default:
		return styleMuted.Render("○ disabled")
	}
}

func renderHealthPlain(p provider.Snapshot) string {
	switch p.State {
	case provider.StateHealthy:
		return "● healthy"
	case provider.StateCooldown:
		return fmt.Sprintf("◐ cd %ds", p.CooldownSec)
	case provider.StateDegraded:
		return "◐ degraded"
	default:
		return "○ disabled"
	}
}

func renderLatencySignal(ms int64) string {
	if ms <= 0 {
		return styleMuted.Render("▫▫▫  —")
	}
	if ms < 350 {
		return styleOK.Render(fmt.Sprintf("▪▪▪ %dms", ms))
	}
	if ms < 900 {
		return styleWarn.Render(fmt.Sprintf("▪▪▫ %dms", ms))
	}
	return styleErr.Render(fmt.Sprintf("▪▫▫ %dms", ms))
}

func renderLatencyPlain(ms int64) string {
	if ms <= 0 {
		return "▫▫▫ —"
	}
	if ms < 350 {
		return fmt.Sprintf("▪▪▪ %dms", ms)
	}
	if ms < 900 {
		return fmt.Sprintf("▪▪▫ %dms", ms)
	}
	return fmt.Sprintf("▪▫▫ %dms", ms)
}

func renderSparkline(vals []int64) string {
	if len(vals) == 0 {
		return styleMuted.Render("▁▁▁▁▁▁▁▁▁▁▁▁")
	}
	bars := []rune("▁▂▃▄▅▆▇█")
	var maxV int64
	for _, v := range vals {
		if v > maxV {
			maxV = v
		}
	}
	var sb strings.Builder
	for _, v := range vals {
		if maxV == 0 {
			sb.WriteRune(bars[0])
			continue
		}
		idx := int(float64(v) / float64(maxV) * float64(len(bars)-1))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(bars) {
			idx = len(bars) - 1
		}
		sb.WriteRune(bars[idx])
	}
	return styleAccent.Render(sb.String())
}

func shortHome(p string) string {
	if idx := strings.Index(p, "/."); idx > 0 && strings.HasPrefix(p, "/Users/") {
		return "~" + p[idx:]
	}
	return p
}

func fmtTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func fmtBool(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > n-1 {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String() + "…"
}

func padRight(s string, width int) string {
	s = truncate(s, width)
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}
