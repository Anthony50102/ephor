package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/cloud"
	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/remote"
	"github.com/Anthony50102/ephor/internal/store"
	"github.com/Anthony50102/ephor/internal/summary"
	"github.com/Anthony50102/ephor/internal/tmux"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

var now = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func session(key, name string, st agents.State, age time.Duration, win int) core.Session {
	return core.Session{
		Key:  key,
		Kind: "copilot",
		Pane: tmux.Pane{SessionID: "$0", SessionName: "0", WindowID: "@" + key, WindowIndex: win, WindowName: name, PaneID: "%" + key},
		Info: agents.Info{Name: name, State: st, UpdatedAt: now.Add(-age), Ask: "ask for " + name},
	}
}

type harness struct {
	t      *testing.T
	m      Model
	jumped []tmux.Pane
	path   string
	cmd    tea.Cmd // last non-nil command from an Update
}

func newHarness(t *testing.T, ss []core.Session, inTmux bool) *harness {
	h := &harness{t: t, path: filepath.Join(t.TempDir(), "state.json")}
	st, _ := store.Load(h.path)
	opt := Options{Store: st, StatePath: h.path, Now: func() time.Time { return now }, NoTick: true,
		Discover: func() ([]core.Session, error) { return ss, nil }}
	if inTmux {
		opt.Jump = func(p tmux.Pane) error { h.jumped = append(h.jumped, p); return nil }
	}
	h.m = New(opt)
	h.send(tea.WindowSizeMsg{Width: 160, Height: 50})
	h.send(sessionsMsg{ss: ss})
	return h
}

// seedProject writes a project holding one session to the state file, as
// another Ephor instance would, and lets the model pick it up.
func (h *harness) seedProject(name, key string, viewed time.Time) *store.Project {
	var pid string
	_, err := store.Update(h.path, func(st *store.State) error {
		p, err := st.AddProject(name, now)
		if err != nil {
			return err
		}
		pid, p.LastViewed = p.ID, viewed
		st.AssignSession(key, pid, "", key, now)
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.m.stamp = ""
	h.m.reload()
	return h.m.st.Project(pid)
}

func (h *harness) send(msg tea.Msg) tea.Cmd {
	next, cmd := h.m.Update(msg)
	h.m = next.(Model)
	if cmd != nil {
		h.cmd = cmd
	}
	return cmd
}

func (h *harness) keys(ks ...string) {
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "space":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		case "ctrl+h":
			msg = tea.KeyMsg{Type: tea.KeyCtrlH}
		case "ctrl+l":
			msg = tea.KeyMsg{Type: tea.KeyCtrlL}
		case "ctrl+d":
			msg = tea.KeyMsg{Type: tea.KeyCtrlD}
		case "ctrl+u":
			msg = tea.KeyMsg{Type: tea.KeyCtrlU}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		h.send(msg)
	}
}

func (h *harness) typeText(s string) {
	for _, r := range s {
		h.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func (h *harness) screen() string { return ansi.Strip(h.m.View()) }

func (h *harness) mustNotSee(part string) {
	h.t.Helper()
	if strings.Contains(h.screen(), part) {
		h.t.Fatalf("screen should not contain %q:\n%s", part, h.screen())
	}
}

// change edits the state file as another instance would and reloads it.
func (h *harness) change(fn func(*store.State)) {
	h.t.Helper()
	if _, err := store.Update(h.path, func(st *store.State) error { fn(st); return nil }); err != nil {
		h.t.Fatal(err)
	}
	h.m.stamp = ""
	h.m.reload()
}

func (h *harness) mustSee(parts ...string) {
	h.t.Helper()
	s := h.screen()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			h.t.Fatalf("screen is missing %q:\n%s", p, s)
		}
	}
}

func TestCreateProjectAndOrganize(t *testing.T) {
	ss := []core.Session{session("a", "billing fix", agents.Working, time.Minute, 1), session("b", "docs", agents.Ready, time.Hour, 2)}
	h := newHarness(t, ss, true)
	h.mustSee("1 working", "2 unassigned", "No projects yet")

	h.keys("n")
	h.typeText("Billing")
	h.keys("enter", "e")
	h.typeText("Charge customers correctly.")
	h.keys("enter")
	if h.m.scope().kind != sideProject {
		t.Fatal("creating a project should select it")
	}
	h.mustSee("Billing", "Charge customers correctly.", "no live sessions")

	// Unassigned shows a suggestion from the name, and `a` accepts it.
	h.keys("h", "g", "g", "j")
	h.mustSee("2 sessions to sort", "→ Billing (name matches project)")
	h.keys("tab", "a")
	st, _ := store.Load(h.path)
	if a, ok := st.Assign["a"]; !ok || st.Project(a.Project).Name != "Billing" {
		t.Fatalf("accept did not persist: %+v", st.Assign)
	}

	// Organize the other one into a new thread from the dialog.
	h.keys("m")
	if h.m.mode != modeOrganize {
		t.Fatal("m should open the organize dialog")
	}
	h.keys("t")
	h.typeText("Docs")
	h.keys("enter")
	st, _ = store.Load(h.path)
	p := st.Project(st.Assign["b"].Project)
	if p == nil || p.Thread(st.Assign["b"].Thread) == nil || p.Thread(st.Assign["b"].Thread).Name != "Docs" {
		t.Fatalf("thread assignment did not persist: %+v", st)
	}
	h.mustSee("Everything is sorted")

	h.keys("h", "L")
	h.mustSee("HAPPENING NOW", "billing fix", "ask for billing fix", "WORK IN MOTION", "Docs")
}

func TestNextNeedsYouCyclesAcrossScopesAndJumps(t *testing.T) {
	ss := []core.Session{
		session("a", "alpha", agents.NeedsYou, time.Minute, 1),
		session("b", "beta", agents.Working, time.Minute, 2),
		session("c", "gamma", agents.NeedsYou, 2*time.Minute, 3),
	}
	ss[0].Info.Reason = "Question: Which region?"
	h := newHarness(t, ss, true)
	p := h.seedProject("Infra", "c", time.Time{})
	h.mustSee("2 needs you", "NEEDS YOU", "Question: Which region?")

	h.keys("]", "d")
	if h.m.scope().kind != sideInbox || h.m.selKey != "a" || h.m.focus != focusSessions {
		t.Fatalf("first n should select alpha in Unassigned: %+v %s", h.m.scope(), h.m.selKey)
	}
	h.keys("]", "d")
	if h.m.scope().pid != p.ID || h.m.selKey != "c" {
		t.Fatalf("second n should move to Infra/gamma: %+v %s", h.m.scope(), h.m.selKey)
	}
	h.keys("enter")
	if len(h.jumped) != 1 || h.jumped[0].WindowID != "@c" {
		t.Fatalf("enter should jump to gamma: %+v", h.jumped)
	}
	h.mustSee("Jumped to 0:3 gamma")
}

func TestJumpOutsideTmuxQuitsWithTarget(t *testing.T) {
	h := newHarness(t, []core.Session{session("a", "alpha", agents.Working, time.Minute, 4)}, false)
	h.keys("tab", "tab")
	cmd := h.send(tea.KeyMsg{Type: tea.KeyEnter})
	if h.m.JumpTarget == nil || h.m.JumpTarget.WindowIndex != 4 || cmd == nil {
		t.Fatal("outside tmux, enter should quit and hand back the pane to attach")
	}
}

func TestNewSinceLastVisit(t *testing.T) {
	s := session("a", "alpha", agents.Ready, time.Minute, 1)
	s.Info.Results = []agents.Result{{At: now.Add(-time.Minute), Text: "Shipped the fix."}, {At: now.Add(-48 * time.Hour), Text: "Old result."}}
	h := newHarness(t, []core.Session{s}, true)
	pid := h.seedProject("Alpha", "a", now.Add(-time.Hour)).ID

	h.keys("L")
	h.mustSee("Since you last looked", "new Shipped the fix.")
	if !h.m.st.Project(pid).LastViewed.Equal(now) {
		t.Fatal("opening a project should record the visit")
	}
	h.keys("g", "g", "L") // leave for the overview, then come back
	if strings.Contains(h.screen(), "Since you last looked") || !strings.Contains(h.screen(), "Recently finished") {
		t.Fatal("new markers should clear after a visit")
	}
}

func TestFilterAndDelete(t *testing.T) {
	ss := []core.Session{session("a", "alpha", agents.Working, time.Minute, 1), session("b", "beta", agents.Working, time.Minute, 2)}
	h := newHarness(t, ss, true)
	h.keys("/")
	h.typeText("bet")
	if v := h.m.visible(); len(v) != 1 || v[0].Key != "b" {
		t.Fatalf("filter: %+v", v)
	}
	h.keys("esc")
	if len(h.m.visible()) != 2 {
		t.Fatal("esc should clear the filter")
	}

	pid := h.seedProject("Doomed", "a", time.Time{}).ID
	h.keys("L", "d")
	h.mustSee("Delete project Doomed?")
	h.keys("y")
	if h.m.st.Project(pid) != nil || len(h.m.st.Assign) != 0 || h.m.scope().kind != sideOverview {
		t.Fatal("delete should remove the project, unassign sessions, and return to the overview")
	}
}

func TestRendersAtManySizes(t *testing.T) {
	ss := []core.Session{session("a", "a very long session name that will not fit anywhere at all", agents.NeedsYou, time.Minute, 1)}
	ss[0].Info.Reason = strings.Repeat("long reason ", 40)
	h := newHarness(t, ss, true)
	for _, size := range [][2]int{{60, 12}, {90, 30}, {123, 40}, {124, 40}, {240, 70}} {
		h.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, k := range []string{"space", "?", "x", "]", "tab", "m", "esc"} {
			out := h.m.View()
			lines := strings.Split(out, "\n")
			if len(lines) != size[1] {
				t.Fatalf("%v after %q: %d lines", size, k, len(lines))
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w > size[0] {
					t.Fatalf("%v after %q: line %d is %d wide", size, k, i, w)
				}
			}
			h.keys(k)
		}
	}
}

func TestOtherInstanceEditsSurviveNavigation(t *testing.T) {
	h := newHarness(t, []core.Session{session("a", "alpha", agents.Ready, time.Minute, 1)}, true)
	// Another instance adds a project after this one loaded the file.
	if _, err := store.Update(h.path, func(st *store.State) error { _, err := st.AddProject("Theirs", now); return err }); err != nil {
		t.Fatal(err)
	}
	h.keys("n")
	h.typeText("Mine")
	h.keys("enter")
	st, _ := store.Load(h.path)
	if len(st.Projects) != 2 {
		t.Fatalf("lost the other instance's project: %+v", st.Projects)
	}
	h.mustSee("Theirs", "Mine")
}

func TestVimKeys(t *testing.T) {
	ss := []core.Session{
		session("a", "alpha", agents.NeedsYou, time.Minute, 1),
		session("b", "beta", agents.NeedsYou, 2*time.Minute, 2),
		session("c", "gamma", agents.Working, 3*time.Minute, 3),
	}
	h := newHarness(t, ss, true)

	h.keys("space")
	h.mustSee("<leader>", "find session", "new project", "accept suggestion", "relative numbers")
	h.keys("esc")
	// Narrow (docked) widths still show every label whole.
	h.send(tea.WindowSizeMsg{Width: 84, Height: 50})
	h.keys("space")
	h.mustSee("start Copilot here", "move to project", "accept suggestion", "relative numbers")
	h.send(tea.WindowSizeMsg{Width: 160, Height: 50})
	h.keys("n")
	if h.m.mode != modeInput || h.m.inputKind != inNewProject {
		t.Fatal("<leader>n should start a new project")
	}
	h.keys("esc")

	h.keys("[", "d")
	if h.m.selKey != "b" {
		t.Fatalf("[d from outside the list should pick the last waiting session, got %q", h.m.selKey)
	}
	h.keys("[", "d")
	if h.m.selKey != "a" {
		t.Fatalf("[d should step back, got %q", h.m.selKey)
	}

	h.keys("G")
	if h.m.selKey != "c" {
		t.Fatalf("G should select the last session, got %q", h.m.selKey)
	}
	h.keys("g", "g")
	if h.m.selKey != "a" {
		t.Fatalf("gg should select the first session, got %q", h.m.selKey)
	}
	h.keys("ctrl+h")
	if h.m.focus != focusCenter {
		t.Fatal("ctrl-h from the sessions should focus the middle")
	}
	h.keys("ctrl+h")
	if h.m.focus != focusSide {
		t.Fatal("ctrl-h should focus the projects column")
	}
	h.keys("ctrl+l", "ctrl+l")
	if h.m.focus != focusSessions {
		t.Fatal("ctrl-l twice should focus the sessions column")
	}

	h.keys("]", "x")
	h.mustSee("]x is not mapped")

	h.keys(":")
	h.typeText("new Infra")
	h.keys("enter")
	if h.m.scope().kind != sideProject || h.m.placeName(h.m.scope().pid, "") != "Infra" {
		t.Fatal(":new should create and open a project")
	}
	h.keys(":")
	h.typeText("q")
	next, cmd := h.m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	h.m = next.(Model)
	if cmd == nil {
		t.Fatal(":q should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal(":q should quit")
	}
}

func TestScrollMiddlePane(t *testing.T) {
	var ss []core.Session
	for i := 0; i < 15; i++ {
		ss = append(ss, session(fmt.Sprint("s", i), fmt.Sprint("worker", i), agents.Working, time.Minute, i))
	}
	h := newHarness(t, ss, true)
	h.send(tea.WindowSizeMsg{Width: 160, Height: 20})
	h.mustSee("more · ctrl-d or wheel")
	lines := h.m.centerPage(h.m.layout()).lines
	end := len(lines) - h.m.layout().bodyH + 1

	for i := 0; i < 20; i++ {
		h.keys("ctrl+d")
	}
	if h.m.centerOff != end {
		t.Fatalf("scrolling past the end should stop at %d, got %d", end, h.m.centerOff)
	}
	h.mustSee("more · ctrl-u")
	if strings.Contains(h.screen(), "ctrl-d or wheel") {
		t.Fatal("at the end there is nothing more below")
	}
	h.keys("ctrl+u")
	if h.m.centerOff != end-10 {
		t.Fatalf("one ctrl-u from the end should move half a page, got %d", h.m.centerOff)
	}
	h.send(tea.MouseMsg{X: 60, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if h.m.centerOff != end-13 {
		t.Fatalf("the wheel over the middle pane should scroll it, got %d", h.m.centerOff)
	}
	side := h.m.sideIdx
	h.send(tea.MouseMsg{X: 5, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if h.m.sideIdx != side+1 {
		t.Fatal("the wheel over the sidebar should move its selection")
	}
}

func TestNeedsYouCard(t *testing.T) {
	s := session("a", "alpha", agents.NeedsYou, time.Minute, 1)
	s.Info.Reason = "Pick a retry policy."
	h := newHarness(t, []core.Session{s}, true)
	h.seedProject("Alpha", "a", now)
	h.keys("L")
	h.mustSee("NEEDS YOU", "Pick a retry policy.", "]d selects it")
	if strings.Contains(h.screen(), "Nothing is running") {
		t.Fatal("an empty happening card should give way to the needs-you card")
	}
}

func TestSummaries(t *testing.T) {
	ss := []core.Session{session("k1", "worker", agents.Working, time.Minute, 1)}
	h := newHarness(t, ss, true)
	calls, fail := 0, false
	h.m.opt.Summarize = func(_ context.Context, prompt string) (string, error) {
		calls++
		if fail {
			return "", errors.New("offline")
		}
		n := calls
		return fmt.Sprintf(`{"headline":"Release %d is going out","now":"The team is shipping release %d.","next":"Tag the build once tests pass.","purpose":"Ship releases","sessions":{"S1":"Cutting the build"}}`, n, n), nil
	}
	h.m.opt.SummaryPath = filepath.Join(t.TempDir(), "summaries.json")
	p := h.seedProject("app", "k1", now)

	run := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			t.Fatal("expected a summary to start")
		}
		h.send(cmd())
	}
	run(h.m.maybeSummarize())
	if h.m.maybeSummarize() != nil {
		t.Fatal("nothing changed, so nothing should be rewritten")
	}
	h.keys("L")
	h.mustSee("Release 1 is going out", "shipping release 1", "NEXT UP", "Tag the build once tests pass.", "WORK IN MOTION", "Cutting the build", "Probably: Ship releases")
	if got := summary.LoadCache(h.m.opt.SummaryPath).Projects[p.ID].Now; got != "The team is shipping release 1." {
		t.Fatalf("cache = %q", got)
	}

	// A failure keeps the last good text and backs off.
	fail = true
	h.cmd = nil
	h.keys("space", "s")
	run(h.cmd)
	h.mustSee("shipping release 1", "rewrite failed")
	if got := h.m.sums.Projects[p.ID]; got.Tried.IsZero() || !got.At.Equal(now) {
		t.Fatalf("failure must not move the text's timestamp: %+v", got)
	}
	if h.m.sums.Projects[p.ID].Err == "" || h.m.maybeSummarize() != nil {
		t.Fatal("a failed summary must be recorded and not retried at once")
	}

	fail = false
	h.cmd = nil
	h.keys("space", "s")
	run(h.cmd)
	h.mustSee("shipping release 3")
}

func TestCloudSection(t *testing.T) {
	s := session("k1", "trainer", agents.Working, time.Minute, 1)
	s.Info.Log = "/logs/k1"
	h := newHarness(t, []core.Session{s}, true)
	h.seedProject("ml", "k1", now)
	h.send(cloudMsg{res: map[string][]cloud.Resource{"/logs/k1": {
		{Kind: "VM", Name: "gpu-box", Scope: "rg-ml", Created: true, Last: now.Add(-time.Hour), Count: 1},
		{Kind: "Kubernetes", Name: "aks1", Scope: "training", Last: now.Add(-2 * time.Hour), Count: 3},
		{Kind: "Kubernetes job", Name: "sft", Scope: "aks1/training", Last: now.Add(-2 * time.Hour), Count: 1},
		{Kind: "VM", Name: "old-box", Created: true, Deleted: true, Last: now.Add(-3 * time.Hour), Count: 2},
		{Kind: "VM", Name: "spare", Scope: "rg-ml", Last: now.Add(-4 * time.Hour), Count: 1},
		{Kind: "Azure network vnet", Name: "v", Created: true, Last: now, Count: 1},
	}}})
	h.keys("L")
	h.mustSee("CLOUD", "gpu-box", "rg-ml", "created 1h", "1 job, latest sft · ns training", "deleted 3h", "+ 1 network resource")
	h.keys("l")
	h.mustSee("VM gpu-box", "k8s aks1")

	in := h.m.summaryInput(h.m.scope().pid)
	if len(in.Cloud) != 3 || in.Cloud[0] != "VM gpu-box (rg-ml), created by an agent" {
		t.Fatalf("summary input cloud = %q", in.Cloud)
	}

	// Azure says the VM still runs, in another group, and the deleted one
	// survived. Both rise to the top.
	asked := ""
	h.m.opt.CheckLive = func(_ context.Context, q string) ([]byte, error) {
		asked = q
		return []byte(`{"data":[
			{"name":"gpu-box","type":"Microsoft.Compute/virtualMachines","resourceGroup":"rg-real","vmSize":"Standard_NC24ads_A100_v4","power":"PowerState/running"},
			{"name":"old-box","type":"microsoft.compute/virtualmachines","resourceGroup":"rg-ml","vmSize":"Standard_D4s_v5","power":"PowerState/deallocated"},
			{"name":"spare","type":"microsoft.compute/virtualmachines","resourceGroup":"rg-ml","vmSize":"Standard_D4s_v5","power":"PowerState/deallocated"}]}`), nil
	}
	h.keys("H")
	h.cmd = nil
	h.keys("space", "c")
	if h.cmd == nil || !strings.Contains(h.cmd().(liveMsg).keys, "gpu-box") {
		t.Fatal("space c should check with Azure")
	}
	h.keys("space", "c")
	h.mustSee("Already checking")
	h.m.liveBusy = false
	h.cmd = nil
	h.keys("space", "c")
	h.send(h.cmd())
	if !strings.Contains(asked, "'gpu-box'") || strings.Contains(asked, "'aks1'") == false {
		t.Fatalf("query = %s", asked)
	}
	h.mustSee("checked with Azure", "running · created 1h", "NC24ads_A100_v4 · rg-real", "delete failed? · deleted 3h")
	// Rows group by what they cost: running, then stopped, then the rest.
	scr := ansi.Strip(strings.Join(first2(h.m.cloudSection(h.m.sessions, 100, 6, false)), "\n"))
	billing, stopped, used := strings.Index(scr, "Running, costing money"), strings.Index(scr, "○ Stopped"), strings.Index(scr, "Used recently")
	if billing < 0 || stopped < billing || used < stopped || strings.Index(scr, "old-box") > stopped || strings.Index(scr, "spare") < stopped {
		t.Fatalf("cloud rows are not grouped by cost:\n%s", scr)
	}
	in = h.m.summaryInput(h.m.scope().pid)
	if in.Cloud[0] != "VM gpu-box (NC24ads_A100_v4 · rg-real), created by an agent, Azure says now: running" {
		t.Fatalf("summary input cloud = %q", in.Cloud)
	}

	// A failed check keeps the last answer and says so.
	h.m.opt.CheckLive = func(context.Context, string) ([]byte, error) { return nil, fmt.Errorf("not logged in") }
	h.cmd = nil
	h.keys("space", "c")
	h.send(h.cmd())
	h.mustSee("Azure check failed", "running · created 1h")
}

func TestLaunchCopilotIntoProject(t *testing.T) {
	dir := t.TempDir()
	a := session("a", "alpha", agents.Working, time.Minute, 1)
	a.Info.Cwd = dir
	h := newHarness(t, []core.Session{a}, true)
	p := h.seedProject("Nabu Work", "a", now)
	var got []LaunchReq
	h.m.opt.Launch = func(r LaunchReq) (string, error) { got = append(got, r); return "%9", nil }
	h.m.setSide(2)

	h.keys("o")
	if expandHome(h.m.input.Value()) != dir {
		t.Fatalf("folder default = %q, want %q", h.m.input.Value(), dir)
	}
	h.keys("enter")
	h.mustSee("First task")
	h.typeText("fix Bob's bug")
	h.keys("enter")

	if len(got) != 1 {
		t.Fatalf("launches = %d", len(got))
	}
	r := got[0]
	if r.Dir != dir || r.Window != "Nabu Work" || r.Session != tmux.PoolSession {
		t.Fatalf("request = %+v", r)
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.Command, "copilot --session-id "), " ")
	if len(id) != 36 || rest != `--name 'Nabu Work' -i 'fix Bob'\''s bug'` {
		t.Fatalf("command = %q", r.Command)
	}
	if as := h.m.st.Assign["copilot:"+id]; as.Project != p.ID {
		t.Fatalf("new session not filed under the project: %+v", as)
	}

	// When it appears, it is already in the project and gets selected.
	b := session("copilot:"+id, "Nabu Work", agents.Working, 0, 2)
	h.send(sessionsMsg{ss: []core.Session{a, b}})
	if s, ok := h.m.selected(); !ok || s.Key != b.Key {
		t.Fatalf("selected %q, want the new session", s.Key)
	}
}

func TestLaunchRejectsMissingFolder(t *testing.T) {
	h := newHarness(t, nil, true)
	h.m.opt.Launch = func(LaunchReq) (string, error) { t.Fatal("launched"); return "", nil }
	h.keys("o")
	h.m.input.SetValue(filepath.Join(t.TempDir(), "nope"))
	h.keys("enter")
	h.mustSee("is not a folder")
}

func TestTypeToSession(t *testing.T) {
	a := session("a", "alpha", agents.NeedsYou, time.Minute, 1)
	h := newHarness(t, []core.Session{a}, true)
	var typed [][2]string
	h.m.opt.Type = func(pane, text string) error { typed = append(typed, [2]string{pane, text}); return nil }
	h.m.opt.Screen = func(pane string) (string, error) {
		return "Run the migration?" + strings.Repeat("\n", 80) + "❯ 1. Yes\n  2. No\n\n\n", nil
	}
	h.m.focus = focusSessions

	cmd := h.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	if cmd == nil {
		t.Fatal("no screen capture")
	}
	h.send(cmd())
	h.mustSee("TYPING TO", "Run the migration?", "❯ 1. Yes", "Type to alpha")

	h.typeText("1")
	h.keys("enter")
	h.keys("enter")
	want := [][2]string{{"%a", "1"}, {"%a", ""}}
	if fmt.Sprint(typed) != fmt.Sprint(want) {
		t.Fatalf("typed %v, want %v", typed, want)
	}
	h.mustSee("Pressed Enter in alpha")
	h.keys("esc")
	if h.m.mode != modeNormal || strings.Contains(h.screen(), "TYPING TO") {
		t.Fatal("esc did not leave typing mode")
	}
}

func TestCardsAndPanels(t *testing.T) {
	a := session("a", "alpha", agents.NeedsYou, time.Minute, 1)
	a.Info.Reason = "Approve the migration"
	b := session("b", "beta", agents.Working, time.Minute, 2)
	c := session("c", "gamma", agents.Working, 2*time.Minute, 3)
	h := newHarness(t, []core.Session{a, b, c}, true)
	p := h.seedProject("Nabu", "a", now)
	h.change(func(st *store.State) {
		st.AssignSession("b", p.ID, "", "beta", now)
		st.AssignSession("c", p.ID, "", "gamma", now)
	})

	// Overview: enter on the projects panel focuses the cards; enter on a
	// project card opens the project.
	h.keys("enter")
	if h.m.focus != focusCenter || h.m.cardID != "needs:a" || h.m.selKey != "a" {
		t.Fatalf("enter should highlight the first card, got focus %d card %q sel %q", h.m.focus, h.m.cardID, h.m.selKey)
	}
	h.keys("G")
	if h.m.cardID != "proj:"+p.ID {
		t.Fatalf("G should highlight the last card, got %q", h.m.cardID)
	}
	h.keys("enter")
	if h.m.scope().pid != p.ID || h.m.focus != focusCenter {
		t.Fatal("enter on a project card should open the project")
	}

	// Project: step to a session card, expand it, collapse it.
	h.keys("g", "g")
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, h.m.cardID)
		h.keys("j")
	}
	if !strings.Contains(strings.Join(ids, " "), "sess:b") {
		t.Fatalf("cards visited: %v", ids)
	}
	h.keys("g", "g")
	for h.m.cardID != "sess:b" {
		h.keys("j")
	}
	if h.m.selKey != "b" {
		t.Fatal("highlighting a session card should select its session")
	}
	center := func() string { return ansi.Strip(strings.Join(h.m.centerPage(h.m.layout()).lines, "\n")) }
	if strings.Contains(center(), "0:2 beta") {
		t.Fatal("collapsed card shows detail")
	}
	h.keys("enter")
	if !strings.Contains(center(), "0:2 beta") {
		t.Fatal("enter should expand the session card")
	}
	h.keys("esc")
	if strings.Contains(center(), "0:2 beta") {
		t.Fatal("esc should collapse the card")
	}

	// Panels.
	h.keys("space", "e")
	if h.m.layout().sideW != 0 || strings.Contains(h.screen(), "WORKSPACE") {
		t.Fatal("space e should hide the projects panel")
	}
	h.keys("h")
	if h.m.focus != focusCenter {
		t.Fatal("h should not focus a hidden panel")
	}
	h.keys("space", "l")
	if h.m.layout().wide {
		t.Fatal("space l should hide the sessions panel")
	}
	h.mustSee("SESSIONS")
	h.keys("space", "z")
	if !h.m.zen || !h.m.layout().overlay || h.m.layout().centerW != 160 {
		t.Fatalf("space z should enter full-width zen overlay mode: zen=%v lay=%+v", h.m.zen, h.m.layout())
	}
	h.keys("space", "z")
	if h.m.zen || h.m.hideSide || h.m.hideRight || !h.m.layout().wide {
		t.Fatalf("space z again should restore 3-column split: zen=%v hide=(%v,%v) lay=%+v", h.m.zen, h.m.hideSide, h.m.hideRight, h.m.layout())
	}
}

func first2[A, B any](a A, _ B) A { return a }

func TestInfraCards(t *testing.T) {
	s := session("k1", "trainer", agents.Working, time.Minute, 1)
	s.Info.Log = "/logs/k1"
	h := newHarness(t, []core.Session{s}, true)
	h.seedProject("ml", "k1", now)
	tunnel := "az network bastion tunnel --name b -g rg-a --target-resource-id /x/virtualMachines/box --resource-port 22 --port 2299"
	h.send(cloudMsg{res: map[string][]cloud.Resource{"/logs/k1": {
		{Kind: "VM", Name: "box", Scope: "rg-a", SSH: "ssh -p 2299 azureuser@127.0.0.1", Tunnel: tunnel, Last: now.Add(-20 * time.Hour), Count: 4},
		{Kind: "AKS cluster", Name: "aks1", Scope: "rg-k", Last: now.Add(-time.Hour), Count: 1},
		{Kind: "Kubernetes", Name: "aks1", Scope: "exp", Kube: "--context aks1", Last: now.Add(-time.Hour), Count: 3},
		{Kind: "Kubernetes job", Name: "train", Scope: "aks1/exp", Last: now.Add(-time.Hour), Count: 1},
	}}})
	h.m.opt.CheckLive = func(context.Context, string) ([]byte, error) {
		return []byte(`{"data":[
			{"name":"box","type":"microsoft.compute/virtualmachines","resourceGroup":"rg-a","location":"westus3","vmSize":"Standard_E32s_v5","power":"PowerState/running"},
			{"name":"aks1","type":"microsoft.containerservice/managedclusters","resourceGroup":"rg-k","location":"westus2","power":"Running","k8s":"1.36.5",
			 "pools":[{"name":"sys","count":2,"vmSize":"Standard_D4as_v5","mode":"System","powerState":{"code":"Running"}}]}]}`), nil
	}
	h.m.prices.USD = map[string]float64{"westus3|standard_e32s_v5": 2.016, "westus2|standard_d4as_v5": 0.25}
	var kubeCalls []string
	h.m.opt.Kubectl = func(_ context.Context, args ...string) ([]byte, error) {
		c := strings.Join(args, " ")
		kubeCalls = append(kubeCalls, c)
		if strings.Contains(c, "get nodes") {
			return []byte(`{"items":[{"metadata":{"name":"aks-sys-0","labels":{"agentpool":"sys"},"creationTimestamp":"2026-01-01T00:00:00Z"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`), nil
		}
		return []byte(`{"items":[{"kind":"Job","metadata":{"name":"train","namespace":"exp"},"status":{"failed":1,"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded"}]}},
			{"kind":"Job","metadata":{"name":"someone-else","namespace":"exp"},"status":{"active":1}}]}`), nil
	}
	var copied []string
	h.m.opt.Copy = func(s string) error { copied = append(copied, s); return nil }
	var launched []LaunchReq
	h.m.opt.Launch = func(r LaunchReq) (string, error) { launched = append(launched, r); return "%7", nil }

	h.keys("L")
	h.keys("space", "c")
	h.send(h.cmd())
	// The bill is totalled, and the VM nobody touched since yesterday is flagged.
	h.mustSee("$2.52/h · $60 a day at list price", "$2.02/h · running", "1 running resource no agent has touched in 12 hours")

	h.keys("l", "g", "g")
	for i := 0; h.m.cardID != "res:"+cloudID(h, "box"); i++ {
		if i > 20 {
			t.Fatalf("never reached the VM card; at %q", h.m.cardID)
		}
		h.keys("j")
	}
	h.keys("enter")
	h.mustSee("log in", tunnel[:40], "ssh -p 2299 azureuser@127.0.0.1", "E32s_v5 · $2.02/h list price when running")
	h.keys("y")
	if len(copied) != 1 || !strings.HasPrefix(copied[0], tunnel+" >/dev/null 2>&1 & sleep 10; ssh -p 2299") {
		t.Fatalf("copied %q", copied)
	}
	// s opens one shell that runs a reconnecting login script.
	shellDir := t.TempDir()
	h.m.opt.ShellDir = shellDir
	var tags, saved []string
	h.m.opt.TagShell = func(pane, key string) error { tags = append(tags, pane+" "+key); return nil }
	h.m.opt.SaveShell = func(sh store.SavedShell) { saved = append(saved, sh.Key+" "+sh.Title+" "+sh.Script) }
	h.m.opt.Launch = func(r LaunchReq) (string, error) {
		launched = append(launched, r)
		return "%7", r.BeforeType("%7")
	}
	h.keys("s")
	key := url.QueryEscape(cloudID(h, "box"))
	if len(launched) != 1 {
		t.Fatalf("launched %+v", launched)
	}
	r := launched[0]
	script := scriptPath(shellDir, "vm box", key)
	if r.Session != tmux.PoolSession || r.Window != "ml: vm box" || r.Command != "bash '"+script+"'" {
		t.Fatalf("a VM shell should run its script in the agents session, named for the project: %+v", r)
	}
	// The tag must not contain the NUL bytes resource IDs use internally;
	// tmux cannot be given one, which once made every shell untagged.
	if len(tags) != 1 || tags[0] != "%7 "+key || strings.ContainsRune(tags[0], 0) {
		t.Fatalf("tags = %q", tags)
	}
	if len(saved) != 1 || saved[0] != key+" vm box "+script {
		t.Fatalf("saved = %q", saved)
	}
	body, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`login() { ssh -t -o ControlMaster=auto -o "ControlPath=$ctl" -o ControlPersist=2m -o ServerAliveInterval=30 -o ServerAliveCountMax=4 -o ConnectTimeout=20 -p 2299 azureuser@127.0.0.1 'command -v tmux >/dev/null 2>&1 && exec tmux new-session -A -s ephor || exec "$SHELL" -l'; }`,
		"tunnel() { " + tunnel + " >/dev/null 2>&1; }",
		"port='2299'",
		`lost() { [ "$1" -eq 255 ]; }`,
	} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("script is missing %q:\n%s", want, body)
		}
	}

	// The shell is reused: s again switches to it instead of opening another.
	h.m.shells = map[string]tmux.Shell{key: {PaneID: "%7"}}
	h.keys("s")
	if len(launched) != 1 {
		t.Fatalf("s should reuse the open shell, launched %d", len(launched))
	}
	// v docks that same shell beside Ephor, and v again sends it back.
	var dockLog []string
	h.m.opt.Dock = func(id string) error { dockLog = append(dockLog, "dock "+id); return nil }
	h.m.opt.Undock = func(id string) error { dockLog = append(dockLog, "undock "+id); return nil }
	h.keys("v")
	if h.m.docked != "%7" || h.m.dockedTitle != "vm box" || len(launched) != 1 {
		t.Fatalf("v should dock the existing shell: docked=%q title=%q launched=%d", h.m.docked, h.m.dockedTitle, len(launched))
	}
	h.send(tea.FocusMsg{})
	h.mustSee("⇄ docked", "⇄ vm box")
	h.keys("v")
	if h.m.docked != "" || strings.Join(dockLog, "|") != "dock %7|undock %7" {
		t.Fatalf("v again should send the shell back: docked=%q log=%q", h.m.docked, dockLog)
	}
	// A shell that is still connected (or reconnecting) is left alone; one
	// back at its local prompt is started again.
	var retyped []string
	idle := false
	h.m.opt.Type = func(pane, text string) error { retyped = append(retyped, pane+" "+text); return nil }
	h.m.opt.PaneIdle = func(string) bool { return idle }
	h.keys("s")
	if len(retyped) != 0 {
		t.Fatalf("s typed into a connected shell: %q", retyped)
	}
	idle = true
	h.keys("s")
	if len(retyped) != 1 || retyped[0] != "%7 bash '"+script+"'" || len(launched) != 1 {
		t.Fatalf("s on an ended shell should start it again: typed=%q launched=%d", retyped, len(launched))
	}

	// After a reboot the shell is remembered: the row shows it offline and R
	// starts it again from its script.
	h.m.shells = map[string]tmux.Shell{}
	h.m.offlineShells = map[string]store.SavedShell{key: {Key: key, Title: "vm box", Window: "ml: vm box", Script: script, Project: h.m.scope().pid}}
	h.mustSee("◌ shell")
	h.keys("R")
	if len(launched) != 2 || launched[1].Command != "bash '"+script+"'" || launched[1].Window != "ml: vm box" {
		t.Fatalf("R should restart the remembered shell: %+v", launched)
	}
	if _, still := h.m.offlineShells[key]; still {
		t.Fatal("a restarted shell should no longer be offline")
	}
	h.mustSee("Reconnecting 1 machine shell.")
	h.m.opt.Dock, h.m.opt.Undock, h.m.opt.Type, h.m.opt.PaneIdle = nil, nil, nil, nil
	h.m.opt.Launch = func(r LaunchReq) (string, error) { launched = append(launched, r); return "%8", nil }
	launched = launched[:1]

	// Opening the cluster asks kubectl, with the agent's own access flags.
	h.keys("esc", "g", "g")
	for i := 0; h.m.cardID != "res:"+cloudID(h, "aks1"); i++ {
		if i > 20 {
			t.Fatalf("never reached the cluster card; at %q", h.m.cardID)
		}
		h.keys("j")
	}
	h.cmd = nil
	h.keys("enter")
	h.mustSee("NODES", "asking kubectl")
	h.send(h.cmd())
	if len(kubeCalls) != 2 || kubeCalls[0] != "--context aks1 get nodes -o json" {
		t.Fatalf("kubectl calls %q", kubeCalls)
	}
	h.mustSee("sys", "System · 2× D4as_v5", "$0.50/h", "aks-sys-0", "train", "failed (BackoffLimitExceeded)", "+ 1 other job in these namespaces: 1 running")
	h.keys("s")
	if r := launched[len(launched)-1]; !strings.HasPrefix(r.Command, "kubectl --context aks1 get nodes") || r.Pretype != "kubectl --context aks1 debug -it --image="+debugImage+" node/" {
		t.Fatalf("launched %+v", r)
	}
	h.keys("y")
	if copied[1] != "kubectl --context aks1 debug node/aks-sys-0 -it --image="+debugImage {
		t.Fatalf("copied %q", copied[1])
	}
	// A fresh answer is not asked for again until it ages.
	h.cmd = nil
	if cmd := h.m.maybeKube(false); cmd != nil && cmd() != nil {
		t.Fatal("kubectl should not be asked again within a minute")
	}
}

func cloudID(h *harness, name string) string {
	rows, _ := h.m.cloudRows(h.m.sessionsIn(h.m.scope()))
	for _, r := range rows {
		if r.Name == name {
			return r.ID()
		}
	}
	return "?"
}

func TestDockAgent(t *testing.T) {
	a := session("a", "alpha", agents.Working, time.Minute, 1)
	b := session("b", "beta", agents.Working, 2*time.Minute, 2)
	h := newHarness(t, []core.Session{a, b}, true)
	var log []string
	h.m.opt.Dock = func(id string) error { log = append(log, "dock "+id); return nil }
	h.m.opt.Undock = func(id string) error { log = append(log, "undock "+id); return nil }
	h.m.focus = focusSessions
	sel, _ := h.m.selected()
	other := map[string]string{"%a": "%b", "%b": "%a"}[sel.Pane.PaneID]

	h.keys("v")
	h.mustSee("→ IN AGENT: "+sel.Title(), "→ Typing in "+sel.Title())
	if !h.m.blurred {
		t.Fatal("docking should mark ephor blurred because tmux moves focus to the docked pane")
	}
	// Returning focus to ephor restores the active header, status, and selection bar.
	h.send(tea.FocusMsg{})
	if h.m.blurred {
		t.Fatal("FocusMsg should clear blurred state")
	}
	h.mustSee("Docked "+sel.Title(), "⇄ "+sel.Title())
	h.send(tea.BlurMsg{})
	h.mustSee("→ IN AGENT: "+sel.Title(), "→ Typing in "+sel.Title())
	h.keys("u") // keypress also restores focus and clears status so the footer shows
	if h.m.blurred {
		t.Fatal("a keypress in ephor should clear blurred state")
	}
	h.mustSee("v send back " + sel.Title())
	h.keys("j")
	h.mustSee("v dock this instead")
	h.keys("v") // swaps
	h.keys("v") // sends it back
	if w := "dock " + sel.Pane.PaneID + "|undock " + sel.Pane.PaneID + "|dock " + other + "|undock " + other; strings.Join(log, "|") != w {
		t.Fatalf("got %q, want %q", strings.Join(log, "|"), w)
	}
	if h.m.Docked() != "" {
		t.Fatal("nothing should be docked")
	}

	// An agent that exits while docked is forgotten, not sent back.
	h.keys("v")
	h.send(sessionsMsg{ss: []core.Session{a, b}[:1]})
	if h.m.Docked() != "" && h.m.Docked() != "%a" {
		t.Fatalf("docked = %q", h.m.Docked())
	}
	h.send(sessionsMsg{ss: nil})
	if h.m.Docked() != "" {
		t.Fatal("a closed pane should not stay docked")
	}

	// ctrl-l past the last panel moves to the docked agent's pane, as in
	// vim-tmux-navigator; when narrow, the cards are already the edge.
	var moved []string
	h.m.opt.SelectPane = func(dir string) error { moved = append(moved, dir); return nil }
	h.m.focus = focusSide
	h.keys("ctrl+l", "ctrl+l", "ctrl+l")
	if h.m.focus != focusSessions || strings.Join(moved, "") != "R" {
		t.Fatalf("focus %d, moved %q", h.m.focus, moved)
	}
	h.send(tea.WindowSizeMsg{Width: 98, Height: 50})
	h.m.focus = focusCenter
	h.keys("ctrl+l", "ctrl+h")
	if h.m.focus != focusCenter || strings.Join(moved, "") != "RRL" {
		t.Fatalf("narrow overlay center: focus %d, moved %q", h.m.focus, moved)
	}
	// With the right drawer open, ctrl+h closes the drawer before stepping to tmux.
	h.keys("l", "ctrl+h", "ctrl+h")
	if h.m.focus != focusCenter || strings.Join(moved, "") != "RRLL" {
		t.Fatalf("narrow overlay drawer: focus %d, moved %q", h.m.focus, moved)
	}

	// With an agent docked, ctrl-l goes straight to it from the sidebar, in
	// both the split and the overlay layout, closing any open drawer.
	h.send(tea.WindowSizeMsg{Width: 160, Height: 50})
	h.m.docked, h.m.dockedTitle = "%a", "alpha"
	moved = nil
	h.m.focus = focusSide
	h.keys("ctrl+l")
	if strings.Join(moved, "") != "R" || h.m.focus != focusSide {
		t.Fatalf("docked, split: ctrl-l from sidebar moved %q focus %d", moved, h.m.focus)
	}
	h.send(tea.WindowSizeMsg{Width: 98, Height: 50})
	h.keys("h") // open the projects drawer
	h.keys("ctrl+l")
	if strings.Join(moved, "") != "RR" || h.m.focus != focusCenter {
		t.Fatalf("docked, overlay: ctrl-l from drawer moved %q focus %d", moved, h.m.focus)
	}
	h.m.docked, h.m.dockedTitle = "", ""

	h.m.opt.Dock = nil
	h.keys("v")
	h.mustSee("needs Ephor running inside tmux")
}

func TestUXPolish(t *testing.T) {
	// Markdown cleanup strips noisy tokens while keeping link labels.
	got := cleanProse("## **Merged** `[PR #42](https://example.com/pr/42)` - check [logs](https://example.com)")
	if strings.Contains(got, "**") || strings.Contains(got, "`") || strings.Contains(got, "https://") || strings.HasPrefix(got, "#") {
		t.Fatalf("cleanProse left markdown noise: %q", got)
	}
	if !strings.Contains(got, "Merged") || !strings.Contains(got, "logs") {
		t.Fatalf("cleanProse dropped readable text: %q", got)
	}

	// Entering center auto-highlights the first card, and the footer stays
	// context-aware (no dead y/s hints on non-infra cards).
	a := session("a", "alpha", agents.Working, time.Minute, 1)
	a.Info.Ask = "Implement streaming parser"
	h := newHarness(t, []core.Session{a}, true)
	h.keys("l")
	if h.m.focus != focusCenter || h.m.cardID == "" {
		t.Fatalf("expected center focus with an active card, got focus=%d cardID=%q", h.m.focus, h.m.cardID)
	}
	h.mustNotSee("y copy")

	// Session detail does not duplicate LAST ASKED under DOING when there is
	// no AI summary for the session.
	h.mustSee("LAST ASKED")
	h.mustNotSee("DOING  summary")

	// Help screen scrolls on short terminals and still closes on esc.
	h.send(tea.WindowSizeMsg{Width: 84, Height: 16})
	h.keys("?")
	if h.m.mode != modeHelp {
		t.Fatalf("expected modeHelp, got %d", h.m.mode)
	}
	h.mustSee("more · ctrl-d")
	h.keys("j", "j")
	if h.m.helpOff == 0 {
		t.Fatal("j should scroll help on short terminals")
	}
	h.keys("esc")
	if h.m.mode != modeNormal {
		t.Fatalf("esc should close help, got %d", h.m.mode)
	}

	// Narrow/docked width uses full-width center by default, and its left
	// overlay drawer fits cleanly within width.
	h.send(tea.WindowSizeMsg{Width: 84, Height: 30})
	v := h.screen()
	if strings.Contains(v, "WORKSPACE") {
		t.Fatalf("narrow overlay mode should start on full-width brief without left drawer open:\n%s", v)
	}
	h.keys("h") // open left overlay drawer
	v = h.screen()
	if !strings.Contains(v, "WORKSPACE") || strings.Contains(v, "creat┃") {
		t.Fatalf("expected clean left overlay drawer without mid-word clipping, got:\n%s", v)
	}
	for i, line := range strings.Split(v, "\n") {
		if w := ansi.StringWidth(line); w > 84 {
			t.Fatalf("narrow line %d width %d > 84: %q", i, w, line)
		}
	}

	// Left-click focuses the clicked panel and selects rows.
	h.send(tea.WindowSizeMsg{Width: 160, Height: 40})
	h.m.focus = focusSide
	h.send(tea.MouseMsg{X: 140, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if h.m.focus != focusSessions {
		t.Fatalf("left-click in right pane should focus sessions, got %d", h.m.focus)
	}
	h.send(tea.MouseMsg{X: 4, Y: 3, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if h.m.focus != focusSide {
		t.Fatalf("left-click in left pane should focus sidebar, got %d", h.m.focus)
	}
}

func TestParkAgents(t *testing.T) {
	a := session("a", "alpha", agents.Working, time.Minute, 1)
	b := session("b", "beta", agents.Working, 2*time.Minute, 2)
	c := session("c", "gamma", agents.Ready, 3*time.Minute, 3)
	c.Pane.SessionName = tmux.PoolSession

	h := newHarness(t, []core.Session{a, b, c}, true)
	var log []string
	h.m.opt.Dock = func(id string) error { log = append(log, "dock "+id); return nil }
	h.m.opt.Undock = func(id string) error { log = append(log, "undock "+id); return nil }
	h.m.opt.Rehome = func(id string) error { log = append(log, "rehome "+id); return nil }
	h.m.opt.Park = func(id string) (bool, error) { log = append(log, "park "+id); return true, nil }
	h.m.focus = focusSessions

	// Dock alpha, then press P (park all): beta parks immediately, gamma is
	// skipped (already in agents), and alpha stays docked but is re-homed.
	h.keys("v")
	h.keys("P")
	if h.m.Docked() != "%a" {
		t.Fatalf("park-all should keep docked agent open, got %q", h.m.Docked())
	}
	h.mustSee("Parked 1 agent in agents (docked agent will return there too).")
	want := "dock %a|rehome %a|park %b"
	if strings.Join(log, "|") != want {
		t.Fatalf("log = %q, want %q", strings.Join(log, "|"), want)
	}

	// Pressing p directly on the docked session re-homes and undocks it into agents.
	log = nil
	h.keys("p")
	if h.m.Docked() != "" {
		t.Fatalf("p on docked session should undock it, got %q", h.m.Docked())
	}
	if strings.Join(log, "|") != "rehome %a|undock %a" {
		t.Fatalf("p on docked log = %q", strings.Join(log, "|"))
	}
	h.mustSee("Parked alpha in agents.")

	// :park-all also works from command mode.
	log = nil
	h.keys(":")
	h.typeText("park-all")
	h.keys("enter")
	if strings.Join(log, "|") != "park %a|park %b" {
		t.Fatalf(":park-all log = %q", strings.Join(log, "|"))
	}
}

func TestUndockFromAnywhere(t *testing.T) {
	a := session("a", "alpha", agents.Working, time.Minute, 1)
	b := session("b", "beta", agents.Working, 2*time.Minute, 2)
	h := newHarness(t, []core.Session{a, b}, true)
	h.seedProject("one", "a", now)
	h.seedProject("two", "b", now)
	var log []string
	h.m.opt.Dock = func(id string) error { log = append(log, "dock "+id); return nil }
	h.m.opt.Undock = func(id string) error { log = append(log, "undock "+id); return nil }

	// Dock alpha inside project "one", then browse away to project "two" and
	// focus the sidebar: V should still undock alpha directly.
	h.keys("L")
	h.m.focus = focusSessions
	h.keys("v")
	if h.m.Docked() != "%a" {
		t.Fatalf("expected alpha docked, got %q", h.m.Docked())
	}
	h.keys("L") // switch to project "two" where beta is selected
	h.mustSee("V undock alpha", "v dock this instead")
	h.m.focus = focusSide
	h.keys("V")
	if h.m.Docked() != "" {
		t.Fatalf("V from sidebar should undock alpha, got %q", h.m.Docked())
	}
	if strings.Join(log, "|") != "dock %a|undock %a" {
		t.Fatalf("log = %q", strings.Join(log, "|"))
	}

	// V when nothing is docked gives a friendly status, and :undock also works.
	h.keys("V")
	h.mustSee("Nothing is docked.")
	h.m.focus = focusSessions
	h.keys("v")
	h.keys(":")
	h.typeText("undock")
	h.keys("enter")
	if h.m.Docked() != "" {
		t.Fatalf(":undock should clear docked session, got %q", h.m.Docked())
	}
}

func TestVimCounts(t *testing.T) {
	var ss []core.Session
	for i := range 15 {
		ss = append(ss, session(fmt.Sprintf("s%02d", i), fmt.Sprintf("sess-%02d", i), agents.Working, time.Duration(i+1)*time.Minute, i+1))
	}
	h := newHarness(t, ss, true)
	for i := range 6 {
		h.seedProject(fmt.Sprintf("proj-%d", i+1), fmt.Sprintf("s%02d", i), now)
	}

	// Sessions list: 10j jumps 10 items, 4k jumps back 4, 3G jumps to 3rd item (idx 2).
	h.m.focus = focusSessions
	h.keys("1", "0", "j")
	if h.m.sessIdx != 10 {
		t.Fatalf("10j sessIdx = %d, want 10", h.m.sessIdx)
	}
	h.keys("4", "k")
	if h.m.sessIdx != 6 {
		t.Fatalf("4k sessIdx = %d, want 6", h.m.sessIdx)
	}
	h.keys("3", "G")
	if h.m.sessIdx != 2 {
		t.Fatalf("3G sessIdx = %d, want 2", h.m.sessIdx)
	}
	h.keys("5", "g", "g")
	if h.m.sessIdx != 4 {
		t.Fatalf("5gg sessIdx = %d, want 4", h.m.sessIdx)
	}

	// Esc cancels a typed count without clearing an active filter.
	h.m.filter = "sess"
	h.keys("7")
	h.mustSee("7")
	h.keys("esc")
	if h.m.count != 0 || h.m.filter != "sess" {
		t.Fatalf("esc should cancel count only: count=%d filter=%q", h.m.count, h.m.filter)
	}
	h.m.filter = ""

	// Sidebar & project stepping: 3j jumps 3 sidebar rows, 2L steps 2 projects.
	h.m.focus = focusSide
	h.keys("g", "g")
	h.keys("3", "j")
	if h.m.sideIdx != 3 {
		t.Fatalf("3j sideIdx = %d, want 3", h.m.sideIdx)
	}
	h.keys("2", "L")
	if h.m.sideIdx != 5 {
		t.Fatalf("2L sideIdx = %d, want 5", h.m.sideIdx)
	}

	// Center cards on Overview: 3j jumps 3 project cards, 2G jumps to 2nd card.
	h.keys("g", "g") // Overview
	h.m.focus = focusCenter
	h.m.firstCard()
	pg := h.m.centerPage(h.m.layout())
	h.keys("3", "j")
	if got := h.m.cardIndex(pg.cards); got != 3 {
		t.Fatalf("3j card index = %d, want 3", got)
	}
	h.keys("2", "G")
	if got := h.m.cardIndex(pg.cards); got != 1 {
		t.Fatalf("2G card index = %d, want 1", got)
	}

	// Organize mode supports count prefixes too.
	h.m.focus = focusSessions
	h.keys("m")
	h.keys("4", "j")
	if h.m.orgIdx != 4 {
		t.Fatalf("organize 4j orgIdx = %d, want 4", h.m.orgIdx)
	}
	h.keys("2", "k")
	if h.m.orgIdx != 2 {
		t.Fatalf("organize 2k orgIdx = %d, want 2", h.m.orgIdx)
	}
	h.keys("esc")
}

func TestScheduledSessionDisplay(t *testing.T) {
	s := session("p1", "prover", agents.Working, 12*time.Minute, 1)
	s.Info.Scheduled = "every 20m"
	h := newHarness(t, []core.Session{s}, true)
	h.seedProject("Harness", "p1", now)

	// Overview places the scheduled session under HAPPENING NOW (not FOLLOW UP) with its cadence.
	h.mustSee("HAPPENING NOW", "every 20m")
	h.mustNotSee("FOLLOW UP")

	// Project view shows the cadence in the session card and right pane.
	h.keys("L")
	h.mustSee("WORK IN MOTION", "every 20m · 12m", "working · every 20m")
}

func TestCompactSidebarAndThreadHappening(t *testing.T) {
	s1 := session("s1", "pt train", agents.Working, time.Minute, 1)
	s2 := session("s2", "pt serving", agents.Ready, 2*time.Minute, 2)
	s3 := session("s3", "slides", agents.Ready, 3*time.Minute, 3)
	h := newHarness(t, []core.Session{s1, s2, s3}, true)

	p1, _ := h.m.st.AddProject("Nabu", now)
	th1, _ := h.m.st.AddThread(p1.ID, "Training")
	th2, _ := h.m.st.AddThread(p1.ID, "Serving")
	p2, _ := h.m.st.AddProject("Presentations", now)
	th3, _ := h.m.st.AddThread(p2.ID, "AI Research")
	h.m.st.AssignSession(s1.Key, p1.ID, th1.ID, "", now)
	h.m.st.AssignSession(s2.Key, p1.ID, th2.ID, "", now)
	h.m.st.AssignSession(s3.Key, p2.ID, th3.ID, "", now)
	h.m.sums.Projects[p1.ID] = summary.Summary{
		Headline: "Training and serving advancing",
		Now:      "Training runs waves while serving checked A100 capacity.",
		Sessions: map[string]string{
			s1.Key: "Running wave 8 training checks.",
			s2.Key: "Confirmed A100 fits full context.",
		},
	}
	h.m.rebuildSide()

	// Sidebar PROJECTS has no blank gap line between Nabu's last thread and Presentations.
	sideLines, _ := h.m.buildSide(28, 30)
	servingIdx, presIdx := -1, -1
	for i, l := range sideLines {
		plain := ansi.Strip(l)
		if strings.Contains(plain, "Serving") {
			servingIdx = i
		}
		if strings.Contains(plain, "Presentations") {
			presIdx = i
		}
	}
	if servingIdx < 0 || presIdx != servingIdx+1 {
		t.Fatalf("expected Presentations immediately after Serving, got servingIdx=%d presIdx=%d", servingIdx, presIdx)
	}

	// Opening the Training thread scopes HAPPENING NOW to Training's session, not the whole project summary.
	for i, it := range h.m.side {
		if it.kind == sideThread && it.tid == th1.ID {
			h.m.sideIdx = i
			break
		}
	}
	h.mustSee("HAPPENING NOW", "Running wave 8 training checks.")
	h.mustNotSee("Confirmed A100 fits full context.")
}

func TestFocusedRelativeNumbers(t *testing.T) {
	ss := []core.Session{
		session("s1", "alpha", agents.Working, time.Minute, 1),
		session("s2", "beta", agents.Ready, 2*time.Minute, 2),
		session("s3", "gamma", agents.Ready, 3*time.Minute, 3),
	}
	h := newHarness(t, ss, true)
	h.seedProject("One", "s1", now)
	h.seedProject("Two", "s2", now)
	h.seedProject("Three", "s3", now)

	// Sidebar focused by default: non-active rows show dim relative offsets,
	// active row stays clean, and unfocused sessions list has no numbers.
	h.m.focus = focusSide
	h.m.sideIdx = 0
	sideLines, _ := h.m.buildSide(30, 30)
	sidePlain := ansi.Strip(strings.Join(sideLines, "\n"))
	if !strings.Contains(sidePlain, " 1 ◇ Unassigned") || !strings.Contains(sidePlain, " 2 ● One") {
		t.Fatalf("expected relative numbers in focused sidebar, got:\n%s", sidePlain)
	}
	if strings.Contains(sidePlain, " 0 ≡ Overview") {
		t.Fatalf("active sidebar row should not display 0, got:\n%s", sidePlain)
	}
	sessLines, _, _ := h.m.buildSessionRows(40, 20)
	sessPlain := ansi.Strip(strings.Join(sessLines, "\n"))
	if strings.Contains(sessPlain, " 1 ✓ beta") {
		t.Fatalf("unfocused session list should not display relative numbers, got:\n%s", sessPlain)
	}

	// Focusing sessions moves relative numbers there and clears them from sidebar.
	h.m.focus = focusSessions
	h.m.selectSession(0)
	sessLines, _, _ = h.m.buildSessionRows(40, 20)
	sessPlain = ansi.Strip(strings.Join(sessLines, "\n"))
	if !strings.Contains(sessPlain, " 1 ✓ beta") || !strings.Contains(sessPlain, " 2 ✓ gamma") {
		t.Fatalf("expected relative numbers in focused session list, got:\n%s", sessPlain)
	}
	sideLines, _ = h.m.buildSide(30, 30)
	sidePlain = ansi.Strip(strings.Join(sideLines, "\n"))
	if strings.Contains(sidePlain, " 1 ◇ Unassigned") {
		t.Fatalf("unfocused sidebar should not display relative numbers, got:\n%s", sidePlain)
	}

	// Focusing center renders relative card offsets in the middle margin.
	h.m.focus = focusCenter
	h.m.firstCard()
	v := h.screen()
	if !strings.Contains(v, "│ 1 ") {
		t.Fatalf("expected center card relative offset in margin, got:\n%s", v)
	}

	// :nornu hides relative numbers and persists the flag; space # toggles back on.
	h.keys(":")
	h.typeText("nornu")
	h.keys("enter")
	if !h.m.st.NoRelativeNumbers {
		t.Fatal(":nornu should persist NoRelativeNumbers")
	}
	h.m.focus = focusSide
	sideLines, _ = h.m.buildSide(30, 30)
	if strings.Contains(ansi.Strip(strings.Join(sideLines, "\n")), " 1 ◇ Unassigned") {
		t.Fatal("relative numbers should stay hidden after :nornu")
	}
	h.keys(" ", "#")
	if h.m.st.NoRelativeNumbers {
		t.Fatal("space # should toggle relative numbers back on")
	}

	// Organize modal shows relative numbers when enabled.
	h.m.focus = focusSessions
	h.keys("m")
	orgPlain := ansi.Strip(strings.Join(h.m.viewOrganize(60), "\n"))
	if !strings.Contains(orgPlain, " 1 ") {
		t.Fatalf("expected relative numbers in organize modal, got:\n%s", orgPlain)
	}
	h.keys("esc")
}

func TestHoldAndFollowUpWorkflow(t *testing.T) {
	s1 := session("s1", "pt train", agents.Working, time.Minute, 1)
	s2 := session("s2", "pt serving", agents.Ready, 2*time.Hour, 2)
	s3 := session("s3", "docs cleanup", agents.Ready, 3*time.Hour, 3)
	h := newHarness(t, []core.Session{s1, s2, s3}, true)
	h.m.change(func(st *store.State) error {
		p1, _ := st.AddProject("Nabu", now)
		p2, _ := st.AddProject("Docs", now)
		st.AssignSession(s1.Key, p1.ID, "", "", now)
		st.AssignSession(s2.Key, p1.ID, "", "", now)
		st.AssignSession(s3.Key, p2.ID, "", "", now)
		return nil
	})

	// Pause glyph stays single-width so panel columns never misalign.
	if w := ansi.StringWidth("‖"); w != 1 {
		t.Fatalf("pause glyph width = %d, want 1", w)
	}

	// Initially both finished sessions appear under FOLLOW UP on Overview.
	h.mustSee("FOLLOW UP", "pt serving", "docs cleanup")

	// Holding docs cleanup from the session list removes it from FOLLOW UP and shows on hold.
	h.m.focus = focusSessions
	h.m.syncSelectionTo(s3.Key)
	h.keys("x")
	if !h.m.st.Holds[s3.Key].At.Equal(now) {
		t.Fatalf("expected hold persisted for %s, got %+v", s3.Key, h.m.st.Holds)
	}
	h.mustSee("1 on hold", "on hold")

	// X attaches a blocker note, displayed in session row, detail pane, and project ON HOLD section.
	h.keys("X")
	h.typeText("waiting on PR #3449 review")
	h.keys("enter")
	h.mustSee("waiting on PR #3449 review")
	h.keys("L", "L") // open Docs project
	h.mustSee("ON HOLD", "docs cleanup", "waiting on PR #3449 review")

	// Pressing x on Docs in the sidebar resumes the held session back to follow up.
	h.m.focus = focusSide
	h.keys("x")
	if _, ok := h.m.st.Holds[s3.Key]; ok {
		t.Fatal("x on an all-held project should resume its sessions")
	}
	h.mustSee("Resumed 1 session in Docs")

	// Pressing x on Nabu in the sidebar holds its finished session while leaving the working one active.
	h.keys("H") // back to Nabu
	h.keys("x")
	if _, ok := h.m.st.Holds[s2.Key]; !ok {
		t.Fatal("expected pt serving to be placed on hold")
	}
	if _, ok := h.m.st.Holds[s1.Key]; ok {
		t.Fatal("working session pt train must not be placed on hold")
	}
	h.mustSee("1 still active")

	// Auto-wake: when pt serving gets newer activity on refresh, it leaves OnHold automatically.
	s2Woken := s2
	s2Woken.Info.UpdatedAt = now.Add(5 * time.Minute)
	h.send(sessionsMsg{ss: []core.Session{s1, s2Woken, s3}})
	for _, s := range h.m.sessions {
		if s.Key == s2.Key && s.State(now.Add(6*time.Minute)) != agents.Ready {
			t.Fatalf("woken session state = %v, want follow up", s.State(now.Add(6*time.Minute)))
		}
	}

	// :hold <note> and :resume work from command mode.
	h.m.focus = focusSessions
	h.m.syncSelectionTo(s2.Key)
	h.keys(":")
	h.typeText("hold pick up Monday")
	h.keys("enter")
	if h.m.st.Holds[s2.Key].Reason != "pick up Monday" {
		t.Fatalf(":hold reason = %q, want pick up Monday", h.m.st.Holds[s2.Key].Reason)
	}
	h.keys(":")
	h.typeText("resume")
	h.keys("enter")
	if _, ok := h.m.st.Holds[s2.Key]; ok {
		t.Fatal(":resume should clear the hold")
	}
}

func TestOfflineRestoreAndDismissWorkflow(t *testing.T) {
	dir := t.TempDir()
	snapPath := filepath.Join(dir, "snapshot.json")

	offActive := core.Session{
		Key:     "copilot:11111111-aaaa-bbbb-cccc-000000000001",
		Kind:    "copilot",
		Pane:    tmux.Pane{WindowName: "nabu", Path: dir},
		Info:    agents.Info{Kind: "copilot", ID: "11111111-aaaa-bbbb-cccc-000000000001", Name: "pt train", Cwd: dir, State: agents.Offline, UpdatedAt: now.Add(-2 * time.Hour)},
		Offline: true,
	}
	offActive2 := core.Session{
		Key:     "claude:22222222-aaaa-bbbb-cccc-000000000002",
		Kind:    "claude",
		Pane:    tmux.Pane{WindowName: "eval", Path: dir},
		Info:    agents.Info{Kind: "claude", ID: "22222222-aaaa-bbbb-cccc-000000000002", Name: "eval runner", Cwd: dir, State: agents.Offline, UpdatedAt: now.Add(-3 * time.Hour)},
		Offline: true,
	}
	offHeld := core.Session{
		Key:     "copilot:33333333-aaaa-bbbb-cccc-000000000003",
		Kind:    "copilot",
		Pane:    tmux.Pane{WindowName: "docs", Path: dir},
		Info:    agents.Info{Kind: "copilot", ID: "33333333-aaaa-bbbb-cccc-000000000003", Name: "docs cleanup", Cwd: dir, State: agents.Offline, UpdatedAt: now.Add(-4 * time.Hour)},
		Offline: true,
	}
	snap := &store.Snapshot{
		ServerID: "200:1700009999",
		Recoverable: []store.SavedSession{
			{Key: offActive.Key, Kind: offActive.Kind, ID: offActive.Info.ID, Title: offActive.Info.Name, WindowName: "nabu", Cwd: dir, SeenAt: offActive.Info.UpdatedAt},
			{Key: offActive2.Key, Kind: offActive2.Kind, ID: offActive2.Info.ID, Title: offActive2.Info.Name, WindowName: "eval", Cwd: dir, SeenAt: offActive2.Info.UpdatedAt},
			{Key: offHeld.Key, Kind: offHeld.Kind, ID: offHeld.Info.ID, Title: offHeld.Info.Name, WindowName: "docs", Cwd: dir, SeenAt: offHeld.Info.UpdatedAt},
		},
	}
	if err := snap.Save(snapPath); err != nil {
		t.Fatal(err)
	}

	var launched []LaunchReq
	var docked []string
	var shown []string
	paneSeq := 0

	h := newHarness(t, []core.Session{offActive, offActive2, offHeld}, true)
	h.m.opt.SnapshotPath = snapPath
	h.m.opt.Launch = func(r LaunchReq) (string, error) {
		launched = append(launched, r)
		paneSeq++
		return fmt.Sprintf("%%9%d", paneSeq), nil
	}
	h.m.opt.Dock = func(paneID string) error { docked = append(docked, paneID); return nil }
	h.m.opt.Undock = func(paneID string) error { return nil }
	h.m.opt.Show = func(paneID string) error { shown = append(shown, paneID); return nil }
	h.m.opt.Summarize = func(ctx context.Context, prompt string) (string, error) {
		t.Fatal("maybeSummarize must not auto-summarize offline-only projects")
		return "", nil
	}
	h.m.change(func(st *store.State) error {
		p, _ := st.AddProject("Nabu", now)
		st.AssignSession(offActive.Key, p.ID, "", "", now)
		st.AssignSession(offActive2.Key, p.ID, "", "", now)
		st.AssignSession(offHeld.Key, p.ID, "", "", now)
		st.SetHold(offHeld.Key, now, "next sprint")
		return nil
	})
	if cmd := h.m.maybeSummarize(); cmd != nil {
		t.Fatal("offline-only project should not queue a summary rewrite")
	}

	// Offline glyph is single-width and Overview displays the RECOVERABLE card.
	if w := ansi.StringWidth("◌"); w != 1 {
		t.Fatalf("offline glyph width = %d, want 1", w)
	}
	h.mustSee("RECOVERABLE", "3 offline", "pt train", "docs cleanup", "next sprint")

	// Pressing v on an offline session resumes it in agents and immediately docks it.
	h.m.focus = focusSessions
	h.m.syncSelectionTo(offActive.Key)
	h.keys("v")
	if len(launched) != 1 || launched[0].Session != tmux.PoolSession || launched[0].Command != "copilot --resume=11111111-aaaa-bbbb-cccc-000000000001" {
		t.Fatalf("unexpected v launch: %+v", launched)
	}
	if len(docked) != 1 || docked[0] != "%91" || h.m.docked != "%91" {
		t.Fatalf("expected restored pane to be docked, docked=%v m.docked=%q", docked, h.m.docked)
	}

	// Pressing R on Overview restores remaining active offline sessions and skips the held one.
	h.m.focus = focusSide
	h.keys("R")
	if len(launched) != 2 || launched[1].Command != "claude --resume 22222222-aaaa-bbbb-cccc-000000000002" {
		t.Fatalf("R should restore only active offline session eval runner, got %+v", launched)
	}
	h.mustSee("Skipped 1 on hold")

	// Pressing d while focused on the remaining held offline session dismisses it from recovery.
	h.m.focus = focusSessions
	h.m.syncSelectionTo(offHeld.Key)
	h.keys("d")
	loaded, err := store.LoadSnapshot(snapPath)
	if err != nil || len(loaded.Recoverable) != 0 {
		t.Fatalf("expected snapshot Recoverable empty after restore+dismiss, got %+v err=%v", loaded.Recoverable, err)
	}
	if len(h.m.st.Projects) != 1 {
		t.Fatal("dismissing an offline session must not delete its project")
	}

	// Pressing enter on an offline session resumes and jumps to it via Show.
	h.m.sessions = []core.Session{offActive}
	h.m.syncSelectionTo(offActive.Key)
	h.m.focus = focusSessions
	var order []string
	h.m.opt.Show = func(paneID string) error {
		order = append(order, "show:"+paneID)
		shown = append(shown, paneID)
		return nil
	}
	h.m.opt.Launch = func(r LaunchReq) (string, error) {
		paneSeq++
		pane := fmt.Sprintf("%%9%d", paneSeq)
		order = append(order, "new:"+pane)
		if r.BeforeType != nil {
			if err := r.BeforeType(pane); err != nil {
				return pane, err
			}
		}
		order = append(order, "type:"+r.Command)
		return pane, nil
	}
	h.keys("enter")
	if len(shown) != 1 || shown[0] != "%93" {
		t.Fatalf("enter on offline session should jump via Show, got %v", shown)
	}
	if strings.Join(order, " -> ") != "new:%93 -> show:%93 -> type:copilot --resume=11111111-aaaa-bbbb-cccc-000000000001" {
		t.Fatalf("Show must run before typing resume command so OSC color queries see an attached client; got %v", order)
	}

	// parkPaneMsg parks background-restored panes into agents, and rehomes any pane
	// that was docked before the timer fired.
	var parked, rehomed []string
	h.m.opt.Park = func(paneID string) (bool, error) { parked = append(parked, paneID); return true, nil }
	h.m.opt.Rehome = func(paneID string) error { rehomed = append(rehomed, paneID); return nil }
	h.m.docked = "%91"
	h.send(parkPaneMsg{panes: []string{"%91", "%92"}})
	if len(rehomed) != 1 || rehomed[0] != "%91" || len(parked) != 1 || parked[0] != "%92" {
		t.Fatalf("parkPaneMsg: rehomed=%v parked=%v, want [%%91] [%%92]", rehomed, parked)
	}

	// Regression: a refresh firing right after v-docking an offline session
	// (before zsh finishes starting copilot) must NOT forget m.docked.
	var undocked []string
	h.m.opt.Undock = func(paneID string) error { undocked = append(undocked, paneID); return nil }
	h.m.opt.PaneExists = func(paneID string) bool { return paneID == "%94" }
	h.m.opt.Dock = func(paneID string) error { return nil }
	h.m.docked, h.m.dockedTitle = "", ""
	h.m.sessions = []core.Session{offActive}
	h.m.syncSelectionTo(offActive.Key)
	h.m.focus = focusSessions
	h.keys("v") // launches %94 and docks it
	if h.m.docked != "%94" {
		t.Fatalf("expected %%94 docked, got %q", h.m.docked)
	}
	// Immediate poll before %94 appears as a live agent must keep m.docked.
	h.send(sessionsMsg{ss: nil})
	if h.m.docked != "%94" {
		t.Fatalf("dockGone dropped booting docked pane: docked=%q", h.m.docked)
	}
	// V still undocks it cleanly, and if m.docked was lost, DockedPane recovers it.
	h.m.docked = ""
	h.m.opt.DockedPane = func() string { return "%94" }
	h.keys("V")
	if len(undocked) != 1 || undocked[0] != "%94" {
		t.Fatalf("V should recover and undock %%94 via DockedPane, got %v", undocked)
	}

	// :reopen brings back closed assigned sessions into snapshot.json Recoverable.
	h.m.opt.LookupSaved = func(key string, a store.Assignment) (store.SavedSession, bool) {
		if key == offActive.Key {
			return store.SavedSession{Key: offActive.Key, Kind: "copilot", ID: offActive.Info.ID, Title: "pt train", Cwd: dir, SeenAt: now}, true
		}
		return store.SavedSession{}, false
	}
	h.m.sessions = nil
	h.keys(":")
	h.typeText("reopen")
	h.keys("enter")
	loaded, err = store.LoadSnapshot(snapPath)
	if err != nil || len(loaded.Recoverable) != 1 || loaded.Recoverable[0].Key != offActive.Key {
		t.Fatalf(":reopen should re-add closed assigned session to snapshot.json, got %+v err=%v", loaded.Recoverable, err)
	}
}

func TestOverlayDrawerZenMode(t *testing.T) {
	s1 := session("s1", "pt train", agents.Working, time.Minute, 1)
	s2 := session("s2", "pt serving", agents.Ready, 5*time.Minute, 2)
	h := newHarness(t, []core.Session{s1, s2}, false)
	h.seedProject("Nabu", "s1", now)
	h.m.st.AssignSession(s2.Key, h.m.st.Projects[0].ID, "", "", now)

	// On a wide screen, space z toggles full-width zen overlay mode with zero center reflow.
	h.keys("space", "z")
	if !h.m.zen || !h.m.layout().overlay || h.m.layout().centerW != 160 || h.m.focus != focusCenter {
		t.Fatalf("zen layout = %+v focus=%d", h.m.layout(), h.m.focus)
	}
	h.mustSee("zen", "h projects", "l sessions")

	// Opening the left drawer keeps centerW == 160 (overlay, not squeezing) and exact row widths.
	h.keys("space", "e")
	if h.m.layout().drawer != drawerLeft || h.m.layout().centerW != 160 {
		t.Fatalf("left drawer layout = %+v", h.m.layout())
	}
	vLeft := h.screen()
	if !strings.Contains(vLeft, "WORKSPACE") || !strings.Contains(vLeft, "┃") {
		t.Fatalf("expected left overlay drawer with border, got:\n%s", vLeft)
	}
	for i, line := range strings.Split(vLeft, "\n") {
		if w := ansi.StringWidth(line); w != 160 {
			t.Fatalf("left drawer row %d width = %d, want 160", i, w)
		}
	}

	// Switching to the right drawer replaces the left drawer (only one open at a time).
	h.keys("space", "l")
	if h.m.layout().drawer != drawerRight || h.m.layout().centerW != 160 {
		t.Fatalf("right drawer layout = %+v", h.m.layout())
	}
	vRight := h.screen()
	if !strings.Contains(vRight, "Sessions") || !strings.Contains(vRight, "┃") {
		t.Fatalf("expected right overlay drawer with border, got:\n%s", vRight)
	}
	for i, line := range strings.Split(vRight, "\n") {
		if w := ansi.StringWidth(line); w != 160 {
			t.Fatalf("right drawer row %d width = %d, want 160", i, w)
		}
	}

	// Clicking outside the right drawer dismisses it back to center.
	h.send(tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if h.m.focus != focusCenter || h.m.layout().drawer != drawerNone {
		t.Fatalf("click outside drawer should dismiss it: focus=%d drawer=%d", h.m.focus, h.m.layout().drawer)
	}

	// Docking from the right drawer closes the drawer so the brief sits cleanly beside the agent.
	h.m.opt.Dock = func(string) error { return nil }
	h.m.opt.Undock = func(string) error { return nil }
	h.keys("l", "v")
	if h.m.docked == "" || h.m.focus != focusCenter {
		t.Fatalf("docking from overlay sessions drawer should dock and close drawer: docked=%q focus=%d", h.m.docked, h.m.focus)
	}

	// Esc dismisses an open drawer (and clears filter first if set).
	h.keys("h")
	if h.m.layout().drawer != drawerLeft {
		t.Fatalf("h from center should open left drawer, got %+v", h.m.layout())
	}
	h.keys("esc")
	if h.m.layout().drawer != drawerNone || h.m.focus != focusCenter {
		t.Fatalf("esc should close left drawer: focus=%d drawer=%d", h.m.focus, h.m.layout().drawer)
	}

	// :zen toggles back to 3-column split.
	h.keys(":")
	h.typeText("zen")
	h.keys("enter")
	if h.m.zen || !h.m.layout().wide {
		t.Fatalf(":zen should exit zen overlay mode back to 3-column split: zen=%v lay=%+v", h.m.zen, h.m.layout())
	}
}

func TestUnreadSessions(t *testing.T) {
	a := session("a", "alpha", agents.Ready, time.Minute, 1)
	b := session("b", "beta", agents.Ready, 2*time.Hour, 2)
	c := session("c", "gamma", agents.Working, time.Minute, 3)
	h := newHarness(t, []core.Session{a, b, c}, true)
	if !h.m.st.UnreadSince.Equal(now) {
		t.Fatalf("first run should set the unread baseline to now, got %v", h.m.st.UnreadSince)
	}
	// Pretend tracking began an hour ago: alpha finished after that, beta before.
	if _, err := store.Update(h.path, func(st *store.State) error { st.UnreadSince = now.Add(-time.Hour); return nil }); err != nil {
		t.Fatal(err)
	}
	h.seedProject("Nabu", "a", now)
	h.m.change(func(st *store.State) error {
		st.AssignSession("b", st.Projects[0].ID, "", "beta", now)
		return nil
	})
	if !h.m.isUnread(a) || h.m.isUnread(b) || h.m.isUnread(c) {
		t.Fatalf("unread: a=%v b=%v c=%v, want only alpha", h.m.isUnread(a), h.m.isUnread(b), h.m.isUnread(c))
	}
	h.mustSee("1 unread", "]u jumps")

	// ]u selects the unread session without marking it read.
	h.keys("]", "u")
	if h.m.selKey != "a" || h.m.focus != focusSessions || !h.m.isUnread(a) {
		t.Fatalf("]u: sel=%q focus=%d unread=%v", h.m.selKey, h.m.focus, h.m.isUnread(a))
	}

	// U marks it read and persists that.
	h.keys("U")
	h.mustSee("Marked alpha read.")
	if h.m.isUnread(a) {
		t.Fatal("U should mark alpha read")
	}
	if st, _ := store.Load(h.path); !st.Seen["a"].Equal(now) {
		t.Fatalf("seen time not saved: %+v", st.Seen)
	}

	// A new finished turn makes it unread again; having its pane on screen in
	// an attached tmux session reads it on the next refresh.
	a2 := a
	a2.Info.UpdatedAt = now.Add(time.Second)
	h.send(sessionsMsg{ss: []core.Session{a2, b, c}})
	if !h.m.isUnread(a2) {
		t.Fatal("a turn finished after the last look should be unread")
	}
	a2.Pane.SessionAttached, a2.Pane.WindowLive, a2.Pane.PaneActive = true, true, true
	h.send(sessionsMsg{ss: []core.Session{a2, b, c}})
	if h.m.isUnread(a2) {
		t.Fatal("an on-screen pane should be marked read")
	}

	// Docking reads a session too.
	b2 := b
	b2.Info.UpdatedAt = now.Add(2 * time.Second)
	h.send(sessionsMsg{ss: []core.Session{a2, b2, c}})
	h.m.opt.Dock = func(string) error { return nil }
	h.m.opt.Undock = func(string) error { return nil }
	h.m.focus = focusSessions
	h.m.syncSelectionTo("b")
	h.keys("v")
	if h.m.isUnread(b2) {
		t.Fatal("docking should mark the session read")
	}
	h.keys("]", "u")
	h.mustSee("Nothing unread.")
}

func TestAutoNameSessions(t *testing.T) {
	a := session("a", "pt serving", agents.Ready, time.Minute, 1)
	a.Info.ID = "a"
	a.Pane.SessionName, a.Pane.WindowPanes = "agents", 1
	busy := session("b", "trainer", agents.Working, time.Minute, 2)
	busy.Info.ID = "b"
	busy.Pane.SessionName, busy.Pane.WindowPanes = "agents", 1
	h := newHarness(t, []core.Session{a, busy}, true)
	var typed []string
	var windows []string
	screen := "─────\n❯\n─────\n -- INSERT --"
	h.m.opt.Type = func(pane, text string) error { typed = append(typed, pane+" "+text); return nil }
	h.m.opt.Screen = func(string) (string, error) { return screen, nil }
	h.m.opt.RenameWindow = func(win, name string) error { windows = append(windows, win+" "+name); return nil }

	h.seedProject("Nabu", "a", now)
	h.m.change(func(st *store.State) error {
		p := &st.Projects[0]
		th, _ := st.AddThread(p.ID, "Serving")
		st.AssignSession("a", p.ID, th.ID, "", now)
		st.AssignSession("b", p.ID, th.ID, "", now)
		return nil
	})
	h.send(sessionsMsg{ss: []core.Session{a, busy}})

	// The idle session gets /rename typed into it and its window renamed; the
	// busy one only gets its window renamed.
	if len(typed) != 1 || typed[0] != "%a /rename Nabu › Serving · pt serving" {
		t.Fatalf("typed = %q", typed)
	}
	if strings.Join(windows, "|") != "@a Nabu/Serving: pt serving|@b Nabu/Serving: trainer" {
		t.Fatalf("windows = %q", windows)
	}

	// Once the agent reports the new name, Ephor remembers the original base.
	a.Info.Name = "Nabu › Serving · pt serving"
	a.Pane.WindowName = "Nabu/Serving: pt serving"
	h.send(sessionsMsg{ss: []core.Session{a, busy}})
	if rec := h.m.st.AutoNames["a"]; rec.Base != "pt serving" || rec.Name != a.Info.Name {
		t.Fatalf("auto name record = %+v", rec)
	}
	if got, _ := h.m.sessionByKey("a"); got.Title() != "pt serving" {
		t.Fatalf("Ephor should still show the short name, got %q", got.Title())
	}

	// Moving it to another project swaps the prefix instead of stacking it.
	h.m.change(func(st *store.State) error {
		p, _ := st.AddProject("Infra", now)
		st.AssignSession("a", p.ID, "", "", now)
		return nil
	})
	typed = nil
	h.send(sessionsMsg{ss: []core.Session{a, busy}})
	if len(typed) != 1 || typed[0] != "%a /rename Infra · pt serving" {
		t.Fatalf("after move typed = %q", typed)
	}

	// Never type over a draft, into vim normal mode, or into an on-screen pane.
	for _, sc := range []string{"❯ half a thought", "❯\n -- NORMAL --"} {
		screen = sc
		h.m.renameTry = map[string]renameTry{}
		typed = nil
		h.send(sessionsMsg{ss: []core.Session{a, busy}})
		if len(typed) != 0 {
			t.Fatalf("typed into %q: %q", sc, typed)
		}
	}
	screen = "❯"
	onScreen := a
	onScreen.Pane.SessionAttached, onScreen.Pane.WindowLive, onScreen.Pane.PaneActive = true, true, true
	h.m.renameTry = map[string]renameTry{}
	typed = nil
	h.send(sessionsMsg{ss: []core.Session{onScreen, busy}})
	if len(typed) != 0 {
		t.Fatalf("typed into an on-screen pane: %q", typed)
	}

	// :set noautoname stops it.
	h.keys(":")
	h.typeText("set noautoname")
	h.keys("enter")
	h.m.renameTry = map[string]renameTry{}
	typed = nil
	h.send(sessionsMsg{ss: []core.Session{a, busy}})
	if !h.m.st.NoAutoName || len(typed) != 0 {
		t.Fatalf("noautoname: flag=%v typed=%q", h.m.st.NoAutoName, typed)
	}
}

func TestTrueColorTerminal(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	cases := []struct {
		kv   map[string]string
		want bool
	}{
		{map[string]string{"WT_SESSION": "x", "TERM": "xterm-256color"}, true},
		{map[string]string{"TERM_PROGRAM": "iTerm.app"}, true},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, false},
		{map[string]string{"TERM": "xterm-256color"}, false},
		{map[string]string{"WT_SESSION": "x", "NO_COLOR": "1"}, false},
	}
	for _, c := range cases {
		if got := trueColorTerminal(env(c.kv)); got != c.want {
			t.Errorf("trueColorTerminal(%v) = %v, want %v", c.kv, got, c.want)
		}
	}
}

func TestReconnectScriptRuns(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	// A fake ssh that loses the connection twice, then ends the way a remote
	// shell does when you type exit 0; and a sleep that returns at once.
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("ssh", `n=$(cat "`+count+`" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+count+`"
[ "$n" -lt 3 ] && exit 255
exit "${FINAL:-0}"
`)
	fake("sleep", "exit 0\n")
	run := func(final string) (int, string) {
		os.Remove(count)
		script := filepath.Join(dir, "shell.sh")
		os.WriteFile(script, []byte(reconnectScript("vm box", login{ssh: "ssh -p 2299 azureuser@127.0.0.1"})), 0o700)
		cmd := exec.Command(bash, script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FINAL="+final)
		out, _ := cmd.CombinedOutput()
		n, _ := os.ReadFile(count)
		return cmd.ProcessState.ExitCode(), strings.TrimSpace(string(n)) + "\n" + string(out)
	}
	code, out := run("0")
	if code != 0 || !strings.HasPrefix(out, "3\n") || strings.Count(out, "reconnecting in") != 2 {
		t.Fatalf("two drops then exit should reconnect twice and stop with 0: code=%d\n%s", code, out)
	}
	code, out = run("7")
	if code != 7 || !strings.HasPrefix(out, "3\n") {
		t.Fatalf("the remote shell's own exit status should end the loop: code=%d\n%s", code, out)
	}

	// With a tunnel: the script starts it, waits for its port, logs in
	// through it, and stops it on the way out.
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	// The real sleep this time: the script waits on it for the tunnel.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "ssh"), []byte("#!/usr/bin/env bash\n(exec 3<>/dev/tcp/127.0.0.1/"+port+") 2>/dev/null || exit 9\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir2, "tunnel.sh")
	os.WriteFile(script, []byte(reconnectScript("vm box", login{
		tunnel: py + " -m http.server " + port + " --bind 127.0.0.1",
		ssh:    "ssh -p " + port + " azureuser@127.0.0.1",
		port:   port,
	})), 0o700)
	cmd := exec.Command(bash, script)
	cmd.Env = append(os.Environ(), "PATH="+dir2+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("login through the tunnel failed: %v\n%s", err, out)
	}
	// Stopping is a signal, so give the tunnel a moment to let go of the port.
	for i := 0; portOpen(port); i++ {
		if i > 20 {
			t.Fatal("the script should stop its tunnel when it exits")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestScheduledVersusActive(t *testing.T) {
	busy := session("busy", "trainer", agents.Working, time.Minute, 1)
	idle := session("idle", "prover", agents.Working, 2*time.Minute, 2)
	idle.Info.Scheduled, idle.Info.Idle, idle.Info.NextCheck = "every 20m", true, now.Add(7*time.Minute)
	h := newHarness(t, []core.Session{idle, busy}, true)

	if w := ansi.StringWidth(waitGlyph); w != 1 {
		t.Fatalf("wait glyph width = %d, want 1", w)
	}
	h.mustSee("● 1 working", "◷ 1 scheduled", "every 20m · next in 7m")

	// The busy one is listed first, and the waiting one says so plainly.
	ss := append([]core.Session{}, h.m.sessions...)
	core.SortSessions(ss, now)
	if ss[0].Key != "busy" {
		t.Fatalf("busy sessions should sort before waiting ones, got %s first", ss[0].Key)
	}
	h.m.focus = focusSessions
	h.m.syncSelectionTo("idle")
	h.mustSee("scheduled · every 20m · next in 7m")

	// Summaries are told it is idle, not working.
	h.seedProject("Harness", "idle", now)
	in := h.m.summaryInput(h.m.st.Projects[0].ID)
	if len(in.Sessions) != 1 || !strings.HasPrefix(in.Sessions[0].State, "idle until its next scheduled check-in") {
		t.Fatalf("summary state = %+v", in.Sessions)
	}

	// A check-in that is overdue says so.
	if got := core.UntilNext(now.Add(-time.Minute), now); got != "check-in due" {
		t.Fatalf("overdue = %q", got)
	}
}

// remoteFrom runs cmd, unpacking batches, and returns the remoteMsg it makes.
func remoteFrom(t *testing.T, cmd tea.Cmd) remoteMsg {
	t.Helper()
	var find func(tea.Cmd) (remoteMsg, bool)
	find = func(c tea.Cmd) (remoteMsg, bool) {
		if c == nil {
			return remoteMsg{}, false
		}
		switch msg := c().(type) {
		case remoteMsg:
			return msg, true
		case tea.BatchMsg:
			for _, sub := range msg {
				if rm, ok := find(sub); ok {
					return rm, true
				}
			}
		}
		return remoteMsg{}, false
	}
	rm, ok := find(cmd)
	if !ok {
		t.Fatal("no poll of the machines")
	}
	return rm
}

func TestRemoteSessions(t *testing.T) {
	local := session("loc", "local one", agents.Ready, time.Hour, 1)
	h := newHarness(t, []core.Session{local}, true)
	h.seedProject("Interp", "loc", now)
	var pid, tid string
	h.m.change(func(st *store.State) error {
		p := &st.Projects[0]
		th, _ := st.AddThread(p.ID, "Red team")
		pid, tid = p.ID, th.ID
		return nil
	})

	dir := t.TempDir()
	key := url.QueryEscape("VM\x00vm-box")
	ctl := ctlPath(dir, key)
	if err := os.WriteFile(ctl, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.m.opt.ShellDir = dir
	h.m.opt.SavedShells = func() []store.SavedShell {
		return []store.SavedShell{{Key: key, Project: pid, Thread: tid}}
	}
	var asked []string
	var listErr error
	h.m.opt.ListRemote = func(_ context.Context, c string) (remote.Listing, error) {
		asked = append(asked, c)
		return remote.Listing{Host: "vm-box", Sessions: []remote.Session{{Key: "r1", Kind: "claude", Pane: "%4",
			Where: "agents:2 fuzz", Window: "fuzz",
			Info: agents.Info{Name: "fuzzer\nrm -rf ~ #(touch pwned)", State: agents.NeedsYou, Reason: "allow curl?", UpdatedAt: now}}}}, listErr
	}
	shells := map[string]tmux.Shell{key: {PaneID: "%9"}}
	h.m.remoteAt = time.Time{}
	cmd := h.send(sessionsMsg{ss: []core.Session{local}, shells: shells})
	h.send(remoteFrom(t, cmd))
	if len(asked) != 1 || asked[0] != ctl {
		t.Fatalf("the machine should be asked once through its shell's socket, asked %q", asked)
	}

	// It lands in the thread the machine's shell was opened from.
	h.m.selectSide(sideItem{kind: sideThread, pid: pid, tid: tid})
	h.mustSee("vm-box · agents:2 fuzz")
	if v := h.m.visible(); len(v) != 1 || v[0].Key != "r1" {
		t.Fatalf("thread should hold only the remote session, got %v", v)
	}
	if v := h.m.sessionsIn(sideItem{kind: sideInbox}); len(v) != 0 {
		t.Fatalf("a placed remote session should not be in the inbox: %v", v)
	}

	// enter opens a window attached to it through the shared connection.
	var launched []LaunchReq
	var tags []string
	h.m.opt.TagShell = func(pane, k string) error { tags = append(tags, k); return nil }
	h.m.opt.Launch = func(r LaunchReq) (string, error) {
		launched = append(launched, r)
		if r.BeforeType != nil {
			_ = r.BeforeType("%20")
		}
		return "%20", nil
	}
	h.m.syncSelectionTo("r1")
	h.m.focus = focusSessions
	h.keys("enter")
	if len(launched) != 1 || len(tags) != 1 || !strings.HasPrefix(tags[0], attachPrefix) {
		t.Fatalf("enter should open one tagged attach window: launched=%v tags=%q status=%q", launched, tags, h.m.status)
	}
	path := strings.Trim(strings.TrimPrefix(launched[0].Command, "bash "), "'")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, want := range []string{"ControlPath=" + ctl, "ProxyCommand=false", "-t %4", "new-session -t", "destroy-unattached on"} {
		if !strings.Contains(script, want) {
			t.Fatalf("attach script is missing %q:\n%s", want, script)
		}
	}
	for _, l := range strings.Split(script, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "rm -rf") {
			t.Fatalf("a remote session name must not escape into the script:\n%s", script)
		}
	}
	if out, err := exec.Command("bash", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("attach script does not parse: %v\n%s", err, out)
	}
	if strings.Contains(launched[0].Window, "#") {
		t.Fatalf("a remote name must not carry tmux formats into a window name: %q", launched[0].Window)
	}
	if !strings.Contains(launched[0].Window, "Interp/Red team") {
		t.Fatalf("attach window should be named after its place, got %q", launched[0].Window)
	}

	// Typing to it reads and types into the machine's pane.
	var calls []string
	h.m.opt.RemoteTmux = func(c string) tmux.Client {
		return tmux.Client{Run: func(args ...string) (string, error) {
			calls = append(calls, c+" "+strings.Join(args, " "))
			return "Allow curl? (y/n)", nil
		}}
	}
	h.send(h.m.startReply()())
	h.mustSee("Allow curl? (y/n)")
	h.typeText("y")
	h.keys("enter")
	if len(calls) != 1 {
		t.Fatalf("typing to a machine should wait for the background command, calls=%q", calls)
	}
	h.send(h.cmd())
	h.mustSee("Sent to")
	if want := ctl + " send-keys -t %4 -l -- y"; len(calls) < 2 || calls[len(calls)-2] != want {
		t.Fatalf("typing should go to the machine's pane; calls=%q", calls)
	}

	// A failed poll is shown on the machine, and closing its shell drops
	// its sessions.
	listErr = remote.ErrTooOld
	h.m.remoteAt = time.Time{}
	h.send(remoteFrom(t, h.m.maybeRemote(true)))
	if mark := ansi.Strip(h.m.remoteMark(key)); !strings.Contains(mark, "too old") {
		t.Fatalf("machine mark should explain the failed poll, got %q", mark)
	}
	h.send(sessionsMsg{ss: []core.Session{local}, shells: map[string]tmux.Shell{}})
	if _, ok := h.m.sessionByKey("r1"); ok {
		t.Fatal("a machine whose shell closed should not keep showing its sessions")
	}
}

func TestShellScriptSharesItsConnection(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	// A fake ssh that records its arguments: no master answers -O check, and
	// the login ends the way typing exit does.
	fake := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\ncase \"$*\" in *'-O check'*) exit 255;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	ctl := filepath.Join(dir, "box.ctl")
	if err := os.WriteFile(ctl, nil, 0o600); err != nil { // left by a master that died
		t.Fatal(err)
	}
	script := filepath.Join(dir, "shell.sh")
	os.WriteFile(script, []byte(reconnectScript("vm box", login{ssh: "ssh -i k azureuser@10.0.0.4", ctl: ctl, remote: "tmux new-session -A -s ephor"})), 0o700)
	cmd := exec.Command(bash, script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(calls)
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "-O check") || !strings.Contains(lines[2], "-O exit") {
		t.Fatalf("want check, login, then stop the master; got %q", lines)
	}
	for _, want := range []string{"-t ", "ControlMaster=auto", "ControlPath=" + ctl, "ControlPersist=", "azureuser@10.0.0.4 tmux new-session -A -s ephor"} {
		if !strings.Contains(lines[1], want) {
			t.Fatalf("login %q is missing %s", lines[1], want)
		}
	}
	if _, err := os.Stat(ctl); err == nil {
		t.Fatal("a stale control socket should be removed before logging in")
	}
	if ctlPath(strings.Repeat("d", 90), "k") != "" {
		t.Fatal("a socket path too long for Unix sockets should turn sharing off")
	}
}
