package tui

import "github.com/charmbracelet/lipgloss"

var (
	colInk     = lipgloss.AdaptiveColor{Light: "#111827", Dark: "#f4f4f5"}
	colSub     = lipgloss.AdaptiveColor{Light: "#4b5563", Dark: "#a1a1aa"}
	colMuted   = lipgloss.AdaptiveColor{Light: "#9ca3af", Dark: "#71717a"}
	colBorder  = lipgloss.AdaptiveColor{Light: "#d4d4d8", Dark: "#27272a"}
	colFocus   = lipgloss.AdaptiveColor{Light: "#18181b", Dark: "#e4e4e7"}
	colSelBg   = lipgloss.AdaptiveColor{Light: "#f4f4f5", Dark: "#1c1c22"}
	colBrandBg = lipgloss.AdaptiveColor{Light: "#18181b", Dark: "#f4f4f5"}
	colBrandFg = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#09090b"}
	colAccent  = lipgloss.AdaptiveColor{Light: "#0d9488", Dark: "#2dd4bf"}
	colEmerald = lipgloss.AdaptiveColor{Light: "#059669", Dark: "#34d399"}
	colAmber   = lipgloss.AdaptiveColor{Light: "#d97706", Dark: "#fbbf24"}
	colCoral   = lipgloss.AdaptiveColor{Light: "#e11d48", Dark: "#fb7185"}

	styleBrand = lipgloss.NewStyle().
			Bold(true).
			Foreground(colBrandFg).
			Background(colBrandBg).
			Padding(0, 1)

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(colInk).
			Background(colSelBg).
			Padding(0, 1)

	styleTabInactive = lipgloss.NewStyle().
				Foreground(colMuted).
				Padding(0, 1)

	styleCard = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colBorder).
			Padding(0, 1)

	styleCardFocus = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colFocus).
			Padding(0, 1)

	styleTitle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colInk)

	styleAccent = lipgloss.NewStyle().
			Bold(true).
			Foreground(colAccent)

	styleCoral = lipgloss.NewStyle().
			Bold(true).
			Foreground(colCoral)

	styleSub = lipgloss.NewStyle().
			Foreground(colSub)

	styleMuted = lipgloss.NewStyle().
			Foreground(colMuted)

	styleOK = lipgloss.NewStyle().
		Bold(true).
		Foreground(colEmerald)

	styleWarn = lipgloss.NewStyle().
			Bold(true).
			Foreground(colAmber)

	styleErr = lipgloss.NewStyle().
			Bold(true).
			Foreground(colCoral)

	styleSelected = lipgloss.NewStyle().
			Bold(true).
			Foreground(colInk).
			Background(colSelBg)

	styleKey = lipgloss.NewStyle().
			Bold(true).
			Foreground(colInk)

	styleFooter = lipgloss.NewStyle().
			Foreground(colMuted)
)
