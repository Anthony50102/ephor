package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Anthony50102/ephor/internal/cloud"
	"github.com/Anthony50102/ephor/internal/tmux"
)

// Each machine or cluster gets at most one shell pane, tagged in tmux with
// the resource's ID so Ephor finds it again. Like an agent, the shell lives
// in the background agents session and can be docked beside Ephor (v) or
// jumped to (s). Reusing one shell keeps a single ssh connection and tunnel
// per machine instead of a new window every time.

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

// atLocalPrompt reports whether a pane's foreground command is a local shell,
// meaning its ssh session or tunnel has ended.
func atLocalPrompt(command string) bool {
	switch strings.TrimPrefix(filepath.Base(command), "-") {
	case "zsh", "bash", "sh", "fish", "dash", "ksh":
		return true
	}
	return false
}

// shellFor is the live shell pane already open on r.
func (m Model) shellFor(r cloud.Row) (tmux.Shell, bool) {
	sh, ok := m.shells[r.ID()]
	if !ok || sh.PaneID == "" {
		return tmux.Shell{}, false
	}
	if m.opt.PaneExists != nil && !m.opt.PaneExists(sh.PaneID) {
		return tmux.Shell{}, false
	}
	return sh, true
}

// shellCommand is what to type to reach r: a login for a machine, or a node
// listing with a node shell command ready to finish for a cluster.
func (m Model) shellCommand(r cloud.Row) (cmd, pretype string, err error) {
	if isCluster(r) {
		a := strings.TrimSpace("kubectl " + kubeAccess(r))
		return a + " get nodes -L agentpool,karpenter.sh/nodepool,node.kubernetes.io/instance-type",
			a + " debug -it --image=" + debugImage + " node/", nil
	}
	if l, ok := loginFor(r); ok {
		return l.line(portOpen(l.port)), "", nil
	}
	return "", "", fmt.Errorf("no way to log in to a %s", strings.ToLower(r.Kind))
}

// openShell returns r's shell pane, opening and logging in to a new one in
// the agents session when none exists. before runs on the pane before
// anything is typed, so docking or showing it happens first. A reused shell
// whose ssh session ended is logged in again.
func (m *Model) openShell(r cloud.Row, before func(string) error) (string, error) {
	if sh, ok := m.shellFor(r); ok {
		if before != nil {
			if err := before(sh.PaneID); err != nil {
				return sh.PaneID, err
			}
		}
		if atLocalPrompt(sh.Command) && m.opt.Type != nil {
			if cmd, _, err := m.shellCommand(r); err == nil {
				_ = m.opt.Type(sh.PaneID, cmd)
			}
		}
		return sh.PaneID, nil
	}
	cmd, pretype, err := m.shellCommand(r)
	if err != nil {
		return "", err
	}
	if m.opt.Launch == nil {
		return "", fmt.Errorf("opening a shell needs tmux")
	}
	home, _ := os.UserHomeDir()
	id, tag := r.ID(), m.opt.TagShell
	req := LaunchReq{
		Session: tmux.PoolSession, Dir: home, Window: m.shellWindow(r),
		Command: cmd, Pretype: pretype,
		BeforeType: func(pane string) error {
			if tag != nil {
				_ = tag(pane, id)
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
		m.shells[id] = tmux.Shell{PaneID: pane}
	}
	return pane, err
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
	if err != nil {
		if pane == "" {
			m.setErr(err)
		} else {
			m.setErr(fmt.Errorf("opened a shell on %s in %s, but could not dock it: %w", r.Name, tmux.PoolSession, err))
		}
		return
	}
	m.docked, m.dockedTitle, m.dockedAt, m.blurred = pane, shellTitle(r), m.opt.Now(), true
	m.setStatus("Docked a shell on " + r.Name + ". v sends it back, V undocks from anywhere.")
}

// goToShell is s: switch to r's shell, opening one if needed.
func (m *Model) goToShell(r cloud.Row) {
	pane, err := m.openShell(r, m.opt.Show)
	switch {
	case err != nil && pane == "":
		m.setErr(err)
	case err != nil:
		m.setStatus(fmt.Sprintf("Opened a shell on %s in %s (%s).", r.Name, tmux.PoolSession, pane))
	case m.opt.Show == nil:
		m.setStatus(fmt.Sprintf("Opened a shell on %s in %s (%s).", r.Name, tmux.PoolSession, pane))
	default:
		m.setStatus("Switched to the shell on " + r.Name + ".")
	}
}

// shellMark tags a resource row that has a shell open, or docked.
func (m Model) shellMark(r cloud.Row) string {
	sh, ok := m.shells[r.ID()]
	switch {
	case !ok || sh.PaneID == "":
		return ""
	case sh.PaneID == m.docked:
		return sTeal.Render("⇄ docked") + "  "
	default:
		return sTeal.Render("● shell") + "  "
	}
}
