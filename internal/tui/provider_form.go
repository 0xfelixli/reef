package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/provider"
)

type providerForm struct {
	open    bool
	isEdit  bool
	focus   int
	inputs  []textinput.Model
	enabled bool
	prio    int
	proxy   string
}

const (
	fldID = iota
	fldName
	fldType
	fldBaseURL
	fldAPIKey
	fldModels
	fldCount
)

var fieldLabels = []string{
	"ID (unique)",
	"Display Name",
	"Type (anthropic|openai|openai-compat|gemini|ollama)",
	"Base URL (leave empty for default)",
	"API Key (literal or ${ENV_VAR})",
	"Models (comma-separated, optional)",
}

func newProviderForm(edit *provider.Snapshot) providerForm {
	inputs := make([]textinput.Model, fldCount)
	placeholders := []string{
		"e.g. deepseek-main",
		"e.g. DeepSeek API",
		"openai-compat",
		"https://api.deepseek.com/v1",
		"sk-... or ${DEEPSEEK_API_KEY}",
		"deepseek-chat, deepseek-reasoner",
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

	f := providerForm{
		open:    true,
		inputs:  inputs,
		enabled: true,
	}
	if edit != nil {
		f.isEdit = true
		f.enabled = edit.Enabled
		f.prio = edit.Priority
		f.proxy = edit.Proxy
		f.inputs[fldID].SetValue(edit.ID)
		f.inputs[fldName].SetValue(edit.Name)
		f.inputs[fldType].SetValue(edit.Type)
		f.inputs[fldBaseURL].SetValue(edit.BaseURL)
		f.inputs[fldAPIKey].Placeholder = "leave blank to keep existing (" + edit.APIKeyMasked + ")"
		f.inputs[fldModels].SetValue(strings.Join(edit.Models, ", "))
		// Start focus on API Key when editing so updating keys is 1 step
		f.focus = fldAPIKey
	} else {
		f.inputs[fldType].SetValue("openai-compat")
		f.focus = fldID
	}
	f.inputs[f.focus].Focus()
	return f
}

func (m *Model) handleFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch k {
	case "esc":
		m.form.open = false
		return m, nil
	case "ctrl+s":
		return m, m.submitProviderForm()
	case "tab", "down":
		m.form.inputs[m.form.focus].Blur()
		m.form.focus = (m.form.focus + 1) % fldCount
		m.form.inputs[m.form.focus].Focus()
		return m, nil
	case "shift+tab", "up":
		m.form.inputs[m.form.focus].Blur()
		m.form.focus = (m.form.focus - 1 + fldCount) % fldCount
		m.form.inputs[m.form.focus].Focus()
		return m, nil
	case "enter":
		if m.form.focus == fldCount-1 {
			return m, m.submitProviderForm()
		}
		m.form.inputs[m.form.focus].Blur()
		m.form.focus++
		m.form.inputs[m.form.focus].Focus()
		return m, nil
	}

	var cmd tea.Cmd
	m.form.inputs[m.form.focus], cmd = m.form.inputs[m.form.focus].Update(msg)
	return m, cmd
}

func (m *Model) submitProviderForm() tea.Cmd {
	id := strings.TrimSpace(m.form.inputs[fldID].Value())
	if id == "" {
		m.setToast("Provider ID is required", true)
		return nil
	}
	pType := strings.TrimSpace(m.form.inputs[fldType].Value())
	if pType == "" {
		pType = "openai-compat"
	}
	var models []string
	for _, part := range strings.Split(m.form.inputs[fldModels].Value(), ",") {
		if s := strings.TrimSpace(part); s != "" {
			models = append(models, s)
		}
	}
	pc := config.ProviderConfig{
		ID:       id,
		Name:     strings.TrimSpace(m.form.inputs[fldName].Value()),
		Type:     pType,
		BaseURL:  strings.TrimSpace(m.form.inputs[fldBaseURL].Value()),
		APIKey:   strings.TrimSpace(m.form.inputs[fldAPIKey].Value()),
		Enabled:  m.form.enabled,
		Priority: m.form.prio,
		Proxy:    m.form.proxy,
		Models:   models,
	}
	m.form.open = false
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := m.client.UpsertProvider(ctx, pc); err != nil {
			return actionDoneMsg{toast: "Save failed: " + err.Error(), isErr: true}
		}
		return actionDoneMsg{toast: fmt.Sprintf("Saved provider %s", pc.ID)}
	}
}

func (m *Model) renderProviderForm() string {
	title := "ADD PROVIDER"
	if m.form.isEdit {
		title = "EDIT PROVIDER (" + m.form.inputs[fldID].Value() + ")"
	}
	var rows []string
	rows = append(rows, styleTitle.Render(title)+styleMuted.Render("   [Tab/↑↓] next field  [Ctrl+S / Enter on last] save  [Esc] cancel"), "")
	for i := 0; i < fldCount; i++ {
		lbl := styleMuted.Render(fieldLabels[i])
		if i == m.form.focus {
			lbl = styleCoral.Render("▸ " + fieldLabels[i])
		} else {
			lbl = "  " + lbl
		}
		rows = append(rows, lbl, "  "+m.form.inputs[i].View(), "")
	}
	return styleCardFocus.Width(min(74, max(56, m.width-4))).Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
}
