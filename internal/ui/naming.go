package ui

import (
	"strings"
	"time"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/procs"
	"github.com/Anthony50102/ephor/internal/store"
	"github.com/Anthony50102/ephor/internal/tmux"
)

// Sessions filed under a project are named after it, so anyone listing tmux
// windows or agent sessions (including other agents) can see what each one
// is part of. A session "pt serving" in Nabu › Serving becomes
// "Nabu › Serving · pt serving", and its tmux window "Nabu/Serving: pt serving".
//
// tmux windows are renamed directly. Agents are renamed by typing their own
// /rename command, which both Copilot CLI and Claude Code support, but only
// when nobody could be typing there: the agent is idle at an empty prompt and
// its pane is not docked or on screen. Otherwise Ephor tries again later.

const (
	nameSep = " · "
	// renameRetry is how long to wait before retyping /rename for a session
	// whose name did not change, and renameRecheck how long to wait before
	// looking at a busy session's prompt again.
	renameRetry   = 2 * time.Minute
	renameRecheck = 30 * time.Second
	// maxRenamesPerRefresh limits how many agents get typed into at once.
	maxRenamesPerRefresh = 3
	windowNameMax        = 32
)

type renameTry struct {
	name  string
	at    time.Time
	typed bool
}

// isPlaceName reports whether name is a project or "Project › Thread" name.
func (m Model) isPlaceName(name string) bool {
	if name == "" {
		return false
	}
	for _, p := range m.st.Projects {
		if name == p.Name {
			return true
		}
		for _, t := range p.Threads {
			if name == p.Name+" › "+t.Name {
				return true
			}
		}
	}
	return false
}

// sessionBase is the session's name without Ephor's project prefix.
func (m Model) sessionBase(s core.Session) string {
	name := strings.TrimSpace(s.Info.Name)
	if rec, ok := m.st.AutoNames[s.Key]; ok && name == rec.Name {
		return rec.Base
	}
	if m.isPlaceName(name) {
		return ""
	}
	if i := strings.Index(name, nameSep); i > 0 && m.isPlaceName(name[:i]) {
		return strings.TrimSpace(name[i+len(nameSep):])
	}
	return name
}

// desiredName is the agent session name Ephor wants for s, and whether it
// wants one at all. Unassigned sessions that Ephor named earlier get their
// prefix removed; other unassigned sessions are left alone.
func (m Model) desiredName(s core.Session, base string) (string, bool) {
	if a, ok := m.assignment(s); ok {
		place := m.placeName(a.Project, a.Thread)
		if base == "" {
			return place, true
		}
		return place + nameSep + base, true
	}
	if _, had := m.st.AutoNames[s.Key]; had && base != "" {
		return base, true
	}
	return "", false
}

// desiredWindow is the tmux window name for s, or "" to leave it alone.
func (m Model) desiredWindow(s core.Session, base string) string {
	a, ok := m.assignment(s)
	if !ok {
		if _, had := m.st.AutoNames[s.Key]; had {
			return clipName(base)
		}
		return ""
	}
	p := m.st.Project(a.Project)
	thread := ""
	if t := p.Thread(a.Thread); t != nil {
		thread = t.Name
	}
	return windowLabel(p.Name, thread, base)
}

// windowLabel is a compact window name: "Project/Thread: base".
func windowLabel(project, thread, base string) string {
	w := project
	if thread != "" {
		w += "/" + thread
	}
	if base != "" {
		w += ": " + base
	}
	return clipName(w)
}

func clipName(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > windowNameMax {
		return strings.TrimSpace(string(r[:windowNameMax-1])) + "…"
	}
	return string(r)
}

// composerEmpty reports whether the agent's input prompt is visible and
// empty, so typing a command cannot mix with a draft. A vim-mode composer
// must be in insert mode, or the typed text would run as vim commands.
func composerEmpty(screen string) bool {
	if strings.Contains(screen, "-- NORMAL --") || strings.Contains(screen, "-- VISUAL --") {
		return false
	}
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-10; i-- {
		l := strings.Trim(lines[i], " │┃\t")
		for _, prompt := range []string{"❯", ">"} {
			if strings.HasPrefix(l, prompt) {
				return strings.TrimSpace(strings.TrimPrefix(l, prompt)) == ""
			}
		}
	}
	return false
}

// readyForRename reports whether typing /rename into s is safe right now.
func (m Model) readyForRename(s core.Session) bool {
	if m.opt.Type == nil || m.opt.Screen == nil {
		return false
	}
	if s.Kind != procs.Copilot && s.Kind != procs.Claude {
		return false
	}
	if s.Info.State != agents.Ready || s.Info.Scheduled != "" {
		return false
	}
	if s.Pane.PaneID == "" || s.Pane.OnScreen() || s.Pane.PaneID == m.docked || s.Pane.PaneID == m.replyPane {
		return false
	}
	screen, err := m.opt.Screen(s.Pane.PaneID)
	return err == nil && composerEmpty(screen)
}

// reconcileNames brings tmux window names and agent session names in line
// with each session's project and thread.
func (m *Model) reconcileNames() {
	if m.st == nil || m.st.NoAutoName || !m.loaded {
		return
	}
	now := m.opt.Now()
	typed := 0
	var learned map[string]store.AutoName
	for _, s := range m.sessions {
		if s.Offline || s.Info.ID == "" || s.Remote != nil {
			continue
		}
		base := m.sessionBase(s)
		want, ok := m.desiredName(s, base)
		if !ok {
			continue
		}
		m.renameWindow(s, m.desiredWindow(s, base))

		if strings.TrimSpace(s.Info.Name) == want {
			if rec, had := m.st.AutoNames[s.Key]; !had || rec.Name != want || rec.Base != base {
				if learned == nil {
					learned = map[string]store.AutoName{}
				}
				learned[s.Key] = store.AutoName{Base: base, Name: want}
			}
			continue
		}
		if typed >= maxRenamesPerRefresh {
			continue
		}
		if t, ok := m.renameTry[s.Key]; ok && t.name == want {
			wait := renameRecheck
			if t.typed {
				wait = renameRetry
			}
			if now.Sub(t.at) < wait {
				continue
			}
		}
		if !m.readyForRename(s) {
			m.renameTry[s.Key] = renameTry{name: want, at: now}
			continue
		}
		if err := m.opt.Type(s.Pane.PaneID, "/rename "+want); err != nil {
			m.renameTry[s.Key] = renameTry{name: want, at: now}
			continue
		}
		m.renameTry[s.Key] = renameTry{name: want, at: now, typed: true}
		typed++
	}
	if learned != nil {
		m.change(func(st *store.State) error {
			if st.AutoNames == nil {
				st.AutoNames = map[string]store.AutoName{}
			}
			for k, v := range learned {
				st.AutoNames[k] = v
			}
			return nil
		})
	}
}

// renameWindow renames the session's tmux window when it is the agent's own
// window. A docked pane sits in Ephor's window, so its saved return name is
// updated instead; windows the agent shares with other panes are left alone.
func (m *Model) renameWindow(s core.Session, name string) {
	if name == "" || name == s.Pane.WindowName {
		return
	}
	if s.Pane.PaneID != "" && s.Pane.PaneID == m.docked {
		key := "home:" + s.Key
		if m.renameTry[key].name == name || m.opt.SetHomeName == nil {
			return
		}
		if m.opt.SetHomeName(s.Pane.PaneID, name) == nil {
			m.renameTry[key] = renameTry{name: name, at: m.opt.Now()}
		}
		return
	}
	if s.Pane.WindowPanes > 1 && s.Pane.SessionName != tmux.PoolSession {
		return
	}
	if m.opt.RenameWindow != nil && s.Pane.WindowID != "" {
		_ = m.opt.RenameWindow(s.Pane.WindowID, name)
	}
}

// labelSessions shows each session under the name it had before Ephor
// added the project prefix, since Ephor's own views already say where a
// session is filed.
func (m *Model) labelSessions() {
	if m.st == nil {
		return
	}
	for i := range m.sessions {
		s := &m.sessions[i]
		s.Label = ""
		if base := m.sessionBase(*s); base != "" && base != strings.TrimSpace(s.Info.Name) {
			s.Label = base
		}
	}
}

func (m *Model) setAutoName(on bool) {
	off := !on
	m.change(func(st *store.State) error {
		st.NoAutoName = off
		return nil
	})
	if on {
		m.setStatus("Naming sessions after their project and thread (:set noautoname to stop)")
	} else {
		m.setStatus("Stopped renaming sessions (:set autoname to resume)")
	}
}
