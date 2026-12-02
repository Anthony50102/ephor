package ui

import (
	"fmt"
	"time"

	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/store"
)

// A session is unread when it finished a turn after you last looked at it.
// Looking means docking it, jumping to it, typing to it, or having its pane
// on screen in an attached tmux session. U marks sessions read without
// opening them.

func (m Model) isUnread(s core.Session) bool {
	if m.st == nil {
		return false
	}
	return core.Unread(s, m.st.SeenAt(s.Key), m.opt.Now())
}

func (m Model) unreadIn(sc sideItem) int {
	n := 0
	for _, s := range m.sessionsIn(sc) {
		if m.isUnread(s) {
			n++
		}
	}
	return n
}

// seenStamp is the time recorded when you look at s: now, or the session's
// latest activity if its log runs slightly ahead of the local clock.
func seenStamp(s core.Session, now time.Time) time.Time {
	if s.Info.UpdatedAt.After(now) {
		return s.Info.UpdatedAt
	}
	return now
}

// markSeen records that you looked at ss. It writes the state file only when
// a session has something newer than its last seen time, so watching a
// session that keeps working does not rewrite the file every refresh.
func (m *Model) markSeen(ss ...core.Session) int {
	if m.st == nil {
		return 0
	}
	now := m.opt.Now()
	var due []core.Session
	for _, s := range ss {
		if s.Key == "" || s.Offline {
			continue
		}
		if s.Info.UpdatedAt.After(m.st.SeenAt(s.Key)) {
			due = append(due, s)
		}
	}
	if len(due) == 0 {
		return 0
	}
	n := 0
	m.change(func(st *store.State) error {
		for _, s := range due {
			if st.MarkSeen(s.Key, seenStamp(s, now)) {
				n++
			}
		}
		return nil
	})
	return n
}

// autoSeen marks unread sessions read once they are on screen: docked beside
// Ephor, or the active pane of the active window in an attached tmux session.
func (m *Model) autoSeen() {
	var seen []core.Session
	for _, s := range m.sessions {
		if !m.isUnread(s) {
			continue
		}
		if (m.docked != "" && s.Pane.PaneID == m.docked) || s.Pane.OnScreen() {
			seen = append(seen, s)
		}
	}
	m.markSeen(seen...)
}

// markReadAction is U: mark the focused session, thread, or project read.
func (m *Model) markReadAction() {
	tgt, ok := m.holdTargetFor()
	if !ok {
		m.setStatus("Select a project, thread, or session first.")
		return
	}
	var unread []core.Session
	for _, s := range tgt.sessions {
		if m.isUnread(s) {
			unread = append(unread, s)
		}
	}
	if len(unread) == 0 {
		m.setStatus("Nothing unread in " + tgt.label + ".")
		return
	}
	m.markSeen(unread...)
	if len(unread) == 1 {
		m.setStatus("Marked " + unread[0].Title() + " read.")
	} else {
		m.setStatus(fmt.Sprintf("Marked %s read in %s.", plural(len(unread), "session"), tgt.label))
	}
}

// markAllRead is :read all.
func (m *Model) markAllRead() {
	var unread []core.Session
	for _, s := range m.sessions {
		if m.isUnread(s) {
			unread = append(unread, s)
		}
	}
	if len(unread) == 0 {
		m.setStatus("Nothing unread.")
		return
	}
	m.markSeen(unread...)
	m.setStatus(fmt.Sprintf("Marked %s read.", plural(len(unread), "session")))
}

func (m *Model) stepUnread(dir int) {
	m.stepTo(dir, m.isUnread, "Nothing unread.")
}
