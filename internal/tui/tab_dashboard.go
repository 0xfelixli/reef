package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/admin"
)

func (m *Model) handleDashboardKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "w":
		switch m.window {
		case "today":
			m.window = "24h"
		case "24h":
			m.window = "7d"
		default:
			m.window = "today"
		}
		m.setToast("Window: "+m.window, false)
		return m, m.fetchStateCmd()
	case "m":
		nextMode := "manual"
		if m.status != nil && m.status.RouteMode == "manual" {
			nextMode = "auto"
		}
		return m, m.patchSettingsCmd(admin.SettingsPatch{RouteMode: &nextMode}, "Route mode → "+strings.ToUpper(nextMode))
	case "c":
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.ClearCooldown(ctx, "*"); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: "Cleared all provider cooldowns"}
		}
	case "t":
		m.setToast("Probing enabled providers…", false)
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			res, err := m.client.ProbeProvider(ctx, "*")
			if err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			okCount := 0
			for _, r := range res {
				if r.Error == "" {
					okCount++
				}
			}
			return actionDoneMsg{toast: fmt.Sprintf("Probed %d providers (%d healthy)", len(res), okCount)}
		}
	}
	return m, nil
}

func (m *Model) renderDashboard() string {
	w := max(80, m.width-2)
	cardW := (w - 8) / 4

	var reqs, errs, inTok, outTok, cacheTok int64
	var cost, avgTTFT float64
	var buckets []int64
	if m.stats != nil {
		reqs = m.stats.Requests
		errs = m.stats.Errors
		inTok = m.stats.InputTokens
		outTok = m.stats.OutputTokens
		cacheTok = m.stats.CacheReadTokens + m.stats.CacheWriteTokens
		cost = m.stats.TotalCostUSD
		avgTTFT = m.stats.AvgTTFTMs
		buckets = m.stats.RecentBuckets
	}
	errRate := 0.0
	if reqs > 0 {
		errRate = float64(errs) * 100 / float64(reqs)
	}
	active := int64(0)
	if m.status != nil {
		active = m.status.ActiveRequests
	}

	c1 := styleCard.Width(cardW).Render(
		styleMuted.Render(fmt.Sprintf("Requests (%s)", m.window)) + "\n" +
			styleTitle.Render(fmt.Sprintf("%d", reqs)) + styleMuted.Render(fmt.Sprintf("  %d active", active)),
	)
	c2 := styleCard.Width(cardW).Render(
		styleMuted.Render("Tokens (in / out)") + "\n" +
			styleTitle.Render(fmt.Sprintf("%s / %s", fmtTokens(inTok), fmtTokens(outTok))) +
			styleMuted.Render(fmt.Sprintf("  %s cache", fmtTokens(cacheTok))),
	)
	budgetNote := ""
	if m.status != nil && m.status.Budget.DailyLimitUSD > 0 {
		budgetNote = fmt.Sprintf(" / $%.0f", m.status.Budget.DailyLimitUSD)
	}
	costStyle := styleTitle
	if m.status != nil && m.status.Budget.DailyWarnUSD > 0 && cost >= m.status.Budget.DailyWarnUSD {
		costStyle = styleWarn
	}
	c3 := styleCard.Width(cardW).Render(
		styleMuted.Render("Estimated cost") + "\n" +
			costStyle.Render(fmt.Sprintf("$%.4f", cost)) + styleMuted.Render(budgetNote),
	)
	ttftStyle := styleOK
	if errRate > 5 {
		ttftStyle = styleErr
	}
	c4 := styleCard.Width(cardW).Render(
		styleMuted.Render("Avg TTFT / Err") + "\n" +
			ttftStyle.Render(fmt.Sprintf("%.0fms", avgTTFT)) + styleMuted.Render(fmt.Sprintf("  %.1f%%", errRate)),
	)
	topRow := lipgloss.JoinHorizontal(lipgloss.Top, c1, " ", c2, " ", c3, " ", c4)

	spark := renderSparkline(buckets)
	proxyStr := "direct"
	if m.status != nil && m.status.Proxy != "" {
		proxyStr = m.status.Proxy
	}
	adminURL := "http://127.0.0.1:8318"
	if m.status != nil && m.status.AdminListen != "" {
		adminURL = "http://" + m.status.AdminListen
	}
	midBar := styleCard.Width(w - 2).Render(
		styleTitle.Render("Activity (2h) ") + spark + "    " +
			styleMuted.Render("Proxy: ") + styleSub.Render(proxyStr) + "    " +
			styleMuted.Render("WebUI: "+adminURL),
	)

	leftW := (w - 4) / 2
	rightW := w - leftW - 4

	var provLines []string
	provLines = append(provLines, styleTitle.Render("Providers"))
	for _, p := range m.providers {
		badge := renderHealthBadge(p)
		sig := renderLatencySignal(p.LastTTFTMs)
		provLines = append(provLines, fmt.Sprintf("%s %s %s  %s", padRight(p.ID, 18), padRight(p.Type, 14), badge, sig))
	}
	if len(m.providers) == 0 {
		provLines = append(provLines, styleMuted.Render("No providers configured. Press 2 then 'a' to add."))
	}
	leftBox := styleCard.Width(leftW).Render(strings.Join(provLines, "\n"))

	var rightLines []string
	rightLines = append(rightLines, styleTitle.Render("Synced agents"))
	for _, a := range m.agents {
		dot := styleMuted.Render("○")
		info := styleMuted.Render("not synced")
		if a.Connected {
			dot = styleOK.Render("●")
			info = styleSub.Render(truncate(a.CurrentModel, 24))
		}
		rightLines = append(rightLines, fmt.Sprintf("%s %s %s", dot, padRight(a.Name, 13), info))
	}
	rightLines = append(rightLines, "", styleTitle.Render("Recent traffic"))
	if len(m.traffic) == 0 {
		rightLines = append(rightLines, styleMuted.Render("No requests yet. Press 3 to sync an agent."))
	}
	for i, r := range m.traffic {
		if i >= 4 {
			break
		}
		stStyle := styleOK
		if r.StatusCode >= 400 || r.StatusCode == 0 {
			stStyle = styleErr
		}
		rightLines = append(rightLines, fmt.Sprintf("%s %s %s %s %4dms",
			styleMuted.Render(r.Timestamp.Format("15:04:05")), padRight(r.Agent, 10), padRight(r.RequestedModel, 18),
			stStyle.Render(fmt.Sprintf("%3d", r.StatusCode)), r.LatencyMs))
	}
	rightBox := styleCard.Width(rightW).Render(strings.Join(rightLines, "\n"))

	bottomRow := lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox)
	return lipgloss.JoinVertical(lipgloss.Left, topRow, midBar, bottomRow)
}
