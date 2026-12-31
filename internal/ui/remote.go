package ui

import (
	"context"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/remote"
	"github.com/Anthony50102/ephor/internal/store"
	"github.com/Anthony50102/ephor/internal/tmux"
)

// Sessions on other machines. While a machine's shell is connected, Ephor
// asks the machine's own ephor for its sessions every remoteEvery, through
// the shell's shared ssh connection, and shows them beside local ones in
// the project and thread the shell was opened from. enter or v opens a
// window attached to the session in the machine's tmux; i types to it.
// Nothing here logs in or starts a tunnel: no connected shell, no polling.

const (
	remoteEvery   = 10 * time.Second
	remoteTimeout = 15 * time.Second
	// attachPrefix starts the shell tag of a window attached to a session
	// on a machine, so it is never mistaken for the machine's own shell.
	attachPrefix = "attach:"
)

// remoteMachine is what the last poll of one machine found.
type remoteMachine struct {
	host string
	ss   []core.Session
	err  error
}

type remoteMsg struct {
	got map[string]remoteMachine // by machine shell key
}

// machineName is the machine's name from its shell key, the escaped cloud
// resource ID (kind, NUL, name, ...).
func machineName(key string) string {
	id, err := url.QueryUnescape(key)
	if err != nil {
		return key
	}
	parts := strings.Split(id, "\x00")
	if len(parts) > 1 && parts[1] != "" {
		return parts[1]
	}
	return id
}

// maybeRemote polls the machines whose shells are connected, at most every
// remoteEvery unless force is set.
func (m *Model) maybeRemote(force bool) tea.Cmd {
	if m.opt.ListRemote == nil || m.remoteBusy {
		return nil
	}
	now := m.opt.Now()
	if !force && now.Sub(m.remoteAt) < remoteEvery {
		return nil
	}
	m.remoteAt = now
	type target struct{ key, ctl string }
	var ts []target
	for key, sh := range m.shells {
		if sh.PaneID == "" || strings.HasPrefix(key, attachPrefix) {
			continue
		}
		ctl := ctlPath(m.opt.ShellDir, key)
		if ctl == "" {
			continue
		}
		if _, err := os.Stat(ctl); err != nil {
			continue
		}
		ts = append(ts, target{key, ctl})
	}
	if len(ts) == 0 {
		if len(m.remote) == 0 {
			return nil
		}
		return func() tea.Msg { return remoteMsg{got: map[string]remoteMachine{}} }
	}
	m.remoteBusy = true
	list, saved := m.opt.ListRemote, m.opt.SavedShells
	return func() tea.Msg {
		places := map[string]store.SavedShell{}
		if saved != nil {
			for _, sh := range saved() {
				places[sh.Key] = sh
			}
		}
		got := map[string]remoteMachine{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, t := range ts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), remoteTimeout)
				defer cancel()
				l, err := list(ctx, t.ctl)
				rm := remoteMachine{host: machineName(t.key), err: err}
				sv := places[t.key]
				for _, rs := range l.Sessions {
					rm.ss = append(rm.ss, core.Session{
						Key: rs.Key, Kind: rs.Kind, Info: rs.Info,
						Pane: tmux.Pane{WindowName: rs.Window},
						Remote: &core.Remote{Machine: t.key, Host: rm.host, Ctl: t.ctl, Pane: rs.Pane,
							Target: rs.Where, Project: sv.Project, Thread: sv.Thread},
					})
				}
				mu.Lock()
				got[t.key] = rm
				mu.Unlock()
			}()
		}
		wg.Wait()
		return remoteMsg{got: got}
	}
}

func (m *Model) gotRemote(msg remoteMsg) {
	m.remoteBusy = false
	m.remote = msg.got
	m.mergeSessions()
	core.ApplyHolds(m.sessions, m.st.Holds)
	m.syncSelection()
	m.autoSeen()
	m.labelSessions()
}

// mergeSessions rebuilds the session list from local discovery and the
// last poll of each machine whose shell is still open. A key seen locally
// wins over the same key on a machine.
func (m *Model) mergeSessions() {
	out := append([]core.Session(nil), m.local...)
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		seen[s.Key] = true
	}
	keys := make([]string, 0, len(m.remote))
	for k := range m.remote {
		if m.shells != nil {
			if sh, ok := m.shells[k]; !ok || sh.PaneID == "" {
				continue
			}
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, s := range m.remote[k].ss {
			if seen[s.Key] {
				continue
			}
			seen[s.Key] = true
			out = append(out, s)
		}
	}
	m.sessions = out
}

// attachKey tags the window attached to a session on a machine.
func attachKey(s core.Session) string {
	return attachPrefix + s.Remote.Machine + "/" + url.QueryEscape(s.Key)
}

// paneOf is the local pane that shows s: its own pane, or for a session on
// a machine the window attached to it, if one is open.
func (m Model) paneOf(s core.Session) string {
	if s.Remote == nil {
		return s.Pane.PaneID
	}
	if sh, ok := m.shells[attachKey(s)]; ok {
		return sh.PaneID
	}
	return ""
}

// oneLine flattens text for a place that must stay on one line, such as a
// comment in a generated script.
func oneLine(s string) string {
	return strings.Join(strings.Fields(remote.Clean(s)), " ")
}

// writeAttachScript writes the script that keeps a window attached to s in
// its machine's tmux, reconnecting through the machine shell's connection
// when it drops. It never logs in by itself: with the shell closed it waits.
func (m Model) writeAttachScript(s core.Session) (string, error) {
	r := s.Remote
	if !remote.ValidPane(r.Pane) {
		return "", fmt.Errorf("%s has no usable pane on %s", s.Title(), r.Host)
	}
	if m.opt.ShellDir == "" {
		return "", fmt.Errorf("no state directory for shell scripts")
	}
	if err := os.MkdirAll(m.opt.ShellDir, 0o700); err != nil {
		return "", err
	}
	args := remote.MuxArgs(r.Ctl, true, remote.AttachCommand(r.Pane))
	for i, a := range args {
		args[i] = remote.Quote(a)
	}
	h := fnv.New32a()
	h.Write([]byte(attachKey(s)))
	path := filepath.Join(m.opt.ShellDir, fmt.Sprintf("attach-%08x.sh", h.Sum32()))
	title := oneLine(s.Title() + " on " + r.Host)
	if err := os.WriteFile(path, []byte(reconnectScript(title, login{ssh: "ssh " + strings.Join(args, " ")})), 0o700); err != nil {
		return "", err
	}
	return path, nil
}

// tmuxText makes text from a machine safe for a tmux window name: tmux
// expands #{...} formats there, and #(...) runs a command on this machine.
func tmuxText(s string) string { return strings.ReplaceAll(oneLine(s), "#", "") }

// remoteWindow names the attached window after the session's place.
func (m Model) remoteWindow(s core.Session) string {
	base := tmuxText(s.Title() + " @" + s.Remote.Host)
	if a, ok := m.assignment(s); ok {
		if p := m.st.Project(a.Project); p != nil {
			thread := ""
			if t := p.Thread(a.Thread); t != nil {
				thread = t.Name
			}
			return windowLabel(p.Name, thread, base)
		}
	}
	return clipName(base)
}

// openRemote returns the window attached to s, opening one in the agents
// session when there is none. A reused window that is back at its prompt
// (you detached, or the machine's pane changed) is attached again.
func (m *Model) openRemote(s core.Session, before func(string) error) (string, error) {
	key := attachKey(s)
	if sh, ok := m.shells[key]; ok && sh.PaneID != "" && (m.opt.PaneExists == nil || m.opt.PaneExists(sh.PaneID)) {
		if before != nil {
			if err := before(sh.PaneID); err != nil {
				return sh.PaneID, err
			}
		}
		if m.opt.Type != nil && m.opt.PaneIdle != nil && m.opt.PaneIdle(sh.PaneID) {
			if path, err := m.writeAttachScript(s); err == nil {
				_ = m.opt.Type(sh.PaneID, runScript(path))
			}
		}
		return sh.PaneID, nil
	}
	path, err := m.writeAttachScript(s)
	if err != nil {
		return "", err
	}
	return m.launchShell(key, m.remoteWindow(s), runScript(path), "", before)
}

// jumpRemote is enter on a session on a machine.
func (m *Model) jumpRemote(s core.Session) {
	pane, err := m.openRemote(s, m.opt.Show)
	switch {
	case pane == "":
		m.setErr(err)
		return
	case err != nil:
		m.setErr(fmt.Errorf("%s on %s: %w", s.Title(), s.Remote.Host, err))
		return
	}
	m.markSeen(s)
	if m.opt.Show == nil {
		m.setStatus(fmt.Sprintf("Opened %s from %s in %s (%s).", s.Title(), s.Remote.Host, tmux.PoolSession, pane))
		return
	}
	m.setStatus("Switched to " + s.Title() + " on " + s.Remote.Host + ". Press the tmux prefix twice to reach the machine's tmux.")
}

// dockRemote is v on a session on a machine: dock its attached window, or
// send it back when it is docked already.
func (m *Model) dockRemote(s core.Session) {
	if m.docked != "" {
		was := m.docked
		if !m.undock() || m.paneOf(s) == was {
			return
		}
	}
	pane, err := m.openRemote(s, m.opt.Dock)
	if pane == "" {
		m.setErr(err)
		return
	}
	m.docked, m.dockedTitle, m.dockedAt, m.blurred = pane, oneLine(s.Title()), m.opt.Now(), true
	if err != nil {
		m.setErr(fmt.Errorf("%s on %s: %w", s.Title(), s.Remote.Host, err))
		return
	}
	m.markSeen(s)
	if m.overlayMode() && m.focus == focusSessions {
		m.focus = focusCenter
		m.ensureCard()
	}
	m.setStatus("Docked " + s.Title() + " from " + s.Remote.Host + ". v sends it back, V undocks from anywhere.")
}

// remoteMark sums up a machine's sessions for its shell row.
func (m Model) remoteMark(key string) string {
	rm, ok := m.remote[key]
	switch {
	case !ok:
		return ""
	case rm.err != nil:
		return sRed.Render("⚠ "+shortErr(rm.err)) + "  "
	case len(rm.ss) == 0:
		return sSubtle.Render("no agents") + "  "
	}
	return sTeal.Render(plural(len(rm.ss), "agent")) + "  "
}

func shortErr(err error) string {
	s := oneLine(err.Error())
	if i := strings.Index(s, ";"); i > 0 {
		s = s[:i]
	}
	if len(s) > 60 {
		s = s[:59] + "…"
	}
	return s
}

// sentMsg reports typing to a session on a machine, which runs in the
// background because it is a round trip over ssh.
type sentMsg struct {
	title string
	enter bool // only Enter was pressed
	err   error
}

func (m *Model) gotSent(msg sentMsg) {
	switch {
	case msg.err != nil:
		m.setErr(fmt.Errorf("typing to %s: %w", msg.title, msg.err))
	case msg.enter:
		m.setStatus("Pressed Enter in " + msg.title)
	default:
		m.setStatus("Sent to " + msg.title)
	}
}

// remoteScreen and remoteType read and type into a session's pane on its
// machine, for i.
func (m Model) remoteScreen(r *core.Remote) func(string) (string, error) {
	if m.opt.RemoteTmux == nil {
		return nil
	}
	c := m.opt.RemoteTmux(r.Ctl)
	pane := r.Pane
	return func(string) (string, error) { return c.Screen(pane) }
}

func (m Model) remoteType(r *core.Remote) func(string, string) error {
	if m.opt.RemoteTmux == nil {
		return nil
	}
	c := m.opt.RemoteTmux(r.Ctl)
	pane := r.Pane
	return func(_ string, text string) error { return c.Type(pane, text) }
}
