package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/provider"
)

var providerTypes = []string{"openai-compat", "anthropic", "openai", "gemini", "ollama"}

type providerForm struct {
	open           bool
	isEdit         bool
	editID         string
	focus          int
	inputs         []textinput.Model
	typeIdx        int
	selectedModels []string
	modelAliases   map[string]string
	enabled        bool
	prio           int
	proxy          string
	fetching       bool
	fetchStatus    string
	fetched        []string
	pickMode       bool
	pickCursor     int
	aliasMode      bool
	aliasCursor    int
	aliasEditing   bool
	aliasTarget    string
	aliasInput     textinput.Model
	filterInput    textinput.Model
}

const (
	fldID = iota
	fldName
	fldType
	fldBaseURL
	fldAPIKey
	fldModels
	fldAliases
	fldCount
)

var fieldLabels = []string{
	"Provider ID",
	"Display Name",
	"Protocol (←/→ or Space to switch)",
	"Base URL",
	"API Key (Ctrl+T show/hide)",
	"Models (Enter/Space to fetch & pick)",
	"Model Aliases (Enter/Space to edit)",
}

func newProviderForm(edit *provider.Snapshot) (providerForm, tea.Cmd) {
	inputs := make([]textinput.Model, fldCount)
	placeholders := []string{
		"e.g. deepseek-main",
		"e.g. DeepSeek API",
		"",
		"https://api.deepseek.com/v1",
		"sk-... or ${DEEPSEEK_API_KEY}",
		"",
		"",
	}
	for i := 0; i < fldCount; i++ {
		ti := textinput.New()
		ti.Placeholder = placeholders[i]
		ti.CharLimit = 256
		ti.Width = 56
		if i == fldAPIKey {
			ti.EchoMode = textinput.EchoPassword
			ti.EchoCharacter = '•'
		}
		inputs[i] = ti
	}

	aliasInput := textinput.New()
	aliasInput.Placeholder = "e.g. deepseek-flash (leave empty to clear)"
	aliasInput.CharLimit = 128
	aliasInput.Width = 50

	f := providerForm{
		open:         true,
		inputs:       inputs,
		typeIdx:      0, // openai-compat
		modelAliases: map[string]string{},
		enabled:      true,
		aliasInput:   aliasInput,
		filterInput:  textinput.New(),
	}
	f.filterInput.Placeholder = "type keywords to filter (Ctrl+A to add custom)…"
	f.filterInput.CharLimit = 128
	f.filterInput.Width = 50

	if edit != nil {
		f.isEdit = true
		f.editID = edit.ID
		f.enabled = edit.Enabled
		f.prio = edit.Priority
		f.proxy = edit.Proxy
		f.inputs[fldID].SetValue(edit.ID)
		f.inputs[fldName].SetValue(edit.Name)
		for idx, pt := range providerTypes {
			if strings.EqualFold(pt, edit.Type) {
				f.typeIdx = idx
				break
			}
		}
		f.inputs[fldBaseURL].SetValue(edit.BaseURL)
		f.inputs[fldAPIKey].Placeholder = "leave blank to keep (" + edit.APIKeyMasked + ")"
		for up, al := range edit.ModelAliases {
			up = strings.TrimSpace(up)
			al = strings.TrimSpace(al)
			if up != "" && al != "" {
				f.modelAliases[up] = al
			}
		}
		f.selectedModels = append([]string(nil), edit.Models...)
		// Start focus on Display Name when editing so users can immediately rename or Tab down
		f.focus = fldName
	} else {
		f.focus = fldID
	}
	cmd := f.focusCurrentField()
	return f, cmd
}

func (f *providerForm) currentType() string {
	if f.typeIdx < 0 || f.typeIdx >= len(providerTypes) {
		return "openai-compat"
	}
	return providerTypes[f.typeIdx]
}

func (f *providerForm) isTextInputField(idx int) bool {
	return idx == fldID || idx == fldName || idx == fldBaseURL || idx == fldAPIKey
}

func (f *providerForm) focusCurrentField() tea.Cmd {
	for i := range f.inputs {
		f.inputs[i].Blur()
	}
	if f.isTextInputField(f.focus) {
		return f.inputs[f.focus].Focus()
	}
	return nil
}

func (m *Model) moveFormFocus(delta int) tea.Cmd {
	for i := 0; i < fldCount; i++ {
		m.form.focus = (m.form.focus + delta + fldCount) % fldCount
		if m.form.isEdit && m.form.focus == fldID {
			continue
		}
		break
	}
	return m.form.focusCurrentField()
}

func (f *providerForm) selectedSet() map[string]bool {
	set := make(map[string]bool, len(f.selectedModels))
	for _, s := range f.selectedModels {
		set[s] = true
	}
	return set
}

func (f *providerForm) toggleModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	for i, s := range f.selectedModels {
		if s == model {
			f.selectedModels = append(f.selectedModels[:i], f.selectedModels[i+1:]...)
			return
		}
	}
	f.selectedModels = append(f.selectedModels, model)
}

func (f *providerForm) sortedAliasKeys() []string {
	keys := make([]string, 0, len(f.modelAliases))
	for k := range f.modelAliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (f *providerForm) filterPool(pool []string) []string {
	q := strings.TrimSpace(strings.ToLower(f.filterInput.Value()))
	if q == "" {
		return pool
	}
	terms := strings.Fields(q)
	var out []string
	for _, m := range pool {
		hay := strings.ToLower(m)
		if al := f.modelAliases[m]; al != "" {
			hay += " " + strings.ToLower(al)
		}
		ok := true
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out
}

func (f *providerForm) filteredFetched() []string {
	pool := make([]string, 0, len(f.fetched)+len(f.selectedModels)+len(f.modelAliases))
	seen := map[string]struct{}{}
	add := func(m string) {
		if m == "" {
			return
		}
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			pool = append(pool, m)
		}
	}
	for _, m := range f.fetched {
		add(m)
	}
	for _, m := range f.selectedModels {
		add(m)
	}
	for _, m := range f.sortedAliasKeys() {
		add(m)
	}
	return f.filterPool(pool)
}

func (f *providerForm) filteredAliasModels() []string {
	pool := make([]string, 0, len(f.selectedModels)+len(f.modelAliases)+len(f.fetched))
	seen := map[string]struct{}{}
	add := func(m string) {
		if m == "" {
			return
		}
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			pool = append(pool, m)
		}
	}
	for _, m := range f.selectedModels {
		add(m)
	}
	for _, m := range f.sortedAliasKeys() {
		add(m)
	}
	if len(pool) == 0 {
		for _, m := range f.fetched {
			add(m)
		}
	}
	return f.filterPool(pool)
}

func (f *providerForm) openPicker() {
	for i := range f.inputs {
		f.inputs[i].Blur()
	}
	f.aliasMode = false
	f.aliasEditing = false
	f.aliasInput.Blur()
	f.pickMode = true
	f.pickCursor = 0
	f.filterInput.Placeholder = "type keywords to filter (Ctrl+A to add custom)…"
	f.filterInput.SetValue("")
	f.filterInput.Focus()
}

func (f *providerForm) openAliasPicker() {
	for i := range f.inputs {
		f.inputs[i].Blur()
	}
	f.pickMode = false
	f.aliasEditing = false
	f.aliasInput.Blur()
	f.aliasMode = true
	f.aliasCursor = 0
	f.filterInput.Placeholder = "type keywords to filter (Ctrl+A to add model)…"
	f.filterInput.SetValue("")
	f.filterInput.Focus()
}

func (f *providerForm) startAliasEdit(upstream string) tea.Cmd {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return nil
	}
	f.filterInput.Blur()
	f.aliasEditing = true
	f.aliasTarget = upstream
	f.aliasInput.SetValue(f.modelAliases[upstream])
	f.aliasInput.CursorEnd()
	return f.aliasInput.Focus()
}

func (f *providerForm) stopAliasEdit() tea.Cmd {
	f.aliasEditing = false
	f.aliasTarget = ""
	f.aliasInput.Blur()
	if f.pickMode || f.aliasMode {
		return f.filterInput.Focus()
	}
	return nil
}

func (f *providerForm) commitAliasEdit() (string, error) {
	target := strings.TrimSpace(f.aliasTarget)
	alias := strings.TrimSpace(f.aliasInput.Value())
	if f.modelAliases == nil {
		f.modelAliases = map[string]string{}
	}
	if alias == "" || strings.EqualFold(alias, target) {
		delete(f.modelAliases, target)
		return "Cleared alias for " + target, nil
	}
	if strings.ContainsAny(alias, " \t") {
		return "", fmt.Errorf("alias %q must not contain whitespace", alias)
	}
	for up, existing := range f.modelAliases {
		if !strings.EqualFold(up, target) && strings.EqualFold(existing, alias) {
			return "", fmt.Errorf("alias %q is already used by %q", alias, up)
		}
	}
	f.modelAliases[target] = alias
	if f.pickMode && !f.selectedSet()[target] {
		f.selectedModels = append(f.selectedModels, target)
	}
	return fmt.Sprintf("Alias set: %s → %s", target, alias), nil
}

func (m *Model) fetchDraftModelsCmd() tea.Cmd {
	m.form.fetching = true
	m.form.fetchStatus = "Fetching models from upstream…"
	req := admin.TestDraftRequest{
		ID:      "",
		Type:    m.form.currentType(),
		BaseURL: strings.TrimSpace(m.form.inputs[fldBaseURL].Value()),
		APIKey:  strings.TrimSpace(m.form.inputs[fldAPIKey].Value()),
		Proxy:   m.form.proxy,
	}
	if m.form.isEdit {
		req.ID = m.form.editID
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		res, err := m.client.TestDraftProvider(ctx, req)
		if err != nil {
			return fetchModelsMsg{err: err.Error()}
		}
		if !res.OK {
			return fetchModelsMsg{ttftMs: res.TTFTMs, err: res.Error}
		}
		return fetchModelsMsg{models: res.Models, ttftMs: res.TTFTMs}
	}
}

func (m *Model) handleFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if m.form.aliasEditing {
		switch k {
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			return m, m.form.stopAliasEdit()
		case "enter":
			toast, err := m.form.commitAliasEdit()
			if err != nil {
				m.setToast(err.Error(), true)
				return m, nil
			}
			m.setToast(toast, false)
			return m, m.form.stopAliasEdit()
		case "ctrl+s":
			toast, err := m.form.commitAliasEdit()
			if err != nil {
				m.setToast(err.Error(), true)
				return m, nil
			}
			m.setToast(toast, false)
			m.form.stopAliasEdit()
			m.form.pickMode = false
			m.form.aliasMode = false
			return m, m.submitProviderForm()
		}
		var cmd tea.Cmd
		m.form.aliasInput, cmd = m.form.aliasInput.Update(msg)
		return m, cmd
	}

	if m.form.pickMode {
		switch k {
		case "ctrl+c":
			return m, tea.Quit
		case "ctrl+s":
			m.form.pickMode = false
			return m, m.submitProviderForm()
		case "esc", "enter":
			m.form.pickMode = false
			m.form.filterInput.Blur()
			m.form.focus = fldModels
			return m, m.form.focusCurrentField()
		case "tab", "ctrl+r":
			if filt := m.form.filteredFetched(); len(filt) > 0 && m.form.pickCursor < len(filt) {
				return m, m.form.startAliasEdit(filt[m.form.pickCursor])
			}
			return m, nil
		case "ctrl+a":
			custom := strings.TrimSpace(m.form.filterInput.Value())
			if custom != "" {
				if !m.form.selectedSet()[custom] {
					m.form.selectedModels = append(m.form.selectedModels, custom)
				}
				m.form.filterInput.SetValue("")
				m.form.pickCursor = 0
				m.setToast("Added custom model "+custom, false)
			}
			return m, nil
		case "ctrl+x":
			m.form.selectedModels = nil
			m.setToast("Cleared selected models", false)
			return m, nil
		case "up":
			if m.form.pickCursor > 0 {
				m.form.pickCursor--
			}
			return m, nil
		case "down":
			if filt := m.form.filteredFetched(); m.form.pickCursor < len(filt)-1 {
				m.form.pickCursor++
			}
			return m, nil
		case " ":
			if filt := m.form.filteredFetched(); len(filt) > 0 && m.form.pickCursor < len(filt) {
				m.form.toggleModel(filt[m.form.pickCursor])
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.form.filterInput, cmd = m.form.filterInput.Update(msg)
		m.form.pickCursor = 0
		return m, cmd
	}

	if m.form.aliasMode {
		switch k {
		case "ctrl+c":
			return m, tea.Quit
		case "ctrl+s":
			m.form.aliasMode = false
			return m, m.submitProviderForm()
		case "esc":
			m.form.aliasMode = false
			m.form.filterInput.Blur()
			m.form.focus = fldAliases
			return m, m.form.focusCurrentField()
		case "enter", "tab", "ctrl+r":
			if filt := m.form.filteredAliasModels(); len(filt) > 0 && m.form.aliasCursor < len(filt) {
				return m, m.form.startAliasEdit(filt[m.form.aliasCursor])
			}
			return m, nil
		case "ctrl+a":
			custom := strings.TrimSpace(m.form.filterInput.Value())
			if custom != "" {
				if !m.form.selectedSet()[custom] {
					m.form.selectedModels = append(m.form.selectedModels, custom)
				}
				m.form.filterInput.SetValue("")
				m.form.aliasCursor = 0
				return m, m.form.startAliasEdit(custom)
			}
			return m, nil
		case "ctrl+x":
			if filt := m.form.filteredAliasModels(); len(filt) > 0 && m.form.aliasCursor < len(filt) {
				target := filt[m.form.aliasCursor]
				if _, ok := m.form.modelAliases[target]; ok {
					delete(m.form.modelAliases, target)
					m.setToast("Cleared alias for "+target, false)
				}
			}
			return m, nil
		case "up":
			if m.form.aliasCursor > 0 {
				m.form.aliasCursor--
			}
			return m, nil
		case "down":
			if filt := m.form.filteredAliasModels(); m.form.aliasCursor < len(filt)-1 {
				m.form.aliasCursor++
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.form.filterInput, cmd = m.form.filterInput.Update(msg)
		m.form.aliasCursor = 0
		return m, cmd
	}

	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		m.form.open = false
		return m, nil
	case "ctrl+s":
		return m, m.submitProviderForm()
	case "ctrl+f":
		return m, m.fetchDraftModelsCmd()
	case "ctrl+t":
		if m.form.inputs[fldAPIKey].EchoMode == textinput.EchoPassword {
			m.form.inputs[fldAPIKey].EchoMode = textinput.EchoNormal
		} else {
			m.form.inputs[fldAPIKey].EchoMode = textinput.EchoPassword
		}
		return m, nil
	case "tab", "down":
		return m, m.moveFormFocus(+1)
	case "shift+tab", "up":
		return m, m.moveFormFocus(-1)
	case "left", "h":
		if m.form.focus == fldType {
			m.form.typeIdx = (m.form.typeIdx - 1 + len(providerTypes)) % len(providerTypes)
			return m, nil
		}
	case "right", "l":
		if m.form.focus == fldType {
			m.form.typeIdx = (m.form.typeIdx + 1) % len(providerTypes)
			return m, nil
		}
	case " ":
		if m.form.focus == fldType {
			m.form.typeIdx = (m.form.typeIdx + 1) % len(providerTypes)
			return m, nil
		}
		if m.form.focus == fldModels {
			if len(m.form.fetched) > 0 {
				m.form.openPicker()
				return m, nil
			}
			return m, m.fetchDraftModelsCmd()
		}
		if m.form.focus == fldAliases {
			m.form.openAliasPicker()
			return m, nil
		}
	case "enter":
		if m.form.focus == fldModels {
			if len(m.form.fetched) > 0 {
				m.form.openPicker()
				return m, nil
			}
			return m, m.fetchDraftModelsCmd()
		}
		if m.form.focus == fldAliases {
			m.form.openAliasPicker()
			return m, nil
		}
		return m, m.moveFormFocus(+1)
	}

	if m.form.isTextInputField(m.form.focus) {
		var cmd tea.Cmd
		m.form.inputs[m.form.focus], cmd = m.form.inputs[m.form.focus].Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) submitProviderForm() tea.Cmd {
	id := strings.TrimSpace(m.form.inputs[fldID].Value())
	if m.form.isEdit {
		id = m.form.editID
	}
	if id == "" {
		m.setToast("Provider ID is required", true)
		return nil
	}
	var aliases map[string]string
	if len(m.form.modelAliases) > 0 {
		aliases = make(map[string]string, len(m.form.modelAliases))
		for up, al := range m.form.modelAliases {
			up = strings.TrimSpace(up)
			al = strings.TrimSpace(al)
			if up != "" && al != "" && !strings.EqualFold(up, al) {
				aliases[up] = al
			}
		}
	}
	if len(aliases) == 0 {
		if m.form.isEdit {
			// Editing with no aliases means "remove all aliases"; an empty map is
			// sent explicitly so the server does not keep the old mappings.
			aliases = map[string]string{}
		} else {
			aliases = nil
		}
	}
	pc := config.ProviderConfig{
		ID:           id,
		Name:         strings.TrimSpace(m.form.inputs[fldName].Value()),
		Type:         m.form.currentType(),
		BaseURL:      strings.TrimSpace(m.form.inputs[fldBaseURL].Value()),
		APIKey:       strings.TrimSpace(m.form.inputs[fldAPIKey].Value()),
		Enabled:      m.form.enabled,
		Priority:     m.form.prio,
		Proxy:        m.form.proxy,
		Models:       append([]string(nil), m.form.selectedModels...),
		ModelAliases: aliases,
	}
	m.form.open = false
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := m.client.UpsertProvider(ctx, pc); err != nil {
			return actionDoneMsg{toast: "Save failed: " + err.Error(), isErr: true}
		}
		return actionDoneMsg{toast: fmt.Sprintf("Saved provider %s (%d models)", pc.ID, len(pc.Models))}
	}
}

func (m *Model) renderAliasEditPrompt() []string {
	return []string{
		"",
		styleCoral.Render("▸ Alias for ") + styleTitle.Render(m.form.aliasTarget),
		"  " + m.form.aliasInput.View(),
		styleMuted.Render("Enter confirm · Esc cancel · empty to clear · Ctrl+S save"),
	}
}

func (m *Model) renderProviderForm() string {
	title := "ADD PROVIDER"
	if m.form.isEdit {
		title = "EDIT PROVIDER · " + m.form.editID
	}
	w := min(84, max(62, m.width-4))
	if m.form.pickMode {
		filt := m.form.filteredFetched()
		sel := m.form.selectedSet()
		var rows []string
		rows = append(rows,
			styleTitle.Render(title+" — SELECT MODELS")+styleMuted.Render(fmt.Sprintf("  (%d selected · %d shown)", len(m.form.selectedModels), len(filt))),
			styleMuted.Render("Filter: ")+m.form.filterInput.View(),
			"",
		)
		maxShow := 12
		start := 0
		if m.form.pickCursor >= maxShow {
			start = m.form.pickCursor - maxShow + 1
		}
		end := min(len(filt), start+maxShow)
		for i := start; i < end; i++ {
			mdl := filt[i]
			box := "[ ]"
			if sel[mdl] {
				box = "[✓]"
			}
			alias := m.form.modelAliases[mdl]
			line := fmt.Sprintf("  %s %s", box, mdl)
			if i == m.form.pickCursor {
				if alias != "" {
					line += "  → " + alias
				}
				rows = append(rows, styleSelected.Width(w-6).Render("▎"+line[1:]))
			} else if sel[mdl] {
				rendered := styleOK.Render(line)
				if alias != "" {
					rendered += styleMuted.Render("  → ") + styleAccent.Render(alias)
				}
				rows = append(rows, rendered)
			} else {
				if alias != "" {
					line += styleMuted.Render("  → ") + styleAccent.Render(alias)
				}
				rows = append(rows, line)
			}
		}
		if len(filt) == 0 {
			rows = append(rows, styleMuted.Render("  No match — press Ctrl+A to add filter text as custom model."))
		}
		if m.form.aliasEditing {
			rows = append(rows, m.renderAliasEditPrompt()...)
		} else {
			rows = append(rows, "", styleMuted.Render("Space toggle · Tab alias · ^A custom · ^X clear · Enter/Esc done · ^S save"))
		}
		return styleCardFocus.Width(w).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
	}

	if m.form.aliasMode {
		filt := m.form.filteredAliasModels()
		var rows []string
		rows = append(rows,
			styleTitle.Render(title+" — MODEL ALIASES")+styleMuted.Render(fmt.Sprintf("  (%d aliases · %d shown)", len(m.form.modelAliases), len(filt))),
			styleMuted.Render("Filter: ")+m.form.filterInput.View(),
			"",
		)
		maxShow := 12
		start := 0
		if m.form.aliasCursor >= maxShow {
			start = m.form.aliasCursor - maxShow + 1
		}
		end := min(len(filt), start+maxShow)
		for i := start; i < end; i++ {
			mdl := filt[i]
			alias := m.form.modelAliases[mdl]
			if i == m.form.aliasCursor {
				suffix := "  (no alias)"
				if alias != "" {
					suffix = "  → " + alias
				}
				rows = append(rows, styleSelected.Width(w-6).Render("▎ "+mdl+suffix))
			} else if alias != "" {
				rows = append(rows, "  "+styleOK.Render(mdl)+styleMuted.Render("  → ")+styleAccent.Render(alias))
			} else {
				rows = append(rows, "  "+mdl+styleMuted.Render("  (no alias)"))
			}
		}
		if len(filt) == 0 {
			rows = append(rows, styleMuted.Render("  No models yet — type a model ID & press Ctrl+A, or pick models first."))
		}
		if m.form.aliasEditing {
			rows = append(rows, m.renderAliasEditPrompt()...)
		} else {
			rows = append(rows, "", styleMuted.Render("Enter/Tab set alias · Ctrl+X clear · Ctrl+A add model · Esc done · Ctrl+S save"))
		}
		return styleCardFocus.Width(w).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
	}

	var rows []string
	rows = append(rows, styleTitle.Render(title)+styleMuted.Render("   [Ctrl+F] fetch models  [Ctrl+S] save  [Esc] cancel"), "")
	if m.form.fetchStatus != "" {
		rows = append(rows, styleAccent.Render("  "+m.form.fetchStatus), "")
	}
	for i := 0; i < fldCount; i++ {
		if m.form.isEdit && i == fldID {
			continue
		}
		lbl := styleMuted.Render(fieldLabels[i])
		if i == m.form.focus {
			lbl = styleCoral.Render("▸ " + fieldLabels[i])
		} else {
			lbl = "  " + lbl
		}
		var valView string
		switch i {
		case fldType:
			pill := "‹ " + m.form.currentType() + " ›"
			if i == m.form.focus {
				valView = "  " + styleSelected.Render(" "+pill+" ")
			} else {
				valView = "  " + styleSub.Render(pill)
			}
		case fldModels:
			summary := "(none selected)"
			if len(m.form.selectedModels) > 0 {
				summary = fmt.Sprintf("%d selected: %s", len(m.form.selectedModels), truncate(strings.Join(m.form.selectedModels, ", "), max(24, w-26)))
			}
			action := " [Enter: Fetch & pick]"
			if len(m.form.fetched) > 0 {
				action = fmt.Sprintf(" [Enter: Pick from %d]", len(m.form.fetched))
			}
			if i == m.form.focus {
				valView = "  " + styleSelected.Render(" "+summary+" ") + styleAccent.Render(action)
			} else {
				valView = "  " + styleSub.Render(summary) + styleMuted.Render(action)
			}
		case fldAliases:
			summary := "(none)"
			if len(m.form.modelAliases) > 0 {
				summary = fmt.Sprintf("%d set: %s", len(m.form.modelAliases), truncate(config.FormatModelAliases(m.form.modelAliases), max(24, w-26)))
			}
			action := " [Enter: Set aliases]"
			if i == m.form.focus {
				valView = "  " + styleSelected.Render(" "+summary+" ") + styleAccent.Render(action)
			} else {
				valView = "  " + styleSub.Render(summary) + styleMuted.Render(action)
			}
		default:
			valView = "  " + m.form.inputs[i].View()
		}
		rows = append(rows, lbl, valView, "")
	}
	return styleCardFocus.Width(w).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
}
