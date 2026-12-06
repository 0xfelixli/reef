package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	zone "github.com/lrstanley/bubblezone"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/agents"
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
	reefOnly      bool
	trafficCursor int
	trafficDetail bool
	settingsCur   int
	settingsEdit  bool
	settingsInput textinput.Model
	helpOpen      bool
	form          providerForm

	toast      string
	toastIsErr bool
	toastUntil time.Time

	sseCh     <-chan gateway.Event
	sseCancel context.CancelFunc
}

func Run(adminListen, cfgPath string, startFn StartDaemonFunc, adminToken ...string) error {
	zone.NewGlobal()
	m := NewModel(adminListen, cfgPath, startFn, adminToken...)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	if m.sseCancel != nil {
		m.sseCancel()
	}
	return err
}

func NewModel(adminListen, cfgPath string, startFn StartDaemonFunc, adminToken ...string) *Model {
	si := textinput.New()
	si.CharLimit = 256
	si.Width = 52
	return &Model{
		client:        admin.NewClient(adminListen, adminToken...),
		cfgPath:       cfgPath,
		startDaemon:   startFn,
		window:        "today",
		reefOnly:      true,
		width:         112,
		height:        34,
		settingsInput: si,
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
		if m.settingsEdit {
			var cmd tea.Cmd
			m.settingsInput, cmd = m.settingsInput.Update(msg)
			return m, cmd
		}
		if m.form.open {
			var cmd tea.Cmd
			if m.form.aliasEditing {
				m.form.aliasInput, cmd = m.form.aliasInput.Update(msg)
			} else if m.form.pickMode || m.form.aliasMode {
				m.form.filterInput, cmd = m.form.filterInput.Update(msg)
			} else if m.form.isTextInputField(m.form.focus) {
				m.form.inputs[m.form.focus], cmd = m.form.inputs[m.form.focus].Update(msg)
			}
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.helpOpen {
		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "?", "esc", "enter", " ":
			m.helpOpen = false
		}
		return m, nil
	}
	if m.form.open {
		return m.handleFormKey(msg)
	}
	if m.agentPickOpen {
		return m.handleAgentPickerKey(msg)
	}
	if m.settingsEdit {
		return m.handleSettingsEditKey(msg)
	}
	k := msg.String()
	switch k {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "?":
		m.helpOpen = true
		return m, nil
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
	case "[", "shift+tab":
		m.tab = tabID((int(m.tab) + 4) % 5)
		return m, nil
	case "]", "tab":
		m.tab = tabID((int(m.tab) + 1) % 5)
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
	if m.helpOpen {
		body = m.renderHelpOverlay()
	} else if !m.online {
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
	if m.helpOpen {
		hints = "? / Esc close help  ·  q quit"
	} else if m.form.open {
		if m.form.aliasEditing {
			hints = "Type alias  ·  Enter confirm  ·  Esc cancel  ·  empty clears  ·  Ctrl+S save"
		} else if m.form.pickMode {
			hints = "Type to filter  ·  ↑/↓ move  ·  Space toggle  ·  Tab/Ctrl+R alias  ·  Enter/Esc done  ·  Ctrl+S save"
		} else if m.form.aliasMode {
			hints = "Type to filter  ·  ↑/↓ move  ·  Enter/Tab set alias  ·  Ctrl+X clear  ·  Esc done  ·  Ctrl+S save"
		} else {
			hints = "Tab/↑↓ field  ·  Ctrl+F fetch  ·  Ctrl+T key  ·  Ctrl+S save  ·  Esc cancel"
		}
	} else if m.agentPickOpen {
		hints = "Type to filter  ·  ↑/↓ move  ·  Space toggle  ·  Tab ★default  ·  Enter sync  ·  Esc cancel"
	} else if m.settingsEdit {
		hints = "Type value  ·  Enter save  ·  Esc cancel"
	} else {
		switch m.tab {
		case tabDashboard:
			hints = "1-5/Tab switch  ·  w window  ·  m mode  ·  t probe  ·  c clear cd  ·  r refresh  ·  ? help  ·  q quit"
		case tabProviders:
			hints = "Enter edit  ·  Space toggle  ·  a add  ·  f fetch  ·  d del  ·  t/T probe  ·  K/J pri  ·  ? help  ·  q quit"
		case tabAgents:
			hints = "Enter sync  ·  A sync all  ·  m mode  ·  Shift+R restore  ·  ? help  ·  q quit"
		case tabTraffic:
			hints = "Enter inspect  ·  Esc close  ·  e errors  ·  g/G jump  ·  r refresh  ·  ? help  ·  q quit"
		case tabSettings:
			hints = "Enter/Space edit or toggle  ·  ? help  ·  q quit"
		}
	}
	if toast != "" {
		return toast + "\n" + styleFooter.Render(hints)
	}
	return styleFooter.Render(hints)
}
