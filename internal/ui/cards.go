package ui

import (
	"strings"

	"github.com/Anthony50102/ephor/internal/core"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// The middle pane is a column of cards. With the middle pane focused, j/k
// step between them and enter opens a project or thread card, or expands any
// other card in place.

type cardKind int

const (
	cardExpand  cardKind = iota // enter shows more
	cardSession                 // enter shows more; selecting it selects the session
	cardProject                 // enter opens the project
	cardThread                  // enter opens the thread
)

type cardRef struct {
	id         string
	kind       cardKind
	key        string // session key for cardSession
	pid, tid   string
	start, end int // line range in the page, end exclusive
}

// page is the middle pane before scrolling.
type page struct {
	lines   []string
	cards   []cardRef
	selLine int // line of the selected session when the list is inline, or -1
}

func (p *page) add(ls ...string) { p.lines = append(p.lines, ls...) }

// addCard appends a card's lines and records where they are.
func (p *page) addCard(c cardRef, ls []string) {
	c.start = len(p.lines)
	p.lines = append(p.lines, ls...)
	c.end = len(p.lines)
	p.cards = append(p.cards, c)
}

// addPart appends lines built elsewhere along with the cards inside them,
// whose ranges are relative to those lines.
func (p *page) addPart(ls []string, cs []cardRef) {
	base := len(p.lines)
	for _, c := range cs {
		c.start += base
		c.end += base
		p.cards = append(p.cards, c)
	}
	p.lines = append(p.lines, ls...)
}

// panelFocused reports whether panel f has active keyboard focus (and Ephor's
// own terminal pane is focused).
func (m Model) panelFocused(f focus) bool {
	return !m.blurred && m.focus == f
}

// cardSel reports whether the card is the highlighted one.
func (m Model) cardSel(id string) bool {
	return m.panelFocused(focusCenter) && m.cardID == id && m.mode == modeNormal
}

// cardBorder is a frame color, turned blue when the card is highlighted.
func (m Model) cardBorder(id string, c lipgloss.Color) lipgloss.Color {
	if m.cardSel(id) {
		return cBlue
	}
	return c
}

// cardBg is a raised card's background, the selection color when highlighted.
func (m Model) cardBg(id string) lipgloss.Color {
	if m.cardSel(id) {
		return cSelection
	}
	return cRaised
}

func (m Model) open(id string) bool { return m.expanded[id] }

func (m Model) cardIndex(cs []cardRef) int {
	for i, c := range cs {
		if c.id == m.cardID {
			return i
		}
	}
	return -1
}

// moveCard highlights the card delta steps away and scrolls it into view.
// With nothing highlighted it starts from the first card on screen.
func (m *Model) moveCard(delta int) {
	l := m.layout()
	pg := m.centerPage(l)
	if len(pg.cards) == 0 {
		m.scrollCenter(delta)
		return
	}
	i := m.cardIndex(pg.cards)
	if i >= 0 {
		i = max(0, min(len(pg.cards)-1, i+delta))
	} else {
		off := clampOff(m.centerOff, len(pg.lines), l.bodyH)
		base := len(pg.cards) - 1
		for j, c := range pg.cards {
			if c.start >= off {
				base = j
				break
			}
		}
		i = max(0, min(len(pg.cards)-1, base+delta))
	}
	m.highlight(pg.cards[i])
}

// selectCard highlights card idx (clamped) in the middle pane.
func (m *Model) selectCard(idx int) {
	l := m.layout()
	pg := m.centerPage(l)
	if len(pg.cards) == 0 {
		return
	}
	m.highlight(pg.cards[max(0, min(len(pg.cards)-1, idx))])
}

func (m *Model) firstCard() {
	m.cardID = ""
	m.centerOff = 0
	m.selectCard(0)
}

func (m *Model) lastCard() {
	l := m.layout()
	pg := m.centerPage(l)
	if len(pg.cards) == 0 {
		m.scrollCenter(1 << 20)
		return
	}
	m.highlight(pg.cards[len(pg.cards)-1])
}

// highlight selects a card, selects its session, and scrolls it into view.
func (m *Model) highlight(c cardRef) {
	m.cardID = c.id
	if c.kind == cardSession {
		if _, ok := m.sessionByKey(c.key); ok {
			m.syncSelectionTo(c.key)
		}
	}
	m.followCard()
}

// ensureCard highlights the first visible card if none (or a stale one) is
// highlighted, so entering the middle pane always gives immediate feedback.
func (m *Model) ensureCard() {
	l := m.layout()
	pg := m.centerPage(l)
	if len(pg.cards) == 0 {
		m.cardID = ""
		return
	}
	if m.cardIndex(pg.cards) >= 0 {
		return
	}
	off := clampOff(m.centerOff, len(pg.lines), l.bodyH)
	i := len(pg.cards) - 1
	for j, c := range pg.cards {
		if c.start >= off {
			i = j
			break
		}
	}
	m.highlight(pg.cards[i])
}

// followCard scrolls so the highlighted card is on screen, keeping its top
// visible when it is taller than the pane and clear of scroll banners.
func (m *Model) followCard() {
	l := m.layout()
	pg := m.centerPage(l)
	i := m.cardIndex(pg.cards)
	if i < 0 {
		return
	}
	c := pg.cards[i]
	total := len(pg.lines)
	off := clampOff(m.centerOff, total, l.bodyH)
	// When scrolled down, row 0 shows the up-banner; when more lines sit below,
	// the last row shows the down-banner.
	visRows := func(o int) int {
		r := l.bodyH
		if o > 0 {
			r--
		}
		if o+r < total {
			r--
		}
		return max(1, r)
	}
	top := max(0, c.start-1)
	if top < off {
		off = top
	} else if vr := visRows(off); c.end > off+vr {
		// Scroll down enough to show the card's bottom, without hiding its top.
		want := c.end - max(1, l.bodyH-2)
		if want+l.bodyH-1 >= total {
			want = c.end - max(1, l.bodyH-1)
		}
		off = min(top, want)
	}
	m.centerOff = clampOff(off, total, l.bodyH)
}

// enterCard opens a project or thread card, or expands any other card.
func (m Model) enterCard() (tea.Model, tea.Cmd) {
	pg := m.centerPage(m.layout())
	i := m.cardIndex(pg.cards)
	if i < 0 {
		m.moveCard(0)
		return m, nil
	}
	c := pg.cards[i]
	switch c.kind {
	case cardProject:
		m.selectSide(sideItem{kind: sideProject, pid: c.pid})
		m.focus = focusCenter
	case cardThread:
		m.selectSide(sideItem{kind: sideThread, pid: c.pid, tid: c.tid})
		m.focus = focusCenter
	default:
		if m.expanded[c.id] {
			delete(m.expanded, c.id)
		} else {
			m.expanded[c.id] = true
		}
		m.followCard()
		if m.expanded[c.id] && strings.HasPrefix(c.id, "res:") {
			return m, m.maybeKube(false)
		}
	}
	return m, nil
}

// ---- panels ----

func (m *Model) toggleSide() {
	if m.overlayMode() {
		if m.focus == focusSide {
			m.focus = focusCenter
			m.ensureCard()
		} else {
			m.focus = focusSide
		}
		return
	}
	m.hideSide = !m.hideSide
	m.fixFocus()
}

func (m *Model) toggleRight() {
	if m.overlayMode() {
		if m.focus == focusSessions {
			m.focus = focusCenter
			m.ensureCard()
		} else {
			m.focus = focusSessions
		}
		return
	}
	m.hideRight = !m.hideRight
	m.fixFocus()
}

// toggleZen switches between the 3-column split and full-width overlay drawer
// mode on wide terminals. On narrow terminals overlay mode is always active,
// so space z dismisses any open drawer.
func (m *Model) toggleZen() {
	if m.width < wideEnough {
		if m.focus != focusCenter {
			m.focus = focusCenter
			m.ensureCard()
		}
		m.setStatus("Overlay layout is automatic on narrow screens (h/l or space e/l open drawers).")
		return
	}
	m.zen = !m.zen
	if m.zen {
		m.focus = focusCenter
		m.ensureCard()
	} else {
		m.hideSide, m.hideRight = false, false
		m.fixFocus()
	}
}

func (m *Model) fixFocus() {
	if !m.overlayMode() && m.focus == focusSide && m.hideSide {
		m.focus = focusCenter
	}
	if m.focus == focusCenter {
		m.ensureCard()
	}
	m.followCard()
}

// focusLeft and focusRight move between panes like ctrl-w h and ctrl-w l.
// In overlay mode they open or close the left/right drawers over the center.
func (m *Model) focusLeft() {
	switch m.focus {
	case focusSessions:
		m.focus = focusCenter
		m.ensureCard()
	case focusCenter:
		if m.overlayMode() || !m.hideSide {
			m.focus = focusSide
		}
	}
}

func (m *Model) focusRight() {
	switch m.focus {
	case focusSide:
		m.focus = focusCenter
		m.ensureCard()
	case focusCenter:
		m.focus = focusSessions
	}
}

// navigate is ctrl-h/j/k/l, as vim-tmux-navigator does it in Vim: move
// between panels, and past the edge move to the neighboring tmux pane.
// In overlay mode, closing an open drawer takes one step; from the full-width
// center brief, ctrl-l jumps straight to a docked tmux pane. With an agent
// docked, ctrl-l goes to it from any panel.
func (m *Model) navigate(a action) {
	if a == aNavRight {
		m.recoverDocked()
	}
	l := m.layout()
	edge := false
	switch a {
	case aNavLeft:
		if l.overlay {
			edge = m.focus != focusSessions
		} else {
			edge = m.focus == focusSide || m.focus == focusCenter && m.hideSide
		}
	case aNavRight:
		switch {
		case m.docked != "":
			// A docked agent sits to the right of Ephor, so ctrl-l goes
			// straight to it from any panel. An open drawer closes so Ephor
			// is tidy when you come back.
			edge = true
			if l.overlay && m.focus != focusCenter {
				m.focus = focusCenter
				m.ensureCard()
			}
		case l.overlay:
			edge = m.focus != focusSide
		default:
			edge = m.focus == focusSessions || m.focus == focusCenter && !l.wide
		}
	default:
		edge = true
	}
	if !edge {
		if a == aNavLeft {
			m.focusLeft()
		} else {
			m.focusRight()
		}
		return
	}
	if m.opt.SelectPane == nil {
		return
	}
	dir := map[action]string{aNavLeft: "L", aNavRight: "R", aNavDown: "D", aNavUp: "U"}[a]
	if err := m.opt.SelectPane(dir); err != nil {
		m.setErr(err)
	}
}

// expandedSession is the extra detail an expanded session card shows.
func (m Model) expandedSession(s core.Session, w int) []string {
	lines := []string{"", sLine.Render(strings.Repeat("─", w))}
	return append(lines, m.detailFor(s, w, true)...)
}
