package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func (m *Model) handleTrafficKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "up", "k":
		if m.trafficCursor > 0 {
			m.trafficCursor--
		}
	case "down", "j":
		if m.trafficCursor < len(m.traffic)-1 {
			m.trafficCursor++
		}
	case "g":
		m.trafficCursor = 0
	case "G":
		if len(m.traffic) > 0 {
			m.trafficCursor = len(m.traffic) - 1
		}
	case "esc":
		m.trafficDetail = false
	case "enter", " ":
		m.trafficDetail = !m.trafficDetail
	case "e":
		m.onlyErrors = !m.onlyErrors
		m.trafficCursor = 0
		if m.onlyErrors {
			m.setToast("Filter: errors only", false)
		} else {
			m.setToast("Filter: all requests", false)
		}
		return m, m.fetchStateCmd()
	}
	return m, nil
}

func (m *Model) renderTraffic() string {
	w := max(80, m.width-2)
	filterLabel := "all"
	if m.onlyErrors {
		filterLabel = "errors only"
	}
	var lines []string
	lines = append(lines, styleTitle.Render("Live traffic")+styleMuted.Render("  filter="+filterLabel))
	header := fmt.Sprintf("  %s %s %s %s %4s %6s %7s %8s %8s",
		padRight("TIME", 8), padRight("AGENT", 11), padRight("MODEL", 20), padRight("PROVIDER", 14),
		"CODE", "TTFT", "TOTAL", "TOKENS", "COST")
	lines = append(lines, styleMuted.Render(header))

	maxRows := max(8, m.height-14)
	if m.trafficDetail {
		maxRows = max(5, maxRows-9)
	}
	start := 0
	if m.trafficCursor >= maxRows {
		start = m.trafficCursor - maxRows + 1
	}
	end := min(len(m.traffic), start+maxRows)
	for i := start; i < end; i++ {
		r := m.traffic[i]
		tok := fmtTokens(r.InputTokens + r.OutputTokens)
		row := fmt.Sprintf("  %s %s %s %s %4d %5dms %6dms %8s $%7.4f",
			r.Timestamp.Format("15:04:05"), padRight(r.Agent, 11), padRight(r.RequestedModel, 20),
			padRight(r.ProviderID, 14), r.StatusCode, r.TTFTMs, r.LatencyMs, tok, r.CostUSD)
		if i == m.trafficCursor {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else if r.StatusCode >= 400 || r.StatusCode == 0 {
			lines = append(lines, styleErr.Render(row))
		} else {
			lines = append(lines, row)
		}
	}
	if len(m.traffic) == 0 {
		lines = append(lines, styleMuted.Render("  No requests recorded yet."))
	}
	listBox := styleCardFocus.Width(w - 2).Render(strings.Join(lines, "\n"))

	if m.trafficDetail && len(m.traffic) > 0 && m.trafficCursor < len(m.traffic) {
		r := m.traffic[m.trafficCursor]
		trace := r.FailoverTrace
		if trace == "" {
			trace = "direct (no retries)"
		}
		errMsg := r.ErrorMsg
		if errMsg == "" {
			errMsg = "none"
		}
		resolved := r.ResolvedModel
		if resolved == "" {
			resolved = r.RequestedModel
		}
		routeLine := fmt.Sprintf("%s  →  %s/%s", r.RequestedModel, r.ProviderID, resolved)
		if r.ProviderID == "" {
			routeLine = r.RequestedModel
		}
		var detailLines []string
		detailLines = append(detailLines,
			fmt.Sprintf("Request #%d  [%s]  agent=%s  status=%d  stream=%v  retries=%d",
				r.ID, r.Protocol, r.Agent, r.StatusCode, r.Stream, r.Retries),
			fmt.Sprintf("Route    : %s", routeLine),
			fmt.Sprintf("Tokens   : %d in / %d out / %d cache_read / %d cache_write  ($%.5f)",
				r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.CostUSD),
			fmt.Sprintf("Failover : %s", trace),
			fmt.Sprintf("Error    : %s", truncate(errMsg, max(30, w-16))),
		)
		if r.RequestPreview != "" {
			clean := strings.ReplaceAll(strings.TrimSpace(r.RequestPreview), "\n", " ")
			detailLines = append(detailLines, styleMuted.Render("Req Body : ")+styleSub.Render(truncate(clean, max(30, w-16))))
		}
		if r.ResponsePreview != "" {
			clean := strings.ReplaceAll(strings.TrimSpace(r.ResponsePreview), "\n", " ")
			detailLines = append(detailLines, styleMuted.Render("Res Body : ")+styleSub.Render(truncate(clean, max(30, w-16))))
		}
		detail := styleCard.Width(w - 2).Render(strings.Join(detailLines, "\n"))
		return lipgloss.JoinVertical(lipgloss.Left, listBox, detail)
	}
	return listBox
}
