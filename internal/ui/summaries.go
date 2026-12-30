package ui

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Anthony50102/ephor/internal/agents"
	"github.com/Anthony50102/ephor/internal/cloud"
	"github.com/Anthony50102/ephor/internal/core"
	"github.com/Anthony50102/ephor/internal/store"
	"github.com/Anthony50102/ephor/internal/summary"
)

// DefaultSummaryEvery is the shortest gap between automatic rewrites of one
// project's summary. Agents change their logs constantly; a summary that
// churns every few seconds is noise and costs model calls.
const DefaultSummaryEvery = 5 * time.Minute

const summaryTimeout = 2 * time.Minute

type summaryMsg struct {
	pid string
	sum summary.Summary
	err error
}

func (m Model) summaryFor(pid string) (summary.Summary, bool) {
	if m.sums == nil {
		return summary.Summary{}, false
	}
	s, ok := m.sums.Projects[pid]
	return s, ok && s.Now != ""
}

func stateName(st agents.State) string {
	switch st {
	case agents.NeedsYou:
		return "waiting on the user"
	case agents.Working:
		return "working"
	case agents.Ready:
		return "finished a turn, awaiting user follow-up"
	case agents.OnHold:
		return "on hold (parked by user)"
	case agents.Quiet:
		return "idle for over a week"
	case agents.Ended:
		return "ended"
	case agents.Offline:
		return "offline (saved from previous tmux session)"
	}
	return "unknown"
}

func (m Model) summaryInput(pid string) summary.Input {
	now := m.opt.Now()
	p := m.st.Project(pid)
	in := summary.Input{Project: p.Name, Purpose: p.Purpose}
	for _, t := range p.Threads {
		in.Threads = append(in.Threads, t.Name)
	}
	if p.Purpose == "" && m.sums != nil {
		in.PrevPurpose = m.sums.Projects[pid].Purpose
	}
	ss := m.sessionsIn(sideItem{kind: sideProject, pid: pid})
	core.SortSessions(ss, now)
	for _, s := range ss {
		var thread string
		if a, ok := m.st.Assign[s.Key]; ok && a.Thread != "" {
			if t := p.Thread(a.Thread); t != nil {
				thread = t.Name
			}
		}
		state := stateName(s.State(now))
		if s.Waiting(now) {
			// Not doing anything right now, so the summary should not say
			// it is actively working.
			state = "idle until its next scheduled check-in, not doing anything right now"
			if s.Info.Scheduled == "background" {
				state = "idle, waiting for a background command to finish"
			} else if n := schedNote(s, now); n != "" {
				state += " (" + n + ")"
			}
		} else if s.State(now) == agents.Working && s.Info.Scheduled != "" {
			if s.Info.Scheduled == "background" {
				state = "working (waiting on background command)"
			} else {
				state = "working (scheduled check-in " + s.Info.Scheduled + ")"
			}
		} else if s.State(now) == agents.OnHold && s.HoldReason != "" {
			state = "on hold: " + s.HoldReason
		}
		si := summary.SessionInput{
			Key: s.Key, Title: s.Title(), Thread: thread, Kind: s.Kind, State: state,
			Reason: s.Info.Reason, Branch: s.Info.Branch, Updated: s.Info.UpdatedAt,
			Arc: s.Info.Arc, FirstAsk: s.Info.FirstAsk, Checkpoint: s.Info.Checkpoint, Said: s.Info.Said,
		}
		for _, a := range s.Info.Asks {
			si.Asks = append(si.Asks, a.Text)
		}
		if len(si.Asks) == 0 && s.Info.Ask != "" {
			si.Asks = []string{s.Info.Ask}
		}
		for _, r := range s.Info.Results {
			si.Results = append(si.Results, r.Text)
		}
		in.Sessions = append(in.Sessions, si)
	}
	rows, _ := m.cloudRows(ss)
	for _, r := range rows {
		if len(in.Cloud) == 6 || r.Gone() {
			break
		}
		in.Cloud = append(in.Cloud, r.Line())
	}
	return in
}

// staleSummary reports whether a project's summary should be rewritten now.
func (m Model) staleSummary(pid string, now time.Time) bool {
	cur := m.sums.Projects[pid]
	if cur.Input == summary.Fingerprint(m.summaryInput(pid)) {
		return false
	}
	last := cur.At
	if cur.Tried.After(last) {
		last = cur.Tried
	}
	return last.IsZero() || now.Sub(last) >= m.opt.SummaryEvery
}

// maybeSummarize starts at most one summary at a time, preferring the project
// on screen, then the rest in sidebar order.
func (m *Model) maybeSummarize() tea.Cmd {
	if m.opt.Summarize == nil || m.sumBusy != "" || !m.loaded {
		return nil
	}
	if m.opt.SummaryPath != "" {
		// Another Ephor may have just written one.
		m.sums = summary.LoadCache(m.opt.SummaryPath)
	}
	now := m.opt.Now()
	order := []string{m.scope().pid}
	for _, p := range m.st.Projects {
		order = append(order, p.ID)
	}
	for _, pid := range order {
		if pid == "" || m.st.Project(pid) == nil || m.liveCount(sideItem{kind: sideProject, pid: pid}) == 0 {
			continue
		}
		if m.staleSummary(pid, now) {
			return m.startSummary(pid)
		}
	}
	return nil
}

func (m *Model) startSummary(pid string) tea.Cmd {
	in := m.summaryInput(pid)
	now := m.opt.Now()
	prompt := summary.Prompt(in, now)
	run := m.opt.Summarize
	m.sumBusy = pid
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), summaryTimeout)
		defer cancel()
		out, err := run(ctx, prompt)
		if err != nil {
			return summaryMsg{pid: pid, err: err, sum: summary.Summary{Input: summary.Fingerprint(in), At: now}}
		}
		s, err := summary.Parse(out, in)
		s.Input, s.At = summary.Fingerprint(in), now
		return summaryMsg{pid: pid, sum: s, err: err}
	}
}

func (m *Model) gotSummary(msg summaryMsg) {
	m.sumBusy = ""
	if m.opt.SummaryPath != "" {
		m.sums = summary.LoadCache(m.opt.SummaryPath)
	}
	next := msg.sum
	if msg.err != nil {
		// Keep the last good text and when it was written; record the
		// failed attempt separately so it backs off.
		prev := m.sums.Projects[msg.pid]
		prev.Err, prev.Tried = msg.err.Error(), next.At
		next = prev
		m.setErr(fmt.Errorf("summary for %s failed: %w", m.placeName(msg.pid, ""), msg.err))
	}
	m.sums.Projects[msg.pid] = next
	if m.opt.SummaryPath != "" {
		if err := m.sums.Save(m.opt.SummaryPath); err != nil {
			m.setErr(fmt.Errorf("could not save summaries: %w", err))
		}
	}
}

// forceSummary rewrites the summary for the project on screen now.
func (m *Model) forceSummary() tea.Cmd {
	pid := m.scope().pid
	switch {
	case m.opt.Summarize == nil:
		m.setErr(fmt.Errorf("summaries are off (see --summarizer)"))
	case pid == "":
		m.setErr(fmt.Errorf("select a project first"))
	case m.sumBusy != "":
		m.setStatus("Already writing a summary for " + m.placeName(m.sumBusy, ""))
	case m.liveCount(sideItem{kind: sideProject, pid: pid}) == 0:
		m.setStatus("No live sessions to summarize.")
	default:
		m.setStatus("Writing a summary for " + m.placeName(pid, "") + "…")
		return m.startSummary(pid)
	}
	return nil
}

// SummaryInput builds what the model would see for one project, for the
// summarize command.
func SummaryInput(st *store.State, sums *summary.Cache, ss []core.Session, pid string, now time.Time, res map[string][]cloud.Resource, live map[string]cloud.Live) summary.Input {
	m := Model{opt: Options{Now: func() time.Time { return now }}, st: st, sums: sums, sessions: ss, cloudRes: res, cloudLive: live}
	return m.summaryInput(pid)
}
