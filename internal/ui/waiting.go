package ui

import (
	"strings"
	"time"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/core"
)

// A working session is either actually doing something (mid-turn), or only
// waiting: idle until its next scheduled check-in, or until a background
// command finishes. Both still count as busy, so neither shows as follow up,
// but the waiting kind gets a clock-face glyph and says what it waits for.

const waitGlyph = "◷"

// schedNote says what a working session is scheduled to do: "every 20m ·
// next in 7m" while it waits for a check-in, "background job" while it waits
// on a command, or just the cadence while a check-in is running.
func schedNote(s core.Session, now time.Time) string {
	if s.Info.Scheduled == "" {
		return ""
	}
	if s.Info.Scheduled == "background" {
		if s.Waiting(now) {
			return "background job"
		}
		return ""
	}
	var parts []string
	if s.Info.Scheduled != "scheduled" {
		parts = append(parts, s.Info.Scheduled)
	}
	if s.Waiting(now) {
		if n := core.UntilNext(s.Info.NextCheck, now); n != "" {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " · ")
}

// sessDot is a session's status glyph.
func sessDot(s core.Session, now time.Time) string {
	if s.Waiting(now) {
		return sGreen.Render(waitGlyph)
	}
	return dot(s.State(now))
}

// sessWord is a session's state word with its schedule.
func sessWord(s core.Session, now time.Time) string {
	st := s.State(now)
	if st != agents.Working {
		return stateWord(st)
	}
	w := stateWord(st)
	if s.Waiting(now) {
		w = sMuted.Render("scheduled")
		if s.Info.Scheduled == "background" {
			w = sMuted.Render("waiting")
		}
	}
	if n := schedNote(s, now); n != "" {
		w += sSubtle.Render(" · " + n)
	}
	return w
}

// allWaiting reports whether a group's working sessions are all only
// waiting, so the group as a whole is idle until a check-in.
func allWaiting(r core.Rollup) bool {
	return r.State == agents.Working && r.Working == 0 && r.Waiting > 0
}

// rollDot is a group's status glyph.
func rollDot(r core.Rollup) string {
	if allWaiting(r) {
		return sGreen.Render(waitGlyph)
	}
	return dot(r.State)
}

// rollWord is a group's state word.
func rollWord(r core.Rollup) string {
	if allWaiting(r) {
		return sMuted.Render("scheduled")
	}
	return stateWord(r.State)
}
