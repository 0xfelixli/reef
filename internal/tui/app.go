package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	zone "github.com/lrstanley/bubblezone"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/autostart"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/provider"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/store"
)

type tabID int

const (
	tabDashboard tabID = iota
	tabProviders
	tabAgents
	tabTraffic
	tabSettings
)

var tabNames = []string{
	"1 Overview",
	"2 Providers",
	"3 Agents",
	"4 Traffic",
	"5 Settings",
}

type stateMsg struct {
	boot *admin.BootstrapResponse
	err  error
}

type actionDoneMsg struct {
	toast string
	isErr bool
}

type tickMsg time.Time

type sseConnectedMsg struct {
	ch <-chan gateway.Event
}

type sseEventMsg struct {
	evt gateway.Event
}

type sseClosedMsg struct{}

type fetchModelsMsg struct {
	models []string
	ttftMs int64
	err    string
}

type StartDaemonFunc func() error

type Model struct {
	client      *admin.Client
	cfgPath     string
	startDaemon StartDaemonFunc

	width  int
	height int
	tab    tabID

	online       bool
	status       *admin.StatusResponse
	providers    []provider.Snapshot
	agents       []agents.Status
	activeModels []router.ModelEntry
	stats        *store.StatsSummary
	traffic      []store.RequestRecord

	window     string // today | 24h | 7d
	onlyErrors bool

	provCursor    int
	confirmDelID  string
	confirmDelExp time.Time
	agentCursor   int
	agentPickOpen bool
	agentPickCur  int
	agentPickQ    string
	agentPickSel  map[string]bool
	agentPickDef  string
	piCleanOnly   bool
	trafficCursor int
	trafficDetail bool
	settingsCur   int
	form          providerForm

	toast      string
	toastIsErr bool
	toastUntil time.Time

	sseCh     <-chan gateway.Event
	sseCancel context.CancelFunc
}

func Run(adminListen, cfgPath string, startFn StartDaemonFunc) error {
	zone.NewGlobal()
	m := NewModel(adminListen, cfgPath, startFn)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	if m.sseCancel != nil {
		m.sseCancel()
	}
	return err
}

func NewModel(adminListen, cfgPath string, startFn StartDaemonFunc) *Model {
	return &Model{
		client:      admin.NewClient(adminListen),
		cfgPath:     cfgPath,
		startDaemon: startFn,
		window:      "today",
		piCleanOnly: true,
		width:       112,
		height:      34,
	}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		m.fetchStateCmd(),
		m.connectSSECmd(),
		tickCmd(),
	)
}

func tickCmd() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) fetchStateCmd() tea.Cmd {
	window := m.window
	onlyErr := m.onlyErrors
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		boot, err := m.client.Bootstrap(ctx, window, onlyErr)
		if err != nil {
			return stateMsg{err: err}
		}
		return stateMsg{boot: boot}
	}
}

func (m *Model) connectSSECmd() tea.Cmd {
	if m.sseCancel != nil {
		m.sseCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.sseCancel = cancel
	return func() tea.Msg {
		ch, err := m.client.SubscribeEvents(ctx)
		if err != nil {
			return sseClosedMsg{}
		}
		return sseConnectedMsg{ch: ch}
	}
}

func waitSSECmd(ch <-chan gateway.Event) tea.Cmd {
	return func() tea.Msg {
		evt, ok := <-ch
		if !ok {
			return sseClosedMsg{}
		}
		return sseEventMsg{evt: evt}
	}
}

func (m *Model) setToast(msg string, isErr bool) {
	m.toast = msg
	m.toastIsErr = isErr
	m.toastUntil = time.Now().Add(4 * time.Second)
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tickMsg:
		cmds := []tea.Cmd{m.fetchStateCmd(), tickCmd()}
		if m.sseCh == nil && m.online {
			cmds = append(cmds, m.connectSSECmd())
		}
		return m, tea.Batch(cmds...)

	case stateMsg:
		if msg.err != nil {
			m.online = false
			return m, nil
		}
		wasOffline := !m.online
		m.online = true
		st := msg.boot.Status
		stats := msg.boot.Stats
		m.status = &st
		m.providers = msg.boot.Providers
		m.agents = msg.boot.Agents
		m.activeModels = msg.boot.ActiveModels
		m.stats = &stats
		m.traffic = msg.boot.Traffic
		m.clampCursors()
		if wasOffline && m.sseCh == nil {
			return m, m.connectSSECmd()
		}
		return m, nil

	case sseConnectedMsg:
		m.sseCh = msg.ch
		return m, waitSSECmd(msg.ch)

	case sseEventMsg:
		var cmds []tea.Cmd
		if m.sseCh != nil {
			cmds = append(cmds, waitSSECmd(m.sseCh))
		}
		if msg.evt.Type == "request" && msg.evt.Request != nil {
			if !m.onlyErrors || msg.evt.Request.StatusCode >= 400 || msg.evt.Request.ErrorMsg != "" {
				m.traffic = append([]store.RequestRecord{*msg.evt.Request}, m.traffic...)
				if len(m.traffic) > 80 {
					m.traffic = m.traffic[:80]
				}
			}
			cmds = append(cmds, m.fetchStateCmd())
		} else if msg.evt.Type == "config" {
			cmds = append(cmds, m.fetchStateCmd())
		}
		return m, tea.Batch(cmds...)

	case sseClosedMsg:
		m.sseCh = nil
		return m, nil

	case actionDoneMsg:
		m.setToast(msg.toast, msg.isErr)
		return m, m.fetchStateCmd()

	case fetchModelsMsg:
		m.form.fetching = false
		if msg.err != "" {
			m.form.fetchStatus = "Fetch failed: " + msg.err
			m.setToast("Fetch failed: "+msg.err, true)
			return m, nil
		}
		m.form.fetched = msg.models
		m.form.fetchStatus = fmt.Sprintf("Connected (%dms) — %d models fetched", msg.ttftMs, len(msg.models))
		if len(msg.models) > 0 {
			m.form.openPicker()
			m.setToast(fmt.Sprintf("Fetched %d models — Space to toggle, Enter to apply", len(msg.models)), false)
		} else {
			m.setToast(fmt.Sprintf("Connected (%dms), no models returned", msg.ttftMs), false)
		}
		return m, nil

	case tea.MouseMsg:
		if msg.Action == tea.MouseActionRelease && msg.Button == tea.MouseButtonLeft {
			for i := range tabNames {
				if zone.Get(fmt.Sprintf("tab-%d", i)).InBounds(msg) {
					m.tab = tabID(i)
					return m, nil
				}
			}
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)

	default:
		if m.form.open {
			var cmd tea.Cmd
			if m.form.pickMode {
				m.form.filterInput, cmd = m.form.filterInput.Update(msg)
			} else {
				m.form.inputs[m.form.focus], cmd = m.form.inputs[m.form.focus].Update(msg)
			}
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) filteredAgentModels() []router.ModelEntry {
	q := strings.TrimSpace(strings.ToLower(m.agentPickQ))
	if q == "" {
		return m.activeModels
	}
	terms := strings.Fields(q)
	var out []router.ModelEntry
	for _, am := range m.activeModels {
		hay := strings.ToLower(am.ProviderID + " " + am.ProviderName + " " + am.ID)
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

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.form.open {
		return m.handleFormKey(msg)
	}
	if m.agentPickOpen {
		return m.handleAgentPickerKey(msg)
	}
	k := msg.String()
	switch k {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "1":
		m.tab = tabDashboard
		return m, nil
	case "2":
		m.tab = tabProviders
		return m, nil
	case "3":
		m.tab = tabAgents
		return m, nil
	case "4":
		m.tab = tabTraffic
		return m, nil
	case "5":
		m.tab = tabSettings
		return m, nil
	case "r":
		m.setToast("Refreshed", false)
		return m, m.fetchStateCmd()
	case "S":
		if !m.online && m.startDaemon != nil {
			m.setToast("Starting reef daemon…", false)
			return m, func() tea.Msg {
				if err := m.startDaemon(); err != nil {
					return actionDoneMsg{toast: "Start failed: " + err.Error(), isErr: true}
				}
				return actionDoneMsg{toast: "reef daemon started"}
			}
		}
	}

	if !m.online {
		return m, nil
	}

	switch m.tab {
	case tabDashboard:
		return m.handleDashboardKey(k)
	case tabProviders:
		return m.handleProvidersKey(k)
	case tabAgents:
		return m.handleAgentsKey(k)
	case tabTraffic:
		return m.handleTrafficKey(k)
	case tabSettings:
		return m.handleSettingsKey(k)
	}
	return m, nil
}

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
	case " ", "enter":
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
	case "e":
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

func isMultiModelAgent(id string) bool {
	return id == "pi" || id == "omp" || id == "fx" || id == "opencode"
}

func displayModelName(provID, modelID string) string {
	if provID != "" && strings.HasPrefix(modelID, provID+"/") {
		return strings.TrimPrefix(modelID, provID+"/")
	}
	return modelID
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
			for _, am := range filt {
				if allSel {
					delete(m.agentPickSel, am.ID)
				} else {
					m.agentPickSel[am.ID] = true
				}
			}
			return m, nil
		}
	case "enter":
		if len(filt) == 0 || m.agentPickCur >= len(filt) {
			return m, nil
		}
		curID := filt[m.agentPickCur].ID
		chosenDef := curID
		var selectedList []string
		if multi {
			for _, am := range m.activeModels {
				if m.agentPickSel[am.ID] {
					selectedList = append(selectedList, am.ID)
				}
			}
			if len(selectedList) == 0 {
				selectedList = []string{curID}
				chosenDef = curID
			} else if m.agentPickDef != "" && m.agentPickSel[m.agentPickDef] {
				chosenDef = m.agentPickDef
			} else if m.agentPickSel[curID] {
				chosenDef = curID
			} else {
				chosenDef = selectedList[0]
			}
		}
		clean := (a.ID == "pi" || a.ID == "omp") && m.piCleanOnly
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
	case "c":
		if a.ID == "pi" || a.ID == "omp" {
			m.piCleanOnly = !m.piCleanOnly
			m.setToast(fmt.Sprintf("%s clean mode → %s", a.Name, fmtBool(m.piCleanOnly)), false)
		}
	case "enter", " ":
		if len(m.activeModels) == 0 {
			m.setToast("Add a provider & fetch models in tab 2 first", true)
			return m, nil
		}
		m.agentPickOpen = true
		m.agentPickQ = ""
		m.agentPickCur = 0
		m.agentPickDef = a.CurrentModel
		m.agentPickSel = map[string]bool{}
		if isMultiModelAgent(a.ID) {
			if a.Connected && len(a.SyncedModels) > 0 {
				for _, sm := range a.SyncedModels {
					m.agentPickSel[sm] = true
				}
			} else {
				for _, am := range m.activeModels {
					m.agentPickSel[am.ID] = true
				}
			}
		}
		for i, am := range m.activeModels {
			if am.ID == a.CurrentModel {
				m.agentPickCur = i
				break
			}
		}
		return m, nil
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

func (m *Model) handleSettingsKey(k string) (tea.Model, tea.Cmd) {
	const numSettings = 5
	switch k {
	case "up", "k":
		if m.settingsCur > 0 {
			m.settingsCur--
		}
	case "down", "j":
		if m.settingsCur < numSettings-1 {
			m.settingsCur++
		}
	case "enter", " ":
		if m.status == nil {
			return m, nil
		}
		switch m.settingsCur {
		case 0:
			next := "manual"
			if m.status.RouteMode == "manual" {
				next = "auto"
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{RouteMode: &next}, "Route mode → "+next)
		case 1:
			next := "http://127.0.0.1:7890"
			if m.status.Proxy != "" {
				next = ""
			}
			label := "Upstream proxy → " + next
			if next == "" {
				label = "Upstream proxy → direct"
			}
			return m, m.patchSettingsCmd(admin.SettingsPatch{Proxy: &next}, label)
		case 2:
			next := !m.status.Budget.HardStop
			return m, m.patchSettingsCmd(admin.SettingsPatch{HardStop: &next}, fmt.Sprintf("Budget hard-stop → %v", next))
		case 3:
			next := !m.status.LogPayloads
			return m, m.patchSettingsCmd(admin.SettingsPatch{LogPayloads: &next}, fmt.Sprintf("Log payloads → %v", next))
		case 4:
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

func (m *Model) patchSettingsCmd(patch admin.SettingsPatch, toast string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := m.client.PatchSettings(ctx, patch); err != nil {
			return actionDoneMsg{toast: err.Error(), isErr: true}
		}
		return actionDoneMsg{toast: toast}
	}
}

func (m *Model) clampCursors() {
	if m.provCursor >= len(m.providers) && len(m.providers) > 0 {
		m.provCursor = len(m.providers) - 1
	}
	if m.agentCursor >= len(m.agents) && len(m.agents) > 0 {
		m.agentCursor = len(m.agents) - 1
	}
	if m.trafficCursor >= len(m.traffic) && len(m.traffic) > 0 {
		m.trafficCursor = len(m.traffic) - 1
	}
}

func (m *Model) View() string {
	header := m.renderHeader()
	var body string
	if !m.online {
		body = m.renderOffline()
	} else if m.form.open {
		body = m.renderProviderForm()
	} else if m.agentPickOpen {
		body = m.renderAgentModelPicker()
	} else {
		switch m.tab {
		case tabDashboard:
			body = m.renderDashboard()
		case tabProviders:
			body = m.renderProviders()
		case tabAgents:
			body = m.renderAgents()
		case tabTraffic:
			body = m.renderTraffic()
		case tabSettings:
			body = m.renderSettings()
		}
	}
	footer := m.renderFooter()
	return zone.Scan(lipgloss.JoinVertical(lipgloss.Left, header, body, footer))
}

func (m *Model) renderHeader() string {
	brand := styleBrand.Render(" reef ")
	var tabs []string
	for i, name := range tabNames {
		var rendered string
		if tabID(i) == m.tab {
			rendered = styleTabActive.Render(name)
		} else {
			rendered = styleTabInactive.Render(name)
		}
		tabs = append(tabs, zone.Mark(fmt.Sprintf("tab-%d", i), rendered))
	}
	tabBar := strings.Join(tabs, " ")

	var statusPill string
	if m.online && m.status != nil {
		statusPill = styleOK.Render("● ") + styleTitle.Render(m.status.Listen) +
			styleMuted.Render("  "+strings.ToUpper(m.status.RouteMode))
	} else {
		statusPill = styleErr.Render("○ OFFLINE")
	}

	left := brand + "  " + tabBar
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(statusPill) - 2
	if gap < 2 {
		gap = 2
	}
	line := left + strings.Repeat(" ", gap) + statusPill
	divider := styleMuted.Render(strings.Repeat("─", max(40, m.width-1)))
	return line + "\n" + divider
}

func (m *Model) renderOffline() string {
	box := styleCard.Width(min(70, max(48, m.width-4))).Render(
		styleTitle.Render("reef gateway daemon is offline") + "\n\n" +
			"Press " + styleOK.Render("Shift+S") + " to start the daemon in background,\n" +
			"or run " + styleKey.Render("reef up") + " in another terminal.\n\n" +
			styleMuted.Render("Config  "+m.cfgPath),
	)
	return "\n" + box + "\n"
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
		provLines = append(provLines, fmt.Sprintf("%-18s %-14s %s  %s", truncate(p.ID, 18), p.Type, badge, sig))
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
		rightLines = append(rightLines, fmt.Sprintf("%s %-13s %s", dot, a.Name, info))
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
		rightLines = append(rightLines, fmt.Sprintf("%s %-10s %-18s %s %4dms",
			styleMuted.Render(r.Timestamp.Format("15:04:05")), truncate(r.Agent, 10), truncate(r.RequestedModel, 18),
			stStyle.Render(fmt.Sprintf("%3d", r.StatusCode)), r.LatencyMs))
	}
	rightBox := styleCard.Width(rightW).Render(strings.Join(rightLines, "\n"))

	bottomRow := lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox)
	return lipgloss.JoinVertical(lipgloss.Left, topRow, midBar, bottomRow)
}

func (m *Model) renderProviders() string {
	w := max(80, m.width-2)
	var lines []string
	header := fmt.Sprintf("  %-3s %-18s %-13s %-18s %-12s %-11s %8s",
		"PRI", "ID", "TYPE", "API KEY", "HEALTH", "LATENCY", "REQ/ERR")
	lines = append(lines, styleMuted.Render(header))

	for i, p := range m.providers {
		sig := renderLatencyPlain(p.LastTTFTMs)
		row := fmt.Sprintf("  %-3d %-18s %-13s %-18s %-12s %-11s %4d/%-3d",
			p.Priority, truncate(p.ID, 18), truncate(p.Type, 13),
			truncate(p.APIKeyMasked, 18), renderHealthPlain(p), sig, p.TotalRequests, p.TotalErrors)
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
			errLine = styleErr.Render(p.LastError)
		}
		models := strings.Join(p.Models, ", ")
		if models == "" {
			models = "(none)"
		}
		detail = styleCard.Width(w - 2).Render(
			styleTitle.Render(p.Name) + styleMuted.Render(" ("+p.ID+")") + "   " + renderHealthBadge(p) + "   " + renderLatencySignal(p.LastTTFTMs) + "\n" +
				styleMuted.Render("Endpoint : ") + styleSub.Render(p.BaseURL) + "\n" +
				styleMuted.Render("Models   : ") + styleSub.Render(truncate(models, max(30, w-16))) + "\n" +
				styleMuted.Render("Last Err : ") + errLine,
		)
	}
	return lipgloss.JoinVertical(lipgloss.Left, table, detail)
}

func (m *Model) modelProviderID(modelID string) string {
	for _, am := range m.activeModels {
		if am.ID == modelID {
			if am.ProviderID != "" {
				return am.ProviderID
			}
			return am.ProviderName
		}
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
		titleMeta = fmt.Sprintf("  (%d checked · %d/%d shown)", len(m.agentPickSel), len(filt), len(m.activeModels))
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
			rows = append(rows, styleSelected.Width(w-6).Render("▎"+line[1:]))
		} else if (multi && m.agentPickSel[am.ID]) || (!multi && a.Connected && am.ID == a.CurrentModel) {
			rows = append(rows, styleOK.Render(line))
		} else {
			rows = append(rows, line)
		}
	}
	if len(filt) == 0 {
		rows = append(rows, styleMuted.Render("  No matching models."))
	}
	if multi {
		rows = append(rows, "", styleMuted.Render("Space check/uncheck · Tab set ★ default · Ctrl+A toggle all · Enter sync · Esc cancel"))
	} else {
		rows = append(rows, "", styleMuted.Render("↑/↓ select · Type to filter · Enter sync to "+a.Name+" · Esc cancel"))
	}
	return styleCardFocus.Width(w).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
}

func (m *Model) renderAgents() string {
	w := max(80, m.width-2)
	modelColW := max(28, w-46)
	var lines []string
	lines = append(lines, styleTitle.Render("Agents")+styleMuted.Render(fmt.Sprintf("  (%d active models ready · Enter to pick models & sync)", len(m.activeModels))))
	header := fmt.Sprintf("  %-13s %-14s %-12s %s",
		"AGENT", "STATUS", "PROVIDER", "ACTIVE MODEL")
	lines = append(lines, styleMuted.Render(header))

	for i, a := range m.agents {
		isMulti := isMultiModelAgent(a.ID)
		st := "○ not synced"
		if a.Connected {
			st = "● synced"
		} else if a.Drifted {
			st = "◐ drifted"
		} else if !a.Installed {
			st = "○ uninstalled"
		}

		provStr := "—"
		modelStr := "—"
		if a.Connected {
			if p := m.modelProviderID(a.CurrentModel); p != "" {
				provStr = p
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
		row := fmt.Sprintf("  %-13s %-14s %-12s %s",
			truncate(a.Name, 13), truncate(st, 14), truncate(provStr, 12), truncate(modelStr, modelColW))
		if i == m.agentCursor {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else {
			lines = append(lines, row)
		}
	}
	table := styleCardFocus.Width(w - 2).Render(strings.Join(lines, "\n"))

	var detail string
	if len(m.agents) > 0 && m.agentCursor < len(m.agents) {
		a := m.agents[m.agentCursor]
		extra := ""
		if len(a.SyncedModels) > 0 {
			extra += "\n" + styleMuted.Render("Synced   : ") + styleSub.Render(truncate(strings.Join(a.SyncedModels, ", "), max(30, w-16)))
		}
		if a.ID == "pi" || a.ID == "omp" {
			extra += "\n" + styleMuted.Render("Clean    : ") + fmtBool(m.piCleanOnly) + styleMuted.Render("  (press 'c' to toggle hiding other providers)")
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

func (m *Model) renderTraffic() string {
	w := max(80, m.width-2)
	filterLabel := "all"
	if m.onlyErrors {
		filterLabel = "errors only"
	}
	var lines []string
	lines = append(lines, styleTitle.Render("Live traffic")+styleMuted.Render("  filter="+filterLabel))
	header := fmt.Sprintf("  %-8s %-11s %-20s %-14s %4s %6s %7s %8s %8s",
		"TIME", "AGENT", "MODEL", "PROVIDER", "CODE", "TTFT", "TOTAL", "TOKENS", "COST")
	lines = append(lines, styleMuted.Render(header))

	maxRows := max(8, m.height-14)
	if m.trafficDetail {
		maxRows = max(5, maxRows-7)
	}
	start := 0
	if m.trafficCursor >= maxRows {
		start = m.trafficCursor - maxRows + 1
	}
	end := min(len(m.traffic), start+maxRows)
	for i := start; i < end; i++ {
		r := m.traffic[i]
		tok := fmtTokens(r.InputTokens + r.OutputTokens)
		row := fmt.Sprintf("  %-8s %-11s %-20s %-14s %4d %5dms %6dms %8s $%7.4f",
			r.Timestamp.Format("15:04:05"), truncate(r.Agent, 11), truncate(r.RequestedModel, 20),
			truncate(r.ProviderID, 14), r.StatusCode, r.TTFTMs, r.LatencyMs, tok, r.CostUSD)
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
		detail := styleCard.Width(w - 2).Render(
			fmt.Sprintf("Request #%d  [%s]  %s (%s)  stream=%v  retries=%d\n",
				r.ID, r.Protocol, r.RequestedModel, r.ProviderID, r.Stream, r.Retries) +
				fmt.Sprintf("Tokens   : %d in / %d out / %d cache_read / %d cache_write  ($%.5f)\n",
					r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.CostUSD) +
				fmt.Sprintf("Failover : %s\n", trace) +
				fmt.Sprintf("Error    : %s", errMsg),
		)
		return lipgloss.JoinVertical(lipgloss.Left, listBox, detail)
	}
	return listBox
}

func (m *Model) renderSettings() string {
	w := max(80, m.width-2)
	routeMode := "auto"
	proxy := "direct"
	hardStop := false
	logPayloads := false
	if m.status != nil {
		routeMode = m.status.RouteMode
		if m.status.Proxy != "" {
			proxy = m.status.Proxy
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
		{"Upstream proxy", proxy, "Space/Enter toggles manta (http://127.0.0.1:7890)"},
		{"Budget hard cap", fmtBool(hardStop), "Block requests with HTTP 429 when daily limit reached"},
		{"Log payloads", fmtBool(logPayloads), "Store truncated request/response previews in SQLite"},
		{"macOS login start", fmtBool(loginStart), "LaunchAgent ~/Library/LaunchAgents/com.0xfelixli.reef.plist"},
	}

	var lines []string
	lines = append(lines, styleTitle.Render("Settings")+styleMuted.Render("  Space/Enter to toggle"))
	for i, it := range items {
		row := fmt.Sprintf("  %-20s %-24s %s", it.label, it.val, styleMuted.Render(it.hint))
		if i == m.settingsCur {
			lines = append(lines, styleSelected.Width(w-6).Render("▎"+row[1:]))
		} else {
			lines = append(lines, row)
		}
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

func (m *Model) renderFooter() string {
	var toast string
	if m.toast != "" && time.Now().Before(m.toastUntil) {
		if m.toastIsErr {
			toast = styleErr.Render(" ! " + m.toast)
		} else {
			toast = styleOK.Render(" ✓ " + m.toast)
		}
	}
	var hints string
	if m.form.open {
		if m.form.pickMode {
			hints = "Type to filter  ·  ↑/↓ move  ·  Space toggle model  ·  Enter/Esc done  ·  Ctrl+S save"
		} else {
			hints = "Tab/↑↓ switch field  ·  Ctrl+F fetch models  ·  Ctrl+T show/hide key  ·  Ctrl+S save  ·  Esc cancel"
		}
	} else if m.agentPickOpen {
		hints = "Type to filter  ·  ↑/↓ select model  ·  Enter sync  ·  Esc cancel"
	} else {
		switch m.tab {
		case tabDashboard:
			hints = "1-5 tabs  ·  w window  ·  m mode  ·  t probe all  ·  c clear cooldown  ·  r refresh  ·  q quit"
		case tabProviders:
			hints = "a add  ·  e edit  ·  f fetch models  ·  d delete  ·  Space toggle  ·  t/T probe  ·  K/J priority  ·  q quit"
		case tabAgents:
			hints = "↑/↓ select agent  ·  Enter pick model & sync  ·  c pi clean  ·  Shift+R restore  ·  q quit"
		case tabTraffic:
			hints = "↑/↓ select  ·  Enter inspect  ·  e errors only  ·  r refresh  ·  q quit"
		case tabSettings:
			hints = "↑/↓ select  ·  Space/Enter toggle  ·  q quit"
		}
	}
	if toast != "" {
		return toast + "\n" + styleFooter.Render(hints)
	}
	return styleFooter.Render(hints)
}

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
	if len(s) <= n {
		return s
	}
	if n <= 1 {
		return s[:n]
	}
	return s[:n-1] + "…"
}
