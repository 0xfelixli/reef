package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/config"
)

func (m *Model) handleProvidersKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "up", "k":
		if m.provCursor > 0 {
			m.provCursor--
		}
	case "down", "j":
		if m.provCursor < len(m.providers)-1 {
			m.provCursor++
		}
	case "g":
		m.provCursor = 0
	case "G":
		if len(m.providers) > 0 {
			m.provCursor = len(m.providers) - 1
		}
	case " ":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		next := !p.Enabled
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.ToggleProvider(ctx, p.ID, &next); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			state := "disabled"
			if next {
				state = "enabled"
			}
			return actionDoneMsg{toast: fmt.Sprintf("%s %s", p.ID, state)}
		}
	case "t":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		m.setToast("Probing "+p.ID+"…", false)
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			res, err := m.client.ProbeProvider(ctx, p.ID)
			if err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			if len(res) > 0 && res[0].Error != "" {
				return actionDoneMsg{toast: fmt.Sprintf("%s failed: %s", p.ID, res[0].Error), isErr: true}
			}
			if len(res) > 0 {
				return actionDoneMsg{toast: fmt.Sprintf("%s healthy (%dms)", p.ID, res[0].TTFTMs)}
			}
			return actionDoneMsg{toast: p.ID + " probed"}
		}
	case "T":
		m.setToast("Probing all enabled providers…", false)
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			res, err := m.client.ProbeProvider(ctx, "*")
			if err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: fmt.Sprintf("Probed %d providers", len(res))}
		}
	case "c":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.ClearCooldown(ctx, p.ID); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: "Cleared cooldown for " + p.ID}
		}
	case "K":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.AdjustPriority(ctx, p.ID, -1); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: p.ID + " priority raised"}
		}
	case "J":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.AdjustPriority(ctx, p.ID, +1); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: p.ID + " priority lowered"}
		}
	case "a":
		var cmd tea.Cmd
		m.form, cmd = newProviderForm(nil)
		return m, cmd
	case "e", "enter":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		var cmd tea.Cmd
		m.form, cmd = newProviderForm(&p)
		return m, cmd
	case "f":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		var cmd tea.Cmd
		m.form, cmd = newProviderForm(&p)
		return m, tea.Batch(cmd, m.fetchDraftModelsCmd())
	case "d":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.provCursor]
		if m.confirmDelID != p.ID || time.Now().After(m.confirmDelExp) {
			m.confirmDelID = p.ID
			m.confirmDelExp = time.Now().Add(4 * time.Second)
			m.setToast("Press 'd' again to delete "+p.ID, true)
			return m, nil
		}
		m.confirmDelID = ""
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.DeleteProvider(ctx, p.ID); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: "Deleted provider " + p.ID}
		}
	}
	return m, nil
}

func (m *Model) renderProviders() string {
	w := max(80, m.width-2)
	var lines []string
	header := fmt.Sprintf("  %s %s %s %s %s %s %8s",
		padRight("PRI", 3), padRight("ID", 18), padRight("TYPE", 13),
		padRight("API KEY", 18), padRight("HEALTH", 12), padRight("LATENCY", 11), "REQ/ERR")
	lines = append(lines, styleMuted.Render(header))

	for i, p := range m.providers {
		sig := renderLatencyPlain(p.LastTTFTMs)
		row := fmt.Sprintf("  %s %s %s %s %s %s %4d/%-3d",
			padRight(fmt.Sprintf("%d", p.Priority), 3), padRight(p.ID, 18), padRight(p.Type, 13),
			padRight(p.APIKeyMasked, 18), padRight(renderHealthPlain(p), 12), padRight(sig, 11), p.TotalRequests, p.TotalErrors)
		if i == m.provCursor {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else {
			lines = append(lines, row)
		}
	}
	if len(m.providers) == 0 {
		lines = append(lines, styleMuted.Render("  No providers configured. Press 'a' to add one."))
	}
	table := styleCardFocus.Width(w - 2).Render(strings.Join(lines, "\n"))

	var detail string
	if len(m.providers) > 0 && m.provCursor < len(m.providers) {
		p := m.providers[m.provCursor]
		errLine := styleOK.Render("none")
		if p.LastError != "" {
			errLine = styleErr.Render(truncate(p.LastError, max(30, w-16)))
		}
		models := "(none — press 'f' to fetch)"
		if len(p.Models) > 0 {
			models = fmt.Sprintf("(%d) %s", len(p.Models), strings.Join(p.Models, ", "))
		}
		var metaParts []string
		if p.KeyCount > 1 {
			metaParts = append(metaParts, fmt.Sprintf("keys=%d/%d", p.ActiveKeyCount, p.KeyCount))
		}
		if p.Proxy != "" {
			metaParts = append(metaParts, "proxy="+p.Proxy)
		}
		if p.BalanceText != "" {
			metaParts = append(metaParts, "balance="+p.BalanceText)
		}
		metaLine := ""
		if len(metaParts) > 0 {
			metaLine = "\n" + styleMuted.Render("Config   : ") + styleSub.Render(strings.Join(metaParts, "  ·  "))
		}
		aliasLine := ""
		if aliases := config.FormatModelAliases(p.ModelAliases); aliases != "" {
			aliasLine = "\n" + styleMuted.Render("Aliases  : ") + styleAccent.Render(truncate(aliases, max(30, w-16)))
		}
		detail = styleCard.Width(w - 2).Render(
			styleTitle.Render(p.Name) + styleMuted.Render(" ("+p.ID+")") + "   " + renderHealthBadge(p) + "   " + renderLatencySignal(p.LastTTFTMs) + styleMuted.Render("   [Enter: edit]") + "\n" +
				styleMuted.Render("Endpoint : ") + styleSub.Render(p.BaseURL) + metaLine + "\n" +
				styleMuted.Render("Models   : ") + styleSub.Render(truncate(models, max(30, w-16))) + aliasLine + "\n" +
				styleMuted.Render("Last Err : ") + errLine,
		)
	}
	return lipgloss.JoinVertical(lipgloss.Left, table, detail)
}
