package tui

import "strings"

func (m *Model) renderHelpOverlay() string {
	w := min(78, max(60, m.width-4))
	row := func(key, desc string) string {
		return "  " + styleKey.Render(padRight(key, 18)) + styleSub.Render(desc)
	}

	sections := []string{
		styleTitle.Render("KEYBOARD SHORTCUTS") + styleMuted.Render("   (press ? or Esc to close)"),
		"",
		styleAccent.Render("Global"),
		row("1-5 / Tab / []", "Switch tabs (Shift+Tab / [ previous)"),
		row("↑/↓  or  j/k", "Move cursor (g top · G bottom)"),
		row("Enter", "Primary action (edit / open / inspect)"),
		row("Space", "Toggle (enable / check / switch)"),
		row("Esc", "Close overlay, cancel edit, or go back"),
		row("r  ·  ?  ·  q", "Refresh · Toggle help · Quit"),
		"",
		styleAccent.Render("Overview (1)  ·  Providers (2)"),
		row("w / m / t / c", "Overview: window · route mode · probe all · clear cd"),
		row("a / Enter / d", "Providers: add · edit · delete (press d twice)"),
		row("f / t / T / c", "Providers: fetch models · probe · probe all · clear cd"),
		row("K / J / Space", "Providers: raise/lower priority · enable/disable"),
		"",
		styleAccent.Render("Agents (3)  ·  Traffic (4)  ·  Settings (5)"),
		row("Enter / A / m / R", "Agents: pick & sync · sync all · merge/reef-only · restore"),
		row("Enter / Esc / e", "Traffic: inspect detail · close detail · errors only"),
		row("Enter / Space", "Settings: edit proxy/budget inline · toggle switches"),
		"",
		styleAccent.Render("Modals & Pickers"),
		row("Tab / Ctrl+R", "Provider picker: set model alias inline"),
		row("Ctrl+A / Ctrl+X", "Add custom model (or select all) · Clear"),
		row("Ctrl+F / Ctrl+T", "Provider form: fetch models · show/hide API key"),
		row("Ctrl+S", "Save provider form from any sub-view"),
	}

	return styleCardFocus.Width(w).Render(strings.Join(sections, "\n"))
}
