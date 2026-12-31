// Package remote reads the agent sessions on another machine through the
// ssh connection its Ephor shell already holds open.
//
// A machine's shell runs ssh as a connection master with a control socket
// (see ui/shellscript.go). Everything here talks only through that socket:
// with no live master, a call fails at once instead of opening a new login,
// so Ephor never starts tunnels or prompts behind your back.
//
// The machine runs its own copy of ephor, which lists its sessions with
// `ephor list --full`. What comes back is written by agents on that machine,
// so it is treated as untrusted text: control characters are removed and pane
// IDs are checked before they reach a command line.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/tmux"
)

// ListCommand is what runs on the machine. Non-interactive ssh does not read
// login files, so the usual install directory is put on PATH.
const ListCommand = `PATH="$HOME/.local/bin:$PATH" ephor list --full`

// Listing is what `ephor list --full` prints.
type Listing struct {
	Host     string    `json:"host"`
	Sessions []Session `json:"sessions"`
}

// Session is one live session on the machine.
type Session struct {
	Key    string      `json:"key"`
	Kind   string      `json:"kind"`
	Pane   string      `json:"pane"`
	Where  string      `json:"where"`  // session:window on the machine
	Window string      `json:"window"` // window name
	Info   agents.Info `json:"info"`
}

// Encode writes the live sessions in ss as a Listing.
func Encode(w io.Writer, host string, ss []core.Session) error {
	l := Listing{Host: host, Sessions: []Session{}}
	seen := map[string]bool{}
	for _, s := range ss {
		// A pane shows up once per session in a group, such as the views
		// AttachCommand opens; list it once.
		if s.Offline || s.Remote != nil || s.Pane.PaneID == "" || seen[s.Pane.PaneID] {
			continue
		}
		seen[s.Pane.PaneID] = true
		info := s.Info
		info.Log = "" // a path on this machine; useless elsewhere
		l.Sessions = append(l.Sessions, Session{Key: s.Key, Kind: s.Kind, Pane: s.Pane.PaneID,
			Where: s.Pane.Target(), Window: s.Pane.WindowName, Info: info})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(l)
}

var paneID = regexp.MustCompile(`^%[0-9]+$`)

// ValidPane reports whether id is a tmux pane ID and nothing else, so it is
// safe to put on a command line.
func ValidPane(id string) bool { return paneID.MatchString(id) }

// ErrTooOld means the machine's ephor predates `list --full`.
var ErrTooOld = errors.New("ephor on the machine is too old to list its sessions; update it there (push-dev-config.sh)")

// ErrMissing means the machine has no ephor on PATH or in ~/.local/bin.
var ErrMissing = errors.New("ephor is not installed on the machine (push-dev-config.sh installs it)")

// Decode reads a Listing, dropping sessions it cannot use and cleaning every
// string an agent on the machine could have written.
func Decode(data []byte) (Listing, error) {
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "{") {
		if strings.HasPrefix(trimmed, "STATE") {
			return Listing{}, ErrTooOld
		}
		return Listing{}, fmt.Errorf("unexpected output from ephor on the machine: %q", clip(trimmed, 120))
	}
	var l Listing
	if err := json.Unmarshal(data, &l); err != nil {
		return Listing{}, fmt.Errorf("reading the machine's sessions: %w", err)
	}
	l.Host = Clean(l.Host)
	keep := l.Sessions[:0]
	for _, s := range l.Sessions {
		if s.Key == "" || !ValidPane(s.Pane) {
			continue
		}
		s.Key, s.Kind, s.Where, s.Window = Clean(s.Key), Clean(s.Kind), Clean(s.Where), Clean(s.Window)
		cleanInfo(&s.Info)
		keep = append(keep, s)
	}
	l.Sessions = keep
	return l, nil
}

func cleanInfo(in *agents.Info) {
	for _, p := range []*string{&in.Kind, &in.ID, &in.Name, &in.Cwd, &in.Repo, &in.Branch,
		&in.Reason, &in.Scheduled, &in.Ask, &in.FirstAsk, &in.Checkpoint, &in.Said, &in.Log} {
		*p = Clean(*p)
	}
	in.Log = ""
	for i := range in.Results {
		in.Results[i].Text = Clean(in.Results[i].Text)
	}
	for i := range in.Asks {
		in.Asks[i].Text = Clean(in.Asks[i].Text)
	}
	for i := range in.Arc {
		in.Arc[i] = Clean(in.Arc[i])
	}
}

// Clean removes control characters other than newline and tab, so text from
// another machine cannot move the cursor, recolor, or retitle the terminal.
func Clean(s string) string {
	clean := true
	for _, r := range s {
		if unsafeRune(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if !unsafeRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20 || r == 0x7f:
		return true
	case r >= 0x80 && r <= 0x9f:
		return true
	}
	return false
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// MuxArgs are the ssh arguments that run cmd over the control socket ctl and
// nowhere else. ProxyCommand=false makes ssh fail at once when there is no
// master instead of opening a fresh connection; the host name is a
// placeholder the master ignores.
func MuxArgs(ctl string, tty bool, cmd string) []string {
	args := []string{"-o", "ControlMaster=no", "-o", "ControlPath=" + ctl, "-o", "ProxyCommand=false", "-o", "BatchMode=yes"}
	if tty {
		args = append(args, "-t")
	}
	return append(args, "ephor-machine", cmd)
}

// Runner runs ssh with args and returns its standard output.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// SSH runs the real ssh binary.
func SSH(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "ssh", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg := strings.TrimSpace(string(ee.Stderr))
			switch {
			case ee.ExitCode() == 127 || strings.Contains(msg, "ephor: command not found") || strings.Contains(msg, "ephor: not found"):
				return out, ErrMissing
			case ee.ExitCode() == 255:
				return out, fmt.Errorf("not connected (the machine's shell is reconnecting or closed)")
			case msg != "":
				return out, fmt.Errorf("%s", clip(msg, 200))
			}
		}
		return out, err
	}
	return out, nil
}

// List reads the sessions on the machine behind ctl.
func List(ctx context.Context, run Runner, ctl string) (Listing, error) {
	out, err := run(ctx, MuxArgs(ctl, false, ListCommand)...)
	if err != nil {
		return Listing{}, err
	}
	return Decode(out)
}

// CallTimeout bounds one tmux command on a machine, so a connection that
// died without ssh noticing yet cannot hang the caller.
const CallTimeout = 10 * time.Second

// Tmux is a tmux client for the machine behind ctl, so the same code that
// reads and types into local panes works on the machine's panes.
func Tmux(ctx context.Context, run Runner, ctl string) tmux.Client {
	return tmux.Client{Run: func(args ...string) (string, error) {
		q := make([]string, len(args))
		for i, a := range args {
			q[i] = Quote(a)
		}
		cctx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()
		out, err := run(cctx, MuxArgs(ctl, false, "tmux "+strings.Join(q, " "))...)
		return string(out), err
	}}
}

// AttachCommand is the remote command that shows pane on the machine. The
// caller must have checked pane with ValidPane.
//
// It opens a view grouped with the pane's tmux session rather than
// attaching to the session itself: clients of one session share its current
// window, so attaching directly would also switch the window your machine
// shell is showing. The view is destroyed when its client goes away.
func AttachCommand(pane string) string {
	return `s=$(tmux display-message -p -t ` + pane + ` "#{session_name}") && ` +
		`w=$(tmux display-message -p -t ` + pane + ` "#{window_id}") && ` +
		`exec tmux new-session -t "$s" \; set-option destroy-unattached on \; select-window -t "$w" \; select-pane -t ` + pane
}

// ShellCommand is what a machine shell runs on the machine: a tmux session
// shared by every shell Ephor opens there, so whatever you start in it keeps
// running when the connection drops and Ephor can find it. Without tmux it
// falls back to a login shell.
const ShellCommand = `command -v tmux >/dev/null 2>&1 && exec tmux new-session -A -s ephor || exec "$SHELL" -l`

// Quote single-quotes s for a POSIX shell.
func Quote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:%@=,+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
