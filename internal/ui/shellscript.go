package ui

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"

	"github.com/Anthony50102/ephor/internal/cloud"
	"github.com/Anthony50102/ephor/internal/remote"
)

// A machine's shell runs a small bash script instead of a one-shot ssh, so
// the connection is kept the way an agent session is: it reconnects on its
// own after a dropped network, laptop sleep, or an expired Bastion token,
// and ends only when you type exit on the machine (or ctrl-c while it waits
// to reconnect). The script lives in Ephor's state directory so the same
// shell can be started again after a reboot.

// keepAlive makes ssh notice a dead connection within about two minutes
// instead of hanging, and give up on an unreachable host in 20 seconds.
const keepAlive = "-o ServerAliveInterval=30 -o ServerAliveCountMax=4 -o ConnectTimeout=20"

// withKeepAlive adds keepalive options to an ssh or az ssh command.
func withKeepAlive(login string) string {
	if strings.Contains(login, "ServerAliveInterval") {
		return login
	}
	return withSSHOpts(login, keepAlive)
}

// muxOpts make a machine shell's login the master of a shared connection,
// with its control socket at "$ctl" in the script. Ephor reads the
// machine's sessions and opens their windows through that socket instead
// of logging in again. ControlPersist backgrounds the master so the script
// can stop it with ssh -O exit; the timeout only matters if the script is
// killed before it can, and keeps the master from lingering after its last
// user leaves.
const muxOpts = `-o ControlMaster=auto -o "ControlPath=$ctl" -o ControlPersist=2m`

// withSSHOpts puts opts into an ssh or az ssh command, where ssh reads them.
func withSSHOpts(login, opts string) string {
	if strings.HasPrefix(login, "az ssh ") {
		if strings.Contains(login, " -- ") {
			return login + " " + opts
		}
		return login + " -- " + opts
	}
	if rest, ok := strings.CutPrefix(login, "ssh "); ok {
		return "ssh " + opts + " " + rest
	}
	return login
}

// maxCtlPath keeps a control socket path short enough for a Unix socket
// once ssh adds the 17-character suffix it uses while creating it.
const maxCtlPath = 86

// ctlPath is where a machine shell's control socket lives, or "" when the
// state directory is too deep for one.
func ctlPath(dir, key string) string {
	if dir == "" {
		return ""
	}
	h := fnv.New32a()
	h.Write([]byte(key))
	p := filepath.Join(dir, fmt.Sprintf("%08x.ctl", h.Sum32()))
	if len(p) > maxCtlPath {
		return ""
	}
	return p
}

// reconnectScript is the bash that keeps a shell on r open.
func reconnectScript(title string, l login) string {
	// ssh exits 255 when the connection fails; any other code is the remote
	// shell's own exit status, meaning you left on purpose. az ssh does not
	// keep that distinction, so there any failure counts as a lost connection.
	lost := `[ "$1" -eq 255 ]`
	if strings.HasPrefix(l.ssh, "az ssh ") {
		lost = `[ "$1" -ne 0 ]`
	}
	tunnel := ":"
	if l.tunnel != "" && l.port != "" {
		tunnel = l.tunnel + " >/dev/null 2>&1"
	}
	port := ""
	if l.tunnel != "" {
		port = l.port
	}
	ssh := withKeepAlive(l.ssh)
	if l.ctl != "" && !strings.Contains(ssh, "ControlPath") {
		ssh = withSSHOpts(ssh, muxOpts)
	}
	if l.remote != "" {
		ssh = withSSHOpts(ssh, "-t") + " " + shellQuote(l.remote)
	}
	return `#!/usr/bin/env bash
# Written by ephor: keeps a shell open on ` + oneLine(title) + ` and reconnects when the
# connection drops. Type exit on the machine to stop; ctrl-c stops it while it
# waits to reconnect.
name=` + shellQuote(title) + `
port=` + shellQuote(port) + `
ctl=` + shellQuote(l.ctl) + `
tunnel() { ` + tunnel + `; }
login() { ` + ssh + `; }
lost() { ` + lost + `; }

t=
# The tunnel runs in a background subshell, so stop the whole tree: killing
# only the subshell would leave the tunnel holding the port.
kill_tree() { local c; for c in $(pgrep -P "$1"); do kill_tree "$c"; done; kill "$1" 2>/dev/null; }
stop_tunnel() { if [ -n "$t" ]; then kill_tree "$t"; t=; fi; }
# The shared connection's master runs in the background; stop it with us.
# A socket left by a master that died is removed so a new one can start.
mux_stop() { [ -z "$ctl" ] || ssh -o "ControlPath=$ctl" -O exit ephor-machine >/dev/null 2>&1; }
mux_clear() { [ -z "$ctl" ] || ssh -o "ControlPath=$ctl" -O check ephor-machine >/dev/null 2>&1 || rm -f "$ctl"; }
trap 'mux_stop; stop_tunnel' EXIT
trap 'exit 130' INT TERM
trap 'exit 129' HUP
port_open() { [ -n "$port" ] && (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; }

wait_s=5
fails=0
while :; do
	if [ -n "$port" ] && ! port_open; then
		tunnel &
		t=$!
		for _ in $(seq 30); do port_open && break; sleep 1; done
	fi
	mux_clear
	start=$SECONDS
	login
	rc=$?
	lost "$rc" || exit "$rc"
	# Drop our tunnel too: a Bastion token lasts about an hour, and a fresh
	# tunnel is what fixes a connection that stopped answering.
	mux_stop
	stop_tunnel
	if [ $((SECONDS - start)) -ge 60 ]; then
		wait_s=5
		fails=0
	fi
	fails=$((fails + 1))
	if [ "$fails" -ge 30 ]; then
		echo "[ephor] could not reach $name after $fails tries; giving up. Press s or v on it in ephor to try again."
		exit 1
	fi
	echo "[ephor] connection to $name lost (exit $rc); reconnecting in ${wait_s}s. ctrl-c stops."
	sleep "$wait_s"
	wait_s=$((wait_s < 60 ? wait_s * 2 : 60))
done
`
}

// scriptPath is where the shell script for a resource lives.
func scriptPath(dir, title, key string) string {
	h := fnv.New32a()
	h.Write([]byte(key))
	return filepath.Join(dir, fmt.Sprintf("%s-%08x.sh", windowName(title), h.Sum32()))
}

// writeShellScript writes the reconnecting script for machine r and returns
// its path. It is rewritten each time so it picks up the latest login.
func (m Model) writeShellScript(r cloud.Row, l login) (string, error) {
	if m.opt.ShellDir == "" {
		return "", fmt.Errorf("no state directory for shell scripts")
	}
	if err := os.MkdirAll(m.opt.ShellDir, 0o700); err != nil {
		return "", err
	}
	path := scriptPath(m.opt.ShellDir, shellTitle(r), shellKey(r))
	l.ctl = ctlPath(m.opt.ShellDir, shellKey(r))
	l.remote = remote.ShellCommand
	if err := os.WriteFile(path, []byte(reconnectScript(shellTitle(r), l)), 0o700); err != nil {
		return "", err
	}
	return path, nil
}

// runScript is the line typed into a pane to start a shell script.
func runScript(path string) string { return "bash " + shellQuote(path) }
