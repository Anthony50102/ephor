package remote

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/tmux"
)

func TestRoundTripKeepsLiveSessions(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	live := core.Session{Key: "k1", Kind: "claude",
		Pane: tmux.Pane{SessionName: "agents", WindowIndex: 3, WindowName: "fuzz", PaneID: "%12"},
		Info: agents.Info{Name: "fuzz", State: agents.NeedsYou, Reason: "allow curl?", Idle: true, NextCheck: at,
			Results: []agents.Result{{At: at, Text: "found two crashes"}}, Log: "/home/azureuser/.claude/x.jsonl", UpdatedAt: at}}
	offline := core.Session{Key: "k2", Kind: "copilot", Offline: true, Info: agents.Info{State: agents.Offline}}
	var buf bytes.Buffer
	if err := Encode(&buf, "vm-box", []core.Session{live, offline}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), ".jsonl") {
		t.Fatalf("a local log path should not leave the machine:\n%s", buf.String())
	}
	l, err := Decode(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if l.Host != "vm-box" || len(l.Sessions) != 1 {
		t.Fatalf("want only the live session from vm-box, got %+v", l)
	}
	s := l.Sessions[0]
	if s.Key != "k1" || s.Pane != "%12" || s.Where != "agents:3 fuzz" || s.Window != "fuzz" ||
		s.Info.State != agents.NeedsYou || s.Info.Reason != "allow curl?" || !s.Info.Idle || !s.Info.NextCheck.Equal(at) ||
		len(s.Info.Results) != 1 || s.Info.Results[0].Text != "found two crashes" {
		t.Fatalf("round trip lost fields: %+v", s)
	}
}

func TestDecodeTreatsMachineOutputAsUntrusted(t *testing.T) {
	in := `{"host":"vm\u001b]0;pwned\u0007","sessions":[
		{"key":"a","kind":"claude","pane":"%1","where":"agents:1","window":"w","info":{"Name":"ok\u001b[2Jname","Said":"line one\nline two\u009b","State":"working"}},
		{"key":"b","kind":"claude","pane":"%2; rm -rf ~","where":"agents:2","info":{}},
		{"key":"","kind":"claude","pane":"%3","info":{}},
		{"key":"c","kind":"claude","pane":"%4","info":{"State":"some future state"}}]}`
	l, err := Decode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if l.Host != "vm]0;pwned" {
		t.Fatalf("escape sequences should be stripped from the host, got %q", l.Host)
	}
	if len(l.Sessions) != 2 {
		t.Fatalf("a pane that is not a pane ID, or a missing key, should drop the session: %+v", l.Sessions)
	}
	a := l.Sessions[0].Info
	if a.Name != "ok[2Jname" || a.Said != "line one\nline two" || a.State != agents.Working {
		t.Fatalf("control characters should go and newlines stay: %+v", a)
	}
	if l.Sessions[1].Info.State != agents.Unknown {
		t.Fatalf("an unknown state should read as unknown, not fail: %v", l.Sessions[1].Info.State)
	}
}

func TestDecodeExplainsOldOrMissingEphor(t *testing.T) {
	if _, err := Decode([]byte("STATE  AGE  TMUX  KIND  TITLE  PROJECT\n")); !errors.Is(err, ErrTooOld) {
		t.Fatalf("a table from an old ephor should say so, got %v", err)
	}
	if _, err := Decode([]byte("bash: weird\n")); err == nil {
		t.Fatal("other output should be an error")
	}
}

func TestMuxOnlyCommands(t *testing.T) {
	var got [][]string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		got = append(got, args)
		return []byte("screen text\n"), nil
	}
	c := Tmux(context.Background(), run, "/s/ctl")
	if _, err := c.Screen("%5"); err != nil {
		t.Fatal(err)
	}
	if err := c.Type("%5", "it's fine; rm -rf ~"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got[0], " ")
	for _, want := range []string{"ControlMaster=no", "ControlPath=/s/ctl", "ProxyCommand=false", "BatchMode=yes"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ssh should only ever use the shared connection; missing %s in %q", want, joined)
		}
	}
	if last := got[0][len(got[0])-1]; last != "tmux capture-pane -p -t %5" {
		t.Fatalf("remote command %q", last)
	}
	if typed := got[1][len(got[1])-1]; typed != `tmux send-keys -t %5 -l -- 'it'\''s fine; rm -rf ~'` {
		t.Fatalf("typed text must reach the machine's shell quoted, got %q", typed)
	}
}

func TestValidPane(t *testing.T) {
	for id, ok := range map[string]bool{"%0": true, "%123": true, "": false, "%": false, "%1 ": false, "%1;ls": false, "$1": false} {
		if ValidPane(id) != ok {
			t.Errorf("ValidPane(%q) = %v", id, !ok)
		}
	}
}

func TestEncodeListsAPaneOnce(t *testing.T) {
	// A grouped view lists the same pane under a second session.
	base := core.Session{Key: "k1", Kind: "claude", Pane: tmux.Pane{SessionName: "ephor", WindowIndex: 1, PaneID: "%3"}}
	view := base
	view.Pane.SessionName = "ephor-1"
	var buf bytes.Buffer
	if err := Encode(&buf, "vm", []core.Session{base, view}); err != nil {
		t.Fatal(err)
	}
	l, err := Decode(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Sessions) != 1 || l.Sessions[0].Where != "ephor:1 " {
		t.Fatalf("want the pane once, from its own session: %+v", l.Sessions)
	}
}
