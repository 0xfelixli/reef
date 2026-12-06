package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/autostart"
	"github.com/0xfelixli/reef/internal/config"
)

const (
	setRouteMode = iota
	setProxy
	setDailyLimit
	setDailyWarn
	setHardStop
	setLogPayloads
	setLoginStart
	numSettings
)

func (m *Model) handleSettingsEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		m.settingsEdit = false
		m.settingsInput.Blur()
		return m, nil
	case "enter":
		val := strings.TrimSpace(m.settingsInput.Value())
		m.settingsEdit = false
		m.settingsInput.Blur()
		switch m.settingsCur {
		case setProxy:
			label := "Upstream proxy → " + val
			if val == "" {
				label = "Upstream proxy → direct"
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{Proxy: &val}, label)
		case setDailyLimit:
			if val == "" {
				zero := 0.0
				return m, m.patchSettingsCmd(admin.SettingsPatch{DailyLimitUSD: &zero}, "Daily budget limit → unlimited")
			}
			f, err := strconv.ParseFloat(val, 64)
			if err != nil || f < 0 {
				m.setToast("Invalid budget amount (use a number like 30)", true)
				return m, nil
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{DailyLimitUSD: &f}, fmt.Sprintf("Daily budget limit → $%.2f", f))
		case setDailyWarn:
			if val == "" {
				zero := 0.0
				return m, m.patchSettingsCmd(admin.SettingsPatch{DailyWarnUSD: &zero}, "Daily budget warn → disabled")
			}
			f, err := strconv.ParseFloat(val, 64)
			if err != nil || f < 0 {
				m.setToast("Invalid warn amount (use a number like 15)", true)
				return m, nil
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{DailyWarnUSD: &f}, fmt.Sprintf("Daily budget warn → $%.2f", f))
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.settingsInput, cmd = m.settingsInput.Update(msg)
	return m, cmd
}

func (m *Model) handleSettingsKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "up", "k":
		if m.settingsCur > 0 {
			m.settingsCur--
		}
	case "down", "j":
		if m.settingsCur < numSettings-1 {
			m.settingsCur++
		}
	case "g":
		m.settingsCur = 0
	case "G":
		m.settingsCur = numSettings - 1
	case "enter", " ":
		if m.status == nil {
			return m, nil
		}
		switch m.settingsCur {
		case setRouteMode:
			next := "manual"
			if m.status.RouteMode == "manual" {
				next = "auto"
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{RouteMode: &next}, "Route mode → "+next)
		case setProxy:
			m.settingsEdit = true
			m.settingsInput.Placeholder = "http://127.0.0.1:7890 (empty = direct)"
			m.settingsInput.SetValue(m.status.Proxy)
			m.settingsInput.CursorEnd()
			return m, m.settingsInput.Focus()
		case setDailyLimit:
			m.settingsEdit = true
			m.settingsInput.Placeholder = "e.g. 30 (empty or 0 = unlimited)"
			if m.status.Budget.DailyLimitUSD > 0 {
				m.settingsInput.SetValue(strconv.FormatFloat(m.status.Budget.DailyLimitUSD, 'f', -1, 64))
			} else {
				m.settingsInput.SetValue("")
			}
			m.settingsInput.CursorEnd()
			return m, m.settingsInput.Focus()
		case setDailyWarn:
			m.settingsEdit = true
			m.settingsInput.Placeholder = "e.g. 15 (empty or 0 = off)"
			if m.status.Budget.DailyWarnUSD > 0 {
				m.settingsInput.SetValue(strconv.FormatFloat(m.status.Budget.DailyWarnUSD, 'f', -1, 64))
			} else {
				m.settingsInput.SetValue("")
			}
			m.settingsInput.CursorEnd()
			return m, m.settingsInput.Focus()
		case setHardStop:
			next := !m.status.Budget.HardStop
			return m, m.patchSettingsCmd(admin.SettingsPatch{HardStop: &next}, fmt.Sprintf("Budget hard-stop → %v", next))
		case setLogPayloads:
			next := !m.status.LogPayloads
			return m, m.patchSettingsCmd(admin.SettingsPatch{LogPayloads: &next}, fmt.Sprintf("Log payloads → %v", next))
		case setLoginStart:
			return m, func() tea.Msg {
				if autostart.IsEnabled() {
					if err := autostart.Disable(); err != nil {
						return actionDoneMsg{toast: err.Error(), isErr: true}
					}
					return actionDoneMsg{toast: "macOS Login Start disabled"}
				}
				if err := autostart.Enable(""); err != nil {
					return actionDoneMsg{toast: err.Error(), isErr: true}
				}
				return actionDoneMsg{toast: "macOS Login Start enabled"}
			}
		}
	}
	return m, nil
}

func (m *Model) renderSettings() string {
	w := max(80, m.width-2)
	routeMode := "auto"
	proxy := "direct"
	dailyLimit := "unlimited"
	dailyWarn := "off"
	hardStop := false
	logPayloads := false
	if m.status != nil {
		routeMode = m.status.RouteMode
		if m.status.Proxy != "" {
			proxy = m.status.Proxy
		}
		if m.status.Budget.DailyLimitUSD > 0 {
			dailyLimit = fmt.Sprintf("$%.2f / day", m.status.Budget.DailyLimitUSD)
		}
		if m.status.Budget.DailyWarnUSD > 0 {
			dailyWarn = fmt.Sprintf("$%.2f / day", m.status.Budget.DailyWarnUSD)
		}
		hardStop = m.status.Budget.HardStop
		logPayloads = m.status.LogPayloads
	}
	loginStart := autostart.IsEnabled()

	items := []struct {
		label string
		val   string
		hint  string
	}{
		{"Route mode", strings.ToUpper(routeMode), "auto (failover) or manual (pin primary)"},
		{"Upstream proxy", proxy, "Enter to edit URL (leave empty for direct)"},
		{"Daily budget limit", dailyLimit, "Enter to edit max daily spend in USD"},
		{"Daily budget warn", dailyWarn, "Enter to edit warning threshold in USD"},
		{"Budget hard cap", fmtBool(hardStop), "Block requests with HTTP 429 when daily limit reached"},
		{"Log payloads", fmtBool(logPayloads), "Store truncated request/response previews in SQLite"},
		{"macOS login start", fmtBool(loginStart), "LaunchAgent ~/Library/LaunchAgents/com.0xfelixli.reef.plist"},
	}

	var lines []string
	lines = append(lines, styleTitle.Render("Settings")+styleMuted.Render("  Enter/Space to edit or toggle"))
	for i, it := range items {
		row := fmt.Sprintf("  %s %s %s", padRight(it.label, 20), padRight(it.val, 24), styleMuted.Render(it.hint))
		if i == m.settingsCur {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else {
			lines = append(lines, row)
		}
	}
	if m.settingsEdit && m.settingsCur >= 0 && m.settingsCur < len(items) {
		lines = append(lines,
			"",
			styleCoral.Render("▸ Edit "+items[m.settingsCur].label+": "),
			"  "+m.settingsInput.View(),
			styleMuted.Render("  Enter save · Esc cancel"),
		)
	}
	adminURL := "http://127.0.0.1:8318"
	if m.status != nil && m.status.AdminListen != "" {
		adminURL = "http://" + m.status.AdminListen
	}
	lines = append(lines, "",
		styleMuted.Render("Config  "+m.cfgPath),
		styleMuted.Render("SQLite  "+config.DBPath()),
		styleMuted.Render("WebUI   "+adminURL),
	)
	return styleCardFocus.Width(w - 2).Render(strings.Join(lines, "\n"))
}
