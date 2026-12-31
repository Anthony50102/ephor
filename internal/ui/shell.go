package ui

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/Anthony50102/ephor/internal/cloud"
	"github.com/Anthony50102/ephor/internal/store"
	"github.com/Anthony50102/ephor/internal/tmux"
)

// Each machine or cluster gets at most one shell pane, tagged in tmux with
// the resource's key so Ephor finds it again. Like an agent, the shell lives
// in the background agents session and can be docked beside Ephor (v) or
// jumped to (s). A machine's shell keeps its connection open and reconnects
// by itself (see shellscript.go), and is remembered across reboots like a
// session: afterwards it shows as offline and R, v, or s starts it again.

// shellKey is the pane tag for a resource. Resource IDs separate their parts
// with NUL bytes, which cannot appear in a command line, so the ID is
// escaped.
func shellKey(r cloud.Row) string { return url.QueryEscape(r.ID()) }

// shellTitle names a resource's shell in the header and status line.
func shellTitle(r cloud.Row) string {
	return strings.ToLower(shortKind(r.Kind)) + " " + r.Name
}

// shellWindow names the shell's tmux window after the project or thread on
// screen, so the window list says which workstream the machine belongs to.
func (m Model) shellWindow(r cloud.Row) string {
	sc := m.scope()
	if p := m.st.Project(sc.pid); p != nil {
		thread := ""
		if t := p.Thread(sc.tid); t != nil {
			thread = t.Name
		}
		return windowLabel(p.Name, thread, shellTitle(r))
	}
	return clipName(shellTitle(r))
}

// shellFor is the live shell pane already open on r.
func (m Model) shellFor(r cloud.Row) (tmux.Shell, bool) {
	sh, ok := m.shells[shellKey(r)]
	if !ok || sh.PaneID == "" {
		return tmux.Shell{}, false
	}
	if m.opt.PaneExists != nil && !m.opt.PaneExists(sh.PaneID) {
		return tmux.Shell{}, false
	}
	return sh, true
}

// shellCommand is what to type to reach r. A machine gets its reconnecting
// script; a cluster gets a node listing with a node shell command ready to
// finish. script is the script's path, or "" for a cluster.
func (m Model) shellCommand(r cloud.Row) (cmd, pretype, script string, err error) {
	if isCluster(r) {
		a := strings.TrimSpace("kubectl " + kubeAccess(r))
		return a + " get nodes -L agentpool,karpenter.sh/nodepool,node.kubernetes.io/instance-type",
			a + " debug -it --image=" + debugImage + " node/", "", nil
	}
	l, ok := loginFor(r)
	if !ok {
		return "", "", "", fmt.Errorf("no way to log in to a %s", strings.ToLower(r.Kind))
	}
	path, err := m.writeShellScript(r, l)
	if err != nil {
		// Without a script, fall back to a one-shot login.
		return withKeepAlive(l.line(portOpen(l.port))), "", "", nil
	}
	return runScript(path), "", path, nil
}

// openShell returns r's shell pane, opening and logging in to a new one in
// the agents session when none exists. before runs on the pane before
// anything is typed, so docking or showing it happens first. A reused shell
// that is back at a local prompt (you typed exit, or it gave up) is started
// again.
func (m *Model) openShell(r cloud.Row, before func(string) error) (string, error) {
	key := shellKey(r)
	if sh, ok := m.shellFor(r); ok {
		if before != nil {
			if err := before(sh.PaneID); err != nil {
				return sh.PaneID, err
			}
		}
		if m.opt.Type != nil && m.opt.PaneIdle != nil && m.opt.PaneIdle(sh.PaneID) {
			if cmd, _, script, err := m.shellCommand(r); err == nil {
				_ = m.opt.Type(sh.PaneID, cmd)
				m.saveShell(r, script)
			}
		}
		return sh.PaneID, nil
	}
	cmd, pretype, script, err := m.shellCommand(r)
	if err != nil {
		return "", err
	}
	pane, err := m.launchShell(key, m.shellWindow(r), cmd, pretype, before)
	if pane != "" {
		m.saveShell(r, script)
		delete(m.offlineShells, key)
	}
	return pane, err
}

// launchShell opens a tagged shell window in the agents session.
func (m *Model) launchShell(key, window, cmd, pretype string, before func(string) error) (string, error) {
	if m.opt.Launch == nil {
		return "", fmt.Errorf("opening a shell needs tmux")
	}
	home, _ := os.UserHomeDir()
	var tagErr error
	tag := m.opt.TagShell
	req := LaunchReq{
		Session: tmux.PoolSession, Dir: home, Window: window,
		Command: cmd, Pretype: pretype,
		BeforeType: func(pane string) error {
			if tag != nil {
				tagErr = tag(pane, key)
			}
			if before != nil {
				return before(pane)
			}
			return nil
		},
	}
	pane, err := m.opt.Launch(req)
	if pane != "" {
		if m.shells == nil {
			m.shells = map[string]tmux.Shell{}
		}
		m.shells[key] = tmux.Shell{PaneID: pane}
	}
	if err == nil && tagErr != nil {
		err = fmt.Errorf("opened the shell, but could not tag it for reuse: %w", tagErr)
	}
	return pane, err
}

// saveShell remembers a machine shell so it can be started again after a
// reboot. Clusters and fallback one-shot logins have no script and are not
// kept.
func (m *Model) saveShell(r cloud.Row, script string) {
	if script == "" || m.opt.SaveShell == nil {
		return
	}
	sc := m.scope()
	m.opt.SaveShell(store.SavedShell{
		Key: shellKey(r), Title: shellTitle(r), Window: m.shellWindow(r),
		Script: script, Project: sc.pid, Thread: sc.tid, SeenAt: m.opt.Now(),
	})
}

// dockShell docks r's shell beside Ephor, or sends it back when it is the
// docked pane already.
func (m *Model) dockShell(r cloud.Row) {
	if m.opt.Dock == nil || m.opt.Undock == nil {
		m.setErr(fmt.Errorf("docking needs Ephor running inside tmux"))
		return
	}
	m.recoverDocked()
	sh, have := m.shellFor(r)
	if m.docked != "" {
		was := m.docked
		if !m.undock() || (have && sh.PaneID == was) {
			return
		}
	}
	pane, err := m.openShell(r, m.opt.Dock)
	if pane == "" {
		m.setErr(err)
		return
	}
	m.docked, m.dockedTitle, m.dockedAt, m.blurred = pane, shellTitle(r), m.opt.Now(), true
	if err != nil {
		m.setErr(fmt.Errorf("shell on %s: %w", r.Name, err))
		return
	}
	m.setStatus("Docked a shell on " + r.Name + " (tmux session ephor there; press the prefix twice for its tmux). v sends it back, V undocks from anywhere.")
}

// goToShell is s: switch to r's shell, opening one if needed.
func (m *Model) goToShell(r cloud.Row) {
	pane, err := m.openShell(r, m.opt.Show)
	switch {
	case pane == "":
		m.setErr(err)
	case err != nil:
		m.setErr(fmt.Errorf("shell on %s (%s %s): %w", r.Name, tmux.PoolSession, pane, err))
	case m.opt.Show == nil:
		m.setStatus(fmt.Sprintf("Opened a shell on %s in %s (%s).", r.Name, tmux.PoolSession, pane))
	default:
		m.setStatus("Switched to the shell on " + r.Name + ".")
	}
}

// shellMark tags a resource row that has a shell open, docked, or waiting
// to be started again after a reboot.
func (m Model) shellMark(r cloud.Row) string {
	key := shellKey(r)
	sh, ok := m.shells[key]
	switch {
	case ok && sh.PaneID != "" && sh.PaneID == m.docked:
		return sTeal.Render("⇄ docked") + "  " + m.remoteMark(key)
	case ok && sh.PaneID != "":
		return sTeal.Render("● shell") + "  " + m.remoteMark(key)
	}
	if _, off := m.offlineShells[key]; off {
		return sSubtle.Render("◌ shell") + "  "
	}
	return ""
}

// machineOff reports whether Azure says r is gone or not running, so there
// is no point reconnecting to it.
func machineOff(r cloud.Row) bool {
	if r.Gone() {
		return true
	}
	return r.Live != nil && (r.Live.State == "deallocated" || r.Live.State == "stopped")
}

// offlineShellsIn are the remembered shells opened from scope sc.
func (m Model) offlineShellsIn(sc sideItem) []store.SavedShell {
	var out []store.SavedShell
	for _, sh := range m.offlineShells {
		switch sc.kind {
		case sideProject:
			if sh.Project != sc.pid {
				continue
			}
		case sideThread:
			if sh.Project != sc.pid || sh.Thread != sc.tid {
				continue
			}
		case sideInbox:
			if m.st.Project(sh.Project) != nil {
				continue
			}
		}
		out = append(out, sh)
	}
	return out
}

// restoreShells starts again the remembered shells in scope sc whose
// machines are still running, returning how many started and how many were
// skipped because the machine is off or the script is gone.
func (m *Model) restoreShells(sc sideItem) (started, skipped int, firstErr error) {
	rows, _ := m.cloudRows(m.sessions)
	byKey := map[string]cloud.Row{}
	for _, r := range rows {
		byKey[shellKey(r)] = r
	}
	for _, sh := range m.offlineShellsIn(sc) {
		if r, ok := byKey[sh.Key]; ok && machineOff(r) {
			skipped++
			continue
		}
		if _, err := os.Stat(sh.Script); err != nil {
			skipped++
			continue
		}
		pane, err := m.launchShell(sh.Key, sh.Window, runScript(sh.Script), "", nil)
		if pane == "" {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		started++
		delete(m.offlineShells, sh.Key)
		if m.opt.SaveShell != nil {
			sh.SeenAt = m.opt.Now()
			m.opt.SaveShell(sh)
		}
	}
	return started, skipped, firstErr
}

// dismissShells forgets the remembered shells in scope sc.
func (m *Model) dismissShells(sc sideItem) int {
	var keys []string
	for _, sh := range m.offlineShellsIn(sc) {
		keys = append(keys, sh.Key)
		delete(m.offlineShells, sh.Key)
	}
	if len(keys) > 0 && m.opt.ForgetShells != nil {
		m.opt.ForgetShells(keys...)
	}
	return len(keys)
}
