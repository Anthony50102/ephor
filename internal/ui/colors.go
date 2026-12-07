package ui

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// UpgradeColors turns on 24-bit color in terminals that support it without
// saying so. Windows Terminal and several macOS terminals set TERM to
// xterm-256color and leave COLORTERM unset, so color detection falls back to
// 256 colors and Ephor's palette is approximated. Inside tmux, tmux sets
// COLORTERM=truecolor itself, which is why Ephor looks right there.
func UpgradeColors(getenv func(string) string) {
	if trueColorTerminal(getenv) && lipgloss.ColorProfile() == termenv.ANSI256 {
		lipgloss.SetColorProfile(termenv.TrueColor)
	}
}

func trueColorTerminal(getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" {
		return false
	}
	if getenv("WT_SESSION") != "" {
		return true
	}
	switch getenv("TERM_PROGRAM") {
	case "iTerm.app", "WezTerm", "vscode", "ghostty", "Hyper", "Tabby":
		return true
	}
	return false
}
