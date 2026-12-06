package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/router"
)

func isMultiModelAgent(id string) bool {
	return id == "pi" || id == "omp" || id == "fx" || id == "opencode"
}

func displayModelName(provID, modelID string) string {
	if provID != "" && strings.HasPrefix(modelID, provID+"/") {
		return strings.TrimPrefix(modelID, provID+"/")
	}
	return modelID
}

func (m *Model) filteredAgentModels() []router.ModelEntry {
	q := strings.TrimSpace(strings.ToLower(m.agentPickQ))
	if q == "" {
		return m.activeModels
	}
	terms := strings.Fields(q)
	var out []router.ModelEntry
	for _, am := range m.activeModels {
		hay := strings.ToLower(am.ProviderID + " " + am.ProviderName + " " + am.ID + " " + am.UpstreamModel)
		ok := true
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, am)
		}
	}
	return out
}

func (m *Model) handleAgentPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(m.agents) == 0 || m.agentCursor >= len(m.agents) {
		m.agentPickOpen = false
		return m, nil
	}
	a := m.agents[m.agentCursor]
	multi := isMultiModelAgent(a.ID)
	filt := m.filteredAgentModels()
	k := msg.String()
	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		m.agentPickOpen = false
		m.agentPickQ = ""
		return m, nil
	case "up":
		if m.agentPickCur > 0 {
			m.agentPickCur--
		}
		return m, nil
	case "down":
		if m.agentPickCur < len(filt)-1 {
			m.agentPickCur++
		}
		return m, nil
	case "backspace":
		if len(m.agentPickQ) > 0 {
			runes := []rune(m.agentPickQ)
			m.agentPickQ = string(runes[:len(runes)-1])
			m.agentPickCur = 0
		}
		return m, nil
	case " ":
		if multi && len(filt) > 0 && m.agentPickCur < len(filt) {
			id := filt[m.agentPickCur].ID
			if m.agentPickSel == nil {
				m.agentPickSel = map[string]bool{}
			}
			if m.agentPickSel[id] {
				delete(m.agentPickSel, id)
				if m.agentPickDef == id {
					m.agentPickDef = ""
				}
			} else {
				m.agentPickSel[id] = true
				if m.agentPickDef == "" {
					m.agentPickDef = id
				}
			}
			return m, nil
		}
	case "tab", "ctrl+d":
		if multi && len(filt) > 0 && m.agentPickCur < len(filt) {
			id := filt[m.agentPickCur].ID
			if m.agentPickSel == nil {
				m.agentPickSel = map[string]bool{}
			}
			m.agentPickSel[id] = true
			m.agentPickDef = id
			return m, nil
		}
	case "ctrl+a":
		if multi && len(filt) > 0 {
			if m.agentPickSel == nil {
				m.agentPickSel = map[string]bool{}
			}
			allSel := true
			for _, am := range filt {
				if !m.agentPickSel[am.ID] {
					allSel = false
					break
				}
			}
			if allSel {
				for _, am := range filt {
					delete(m.agentPickSel, am.ID)
				}
				m.agentPickDef = ""
			} else {
				for _, am := range filt {
					m.agentPickSel[am.ID] = true
				}
				if m.agentPickDef == "" {
					m.agentPickDef = filt[0].ID
				}
			}
			return m, nil
		}
	case "enter":
		var chosenDef string
		var selectedList []string
		if multi {
			for _, am := range m.activeModels {
				if m.agentPickSel[am.ID] {
					selectedList = append(selectedList, am.ID)
				}
			}
			if len(selectedList) == 0 && len(filt) > 0 && m.agentPickCur < len(filt) {
				selectedList = []string{filt[m.agentPickCur].ID}
			}
			if len(selectedList) == 0 {
				m.setToast("Select at least one model (Space to toggle)", true)
				return m, nil
			}
			chosenDef = m.agentPickDef
			defInSel := false
			for _, id := range selectedList {
				if id == chosenDef {
					defInSel = true
					break
				}
			}
			if !defInSel {
				chosenDef = selectedList[0]
			}
		} else {
			if len(filt) == 0 || m.agentPickCur >= len(filt) {
				return m, nil
			}
			chosenDef = filt[m.agentPickCur].ID
		}
		clean := m.reefOnly && multi
		m.agentPickOpen = false
		m.agentPickQ = ""
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.SyncAgent(ctx, a.ID, chosenDef, "", selectedList, clean); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			if len(selectedList) > 1 {
				return actionDoneMsg{toast: fmt.Sprintf("Synced %s (%d models, default: %s)", a.Name, len(selectedList), chosenDef)}
			}
			return actionDoneMsg{toast: fmt.Sprintf("Synced %s → %s", a.Name, chosenDef)}
		}
	default:
		if len(msg.Runes) > 0 && msg.Type == tea.KeyRunes {
			m.agentPickQ += string(msg.Runes)
			m.agentPickCur = 0
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) handleAgentsKey(k string) (tea.Model, tea.Cmd) {
	if len(m.agents) == 0 {
		return m, nil
	}
	a := m.agents[m.agentCursor]
	switch k {
	case "up", "k":
		if m.agentCursor > 0 {
			m.agentCursor--
		}
	case "down", "j":
		if m.agentCursor < len(m.agents)-1 {
			m.agentCursor++
		}
	case "g":
		m.agentCursor = 0
	case "G":
		if len(m.agents) > 0 {
			m.agentCursor = len(m.agents) - 1
		}
	case "m", "c":
		if isMultiModelAgent(a.ID) {
			m.reefOnly = !m.reefOnly
			mode := "merge"
			if m.reefOnly {
				mode = "reef-only"
			}
			m.setToast("Sync mode → "+mode, false)
		}
	case "enter", " ":
		if len(m.activeModels) == 0 {
			m.setToast("Add a provider & fetch models in tab 2 first", true)
			return m, nil
		}
		activeSet := make(map[string]bool, len(m.activeModels))
		for _, am := range m.activeModels {
			activeSet[am.ID] = true
		}
		m.agentPickOpen = true
		m.agentPickQ = ""
		m.agentPickCur = 0
		m.agentPickDef = ""
		if activeSet[a.CurrentModel] {
			m.agentPickDef = a.CurrentModel
		}
		m.agentPickSel = map[string]bool{}
		if isMultiModelAgent(a.ID) {
			if a.Connected && len(a.SyncedModels) > 0 {
				for _, sm := range a.SyncedModels {
					if activeSet[sm] {
						m.agentPickSel[sm] = true
					}
				}
			}
			if len(m.agentPickSel) == 0 {
				for _, am := range m.activeModels {
					m.agentPickSel[am.ID] = true
				}
			}
			if m.agentPickDef == "" || !m.agentPickSel[m.agentPickDef] {
				for _, am := range m.activeModels {
					if m.agentPickSel[am.ID] {
						m.agentPickDef = am.ID
						break
					}
				}
			}
		}
		for i, am := range m.activeModels {
			if am.ID == m.agentPickDef {
				m.agentPickCur = i
				break
			}
		}
		return m, nil
	case "A":
		if len(m.activeModels) == 0 {
			m.setToast("No active models to sync", true)
			return m, nil
		}
		activeSet := make(map[string]bool, len(m.activeModels))
		allIDs := make([]string, 0, len(m.activeModels))
		for _, am := range m.activeModels {
			activeSet[am.ID] = true
			allIDs = append(allIDs, am.ID)
		}
		type syncJob struct {
			id     string
			def    string
			fast   string
			models []string
			clean  bool
		}
		var jobs []syncJob
		for _, ag := range m.agents {
			if !ag.Connected {
				continue
			}
			var sel []string
			if isMultiModelAgent(ag.ID) {
				for _, sm := range ag.SyncedModels {
					if activeSet[sm] {
						sel = append(sel, sm)
					}
				}
				if len(sel) == 0 {
					sel = append([]string(nil), allIDs...)
				}
			}
			def := ag.CurrentModel
			if !activeSet[def] {
				if len(sel) > 0 {
					def = sel[0]
				} else {
					def = allIDs[0]
				}
			}
			jobs = append(jobs, syncJob{
				id:     ag.ID,
				def:    def,
				fast:   ag.FastModel,
				models: sel,
				clean:  ag.CleanMode,
			})
		}
		if len(jobs) == 0 {
			m.setToast("No connected agents to sync", true)
			return m, nil
		}
		m.setToast(fmt.Sprintf("Syncing %d connected agents…", len(jobs)), false)
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			okCount := 0
			var lastErr string
			for _, j := range jobs {
				if _, err := m.client.SyncAgent(ctx, j.id, j.def, j.fast, j.models, j.clean); err != nil {
					lastErr = j.id + ": " + err.Error()
				} else {
					okCount++
				}
			}
			if lastErr != "" {
				return actionDoneMsg{toast: fmt.Sprintf("Synced %d/%d (%s)", okCount, len(jobs), lastErr), isErr: true}
			}
			return actionDoneMsg{toast: fmt.Sprintf("Synced %d connected agents", okCount)}
		}
	case "R":
		if !a.HasBackup {
			m.setToast("No backup available for "+a.Name, true)
			return m, nil
		}
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := m.client.RestoreAgent(ctx, a.ID); err != nil {
				return actionDoneMsg{toast: err.Error(), isErr: true}
			}
			return actionDoneMsg{toast: "Restored " + a.Name + " backup"}
		}
	}
	return m, nil
}

func (m *Model) modelProviderID(modelID string) string {
	for _, am := range m.activeModels {
		if am.ID == modelID {
			if len(am.Providers) > 1 {
				return strings.Join(am.Providers, ",")
			}
			if am.ProviderID != "" {
				return am.ProviderID
			}
			return am.ProviderName
		}
	}
	return ""
}

func modelBadgePlain(am router.ModelEntry) string {
	if am.IsRoute {
		if len(am.Providers) > 0 {
			return "  route [" + strings.Join(am.Providers, ",") + "]"
		}
		return "  route"
	}
	if am.IsAlias {
		if len(am.Providers) > 1 {
			return "  alias [" + strings.Join(am.Providers, ",") + "]"
		}
		if am.UpstreamModel != "" && am.UpstreamModel != am.ID {
			return "  alias ← " + am.UpstreamModel
		}
		return "  alias"
	}
	return ""
}

func (m *Model) renderAgentModelPicker() string {
	w := min(84, max(62, m.width-4))
	a := m.agents[m.agentCursor]
	multi := isMultiModelAgent(a.ID)
	filt := m.filteredAgentModels()

	titleMeta := fmt.Sprintf("  (%d/%d models)", len(filt), len(m.activeModels))
	if multi {
		mode := "merge"
		if m.reefOnly {
			mode = "reef-only"
		}
		titleMeta = fmt.Sprintf("  (%d checked · %d/%d shown · %s)", len(m.agentPickSel), len(filt), len(m.activeModels), mode)
	}
	var rows []string
	rows = append(rows,
		styleTitle.Render("SYNC "+strings.ToUpper(a.Name)+" — SELECT MODELS")+styleMuted.Render(titleMeta),
		styleMuted.Render("Filter: ")+styleTitle.Render(m.agentPickQ+"▏")+styleMuted.Render("  (type provider or model name)"),
		"",
	)

	maxShow := 14
	start := 0
	if m.agentPickCur >= maxShow {
		start = m.agentPickCur - maxShow + 1
	}
	end := min(len(filt), start+maxShow)
	lastProv := ""
	for i := start; i < end; i++ {
		am := filt[i]
		provKey := am.ProviderID
		if provKey != lastProv {
			lastProv = provKey
			grpLabel := am.ProviderID
			if am.ProviderName != "" && am.ProviderName != am.ProviderID {
				grpLabel = am.ProviderID + " — " + am.ProviderName
			}
			rows = append(rows, styleAccent.Render("  "+grpLabel))
		}
		disp := displayModelName(am.ProviderID, am.ID)
		badge := modelBadgePlain(am)
		var line string
		if multi {
			box := "[ ]"
			if m.agentPickSel[am.ID] {
				box = "[✓]"
			}
			defMark := ""
			if am.ID == m.agentPickDef {
				defMark = " ★ default"
			}
			line = fmt.Sprintf("    %s %s%s", box, disp, defMark)
		} else {
			mark := "  "
			if a.Connected && am.ID == a.CurrentModel {
				mark = "● "
			}
			line = fmt.Sprintf("    %s%s", mark, disp)
		}
		if i == m.agentPickCur {
			rows = append(rows, styleSelected.Width(w-6).Render("▎"+truncate(line[1:]+badge, w-7)))
		} else if (multi && m.agentPickSel[am.ID]) || (!multi && a.Connected && am.ID == a.CurrentModel) {
			rendered := styleOK.Render(line)
			if badge != "" {
				rendered += styleMuted.Render(truncate(badge, max(12, w-6-lipgloss.Width(line))))
			}
			rows = append(rows, rendered)
		} else {
			if badge != "" {
				line += styleMuted.Render(truncate(badge, max(12, w-6-lipgloss.Width(line))))
			}
			rows = append(rows, line)
		}
	}
	if len(filt) == 0 {
		rows = append(rows, styleMuted.Render("  No matching models."))
	}
	if multi {
		rows = append(rows, "", styleMuted.Render("Space toggle · Tab ★default · Ctrl+A all · Enter sync · Esc cancel"))
	} else {
		rows = append(rows, "", styleMuted.Render("↑/↓ select · Type to filter · Enter sync to "+a.Name+" · Esc cancel"))
	}
	return styleCardFocus.Width(w).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
}

func (m *Model) renderAgents() string {
	w := max(80, m.width-2)
	modelColW := max(28, w-46)
	syncMode := "merge"
	if m.reefOnly {
		syncMode = "reef-only"
	}
	var lines []string
	lines = append(lines, styleTitle.Render("Agents")+styleMuted.Render(fmt.Sprintf("  (%d active models · mode: %s · Enter sync · A sync all)", len(m.activeModels), syncMode)))
	header := fmt.Sprintf("  %s %s %s %s",
		padRight("AGENT", 13), padRight("STATUS", 14), padRight("PROVIDER", 12), "ACTIVE MODEL")
	lines = append(lines, styleMuted.Render(header))

	for i, a := range m.agents {
		isMulti := isMultiModelAgent(a.ID)
		provStr := "—"
		modelStr := "—"
		stale := false
		if a.Connected {
			if p := m.modelProviderID(a.CurrentModel); p != "" {
				provStr = p
			} else if a.CurrentModel != "" && len(m.activeModels) > 0 {
				stale = true
			}
			if a.CurrentModel != "" {
				modelStr = displayModelName(provStr, a.CurrentModel)
				if isMulti && a.ModelCount > 1 {
					modelStr += fmt.Sprintf(" (+%d)", a.ModelCount-1)
				}
			}
		} else if a.CurrentModel != "" {
			modelStr = "external: " + a.CurrentModel
		}
		st := "○ not synced"
		if stale {
			st = "⚠ stale"
		} else if a.Connected {
			st = "● synced"
		} else if a.Drifted {
			st = "◐ drifted"
		} else if !a.Installed {
			st = "○ uninstalled"
		}
		row := fmt.Sprintf("  %s %s %s %s",
			padRight(a.Name, 13), padRight(st, 14), padRight(provStr, 12), truncate(modelStr, modelColW))
		if i == m.agentCursor {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else if stale {
			lines = append(lines, styleWarn.Render(row))
		} else {
			lines = append(lines, row)
		}
	}
	table := styleCardFocus.Width(w - 2).Render(strings.Join(lines, "\n"))

	var detail string
	if len(m.agents) > 0 && m.agentCursor < len(m.agents) {
		a := m.agents[m.agentCursor]
		extra := ""
		if isMultiModelAgent(a.ID) {
			mode := "merge with existing providers"
			if m.reefOnly {
				mode = "reef-only"
			}
			syncedLine := ""
			if len(a.SyncedModels) > 0 {
				syncedLine = "\n" + styleMuted.Render("Synced   : ") + styleSub.Render(truncate(strings.Join(a.SyncedModels, ", "), max(30, w-16)))
			}
			extra = syncedLine + "\n" + styleMuted.Render("Sync mode: ") + styleSub.Render(mode) + styleMuted.Render("  (press 'm' to toggle)")
		}
		cur := a.CurrentModel
		if cur == "" {
			cur = "(unset)"
		}
		bak := "none"
		if a.HasBackup {
			bak = "available (press Shift+R to restore)"
		}
		detail = styleCard.Width(w - 2).Render(
			styleTitle.Render(a.Name) + styleMuted.Render("  [Enter: select models & sync]") + "\n" +
				styleMuted.Render("Config   : ") + styleSub.Render(a.ConfigPath) + "\n" +
				styleMuted.Render("Default  : ") + styleSub.Render(cur) + "\n" +
				styleMuted.Render("Backup   : ") + styleSub.Render(bak) + extra,
		)
	}
	return lipgloss.JoinVertical(lipgloss.Left, table, detail)
}
