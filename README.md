# Ephor

A keyboard-first control panel for the GitHub Copilot CLI and Claude Code
sessions you run in tmux. It answers three questions without making you scroll
through every window:

- **What needs me?** Sessions waiting on a question or an approval.
- **What is moving, and why?** Projects, what each one is for, and what its
  sessions are working on right now.
- **What finished?** Recent results, with markers for anything new since you
  last looked.

Works on Linux and macOS. It reads agent state from disk and tmux, and only
types into an agent when you ask it to, or to rename it (see below).

## Install

Requires Go 1.24+ and tmux 3.2+.

```sh
go build -o ~/.local/bin/ephor ./cmd/ephor
```

Optional tmux binding that opens the panel in its own window, or returns to it
if it is already open:

```tmux
bind-key E new-window -S -n ephor ephor
```

## Use

```sh
ephor          # open the panel
ephor list     # print sessions as a table
ephor list --json
ephor restore [--all] [--dry-run]     # resume offline sessions after a reboot
ephor summarize nabu            # write one project's summary now
ephor summarize --dry-run nabu  # print the prompt the model would see
ephor cloud nabu                # every cloud resource the project's sessions touched, checked with Azure
```

New sessions appear in **Unassigned**. Create a project with `n`, describe it
with `e`, then select a session and press `m` to move it into the project (or
`a` to accept a suggestion). Inside tmux, `enter` switches your client to the
session's window; outside tmux it attaches.

### Starting and steering agents

Press `o` in a project or thread to start Copilot there. Ephor asks for
the folder (it suggests where that project's latest session runs) and an
optional first task. It then opens a new tmux window in a detached `agents`
session (keeping your main tmux window bar clean) and types this into it:

```sh
copilot --session-id <new uuid> --name '<project or thread>' -i '<task>'
```

Ephor chooses the session ID, so the session is filed under the project
before Copilot starts. It appears and is selected within a few seconds. The
command is typed into a shell rather than run directly, so your shell setup
applies and the window keeps a shell when Copilot exits. Agents still live in
tmux, so they keep running when Ephor closes.

Press `i` on a session to type to it without leaving. The middle pane shows a
live view of its terminal. `enter` sends your text and presses Enter, so `1`
then `enter` answers a numbered approval prompt. `enter` on an empty line only
presses Enter. `esc` returns to the panel. It is for quick one-line answers.

For real work, press `v` to dock the session: its actual tmux pane moves into
Ephor's window, on the right, and takes the keyboard. You are typing in
the agent itself, with multi-line input, paste, and scrollback. Move between
it and Ephor with your usual tmux pane keys (`ctrl-h` / `ctrl-l` with
vim-tmux-navigator). `V` (or `:undock`) sends the docked session back from
anywhere in Ephor; `v` on the same session also sends it back, and `v` on
another session swaps. Docking only moves the pane, so the agent never notices.
Quitting Ephor sends a docked agent back, and if Ephor crashes,
the next start sends it back. Docking needs Ephor running inside tmux.

To clear existing agent windows out of your main tmux session, press `P` (or
`:park-all`) to move every live agent window into the background `agents`
session without touching your regular shells. Press `p` (or `:park`) to park
just the selected session. If an agent is currently docked when you run `P`,
it stays open beside Ephor and returns to `agents` when you undock it.

Keys follow LazyVim and the Snacks explorer, including Vim count prefixes
(`10j`, `5k`, `5G`, `3ctrl-e`, `2L`, `2]d`). Press `space` for a which-key menu
of actions.

The screen has three panels on wide terminals: projects on the left, the brief
in the middle, and sessions on the right. The brief is a column of cards. Focus
it with `l` or `enter`, step through cards with `j` / `k`, and press `enter` to
open a project or thread card or to expand any other card in place. Highlighting
a session card also selects that session, so `i`, `m`, and `a` act on it.

On narrow terminals (including when an agent is docked beside Ephor), or
whenever you toggle zen mode with `space z` (`:zen`), Ephor uses an **overlay
drawer layout**: the middle brief gets 100% of the width and never reflows,
while `h` / `space e` slides the projects drawer over the left edge and `l` /
`space l` slides the sessions drawer over the right edge (`esc` or clicking
outside closes the drawer). On wide screens outside zen mode, `space e` and
`space l` toggle the pinned side panels.

Sessions are **named after their project and thread** so anyone listing tmux
windows or agent sessions, including other agents, can see what each one is
part of. A session `pt serving` filed under Nabu › Serving becomes
`Nabu › Serving · pt serving`, and its tmux window `Nabu/Serving: pt serving`.
Moving a session swaps the prefix, unassigning removes it, and renaming a
project or thread updates every session in it. Ephor's own views keep showing
the short name. tmux windows are renamed directly; the agent itself is renamed
by typing its `/rename` command, which Ephor only does when the agent is idle
at an empty prompt and its pane is not docked or on your screen, so it never
mixes with something you are typing. `:set noautoname` turns this off.

Machines and clusters under **INFRASTRUCTURE** can be docked like agents.
Highlight one and press `v` to dock a shell on it beside Ephor; `v` again
sends it back. `s` switches to that shell instead. Each resource gets one
shell, kept in the background `agents` session and reused, so you never stack
up duplicate ssh windows. Rows with a shell show `● shell`, or `⇄ docked`
while docked.

A machine's shell opens in a tmux session named `ephor` on the machine (a
plain login shell if it has no tmux), shared by every shell Ephor opens
there. Anything you start in it, such as Claude Code, keeps running when the
connection drops, and the shell comes back to it. Press the tmux prefix twice
to reach the machine's tmux.

A machine's shell **keeps its connection** the way an agent session is kept.
It logs in the way the agent did (its own `ssh`, a Bastion tunnel, or
`az ssh vm`) through a small script in `~/.local/state/ephor/shells/`, with
ssh keepalives. When the connection drops (network change, laptop sleep, or
an expired Bastion token), it restarts the tunnel and reconnects by itself,
backing off up to a minute between tries. Typing `exit` on the machine ends it
for good, as does ctrl-c while it waits, and it gives up after 30 failed tries
in a row (for example when the VM is deallocated). `s` or `v` on a shell that
has ended starts it again in the same window. Shells are also remembered
across reboots and tmux restarts: afterwards the row shows `◌ shell`, `R` in
that project (or `ephor restore`) reconnects the ones whose machines are still
running, `v` / `s` reconnect one, and `:dismiss all` forgets them.

**Agents on a machine show up beside your local ones.** While a machine's
shell is connected, Ephor asks the machine's own `ephor list --full` for its
sessions every 10 seconds, through the shell's ssh connection (the shell's
login is an ssh connection master with a control socket next to its script).
They appear in the project and thread you opened the machine's shell from,
labelled `<machine> · <session:window>`, with the same states, unread marks,
holds, and summaries as local sessions; `m` moves one elsewhere. `enter`
opens a window on the session in the machine's tmux (its own view, so the
machine shell keeps showing what it was), `v` docks it,
and `i` types to it without leaving Ephor. In an attached window, press the
tmux prefix twice to reach the machine's tmux. The machine's row shows how
many agents it has, or why it could not list them. Ephor never logs in or
starts a tunnel to do this: with the shell closed there is no polling, and an
attached window waits for the shell to reconnect. Text from the machine is
treated as untrusted: control characters are stripped and pane IDs checked
before use. The machine needs this version of `ephor` installed (the ring0
`push-dev-config.sh` copies it), and a shell opened by an older Ephor needs to
be started again (type `exit` in it, then `s` or `v`) to share its connection.

A session is **unread** (a magenta `●` and a bold title) when it finished a
turn you have not looked at yet. Docking it, jumping to it, typing to it, or
having its pane on screen in an attached tmux session marks it read. `]u` /
`[u` step through unread sessions, and `U` (or `:read`, `:read all`) marks the
selected session, thread, or project read without opening it. The sidebar
shows unread counts per project and thread. Read state is kept in
`state.json`; work that finished before unread tracking began starts as read.

Ephor dims itself when keyboard focus leaves its pane (it uses terminal focus
events, so tmux needs `set -g focus-events on`). While an agent is docked and
focused, the header shows `→ IN AGENT: <name>` and the footer shows how to get
back. For a matching cue on the agent side, give tmux a bright active pane
border, for example `set -g pane-active-border-style 'fg=#82aaff'` with
`set -g pane-border-lines heavy`.

| Key | Action |
| --- | --- |
| `j` / `k`, `gg` / `G` | move in the focused panel: projects, cards, or sessions |
| `h` / `l`, `tab` | move one panel left / right, like `ctrl-w h` / `ctrl-w l` |
| `ctrl-h/j/k/l` | move one panel, or past the edge to the next tmux pane; with an agent docked, `ctrl-l` goes straight to it from any panel |
| `enter` on a card | open a project or thread card; expand any other card (`esc` collapses) |
| `space e` / `space l` / `space z` | toggle the projects panel / sessions panel / both (zen) |
| `H` / `L` | previous / next project (like buffers) |
| `]d` / `[d` | next / previous session that needs you (like diagnostics) |
| `ctrl-d` / `ctrl-u`, `ctrl-e` / `ctrl-y`, mouse wheel | scroll the middle pane by half a page or a line. The wheel over the sidebar or session list moves the selection. Hold `shift` to select text with the mouse. |
| `enter` in the sessions panel | jump to the session's tmux window |
| `i` / `o` | type a quick answer to the session / start Copilot in this project or thread |
| `v` | dock the session's real terminal beside Ephor; `v` again sends it back |
| `p` / `P` | park this session / all live agent windows into the background `agents` tmux session |
| `m` / `a` | move session to a project / accept suggestion |
| `n` `t` `e` `r` `d` | new project, new thread, describe, rename, delete |
| `/` | filter sessions (`esc` clears); `space space` searches all |
| `u` / `space s` | refresh now / rewrite this project's summary |
| `v` / `s` / `y` on an INFRASTRUCTURE row | dock a shell on the machine or cluster beside Ephor (`v` again sends it back) / switch to that shell / copy how to reach it |
| `space c` | check cloud resources with Azure (and open clusters with kubectl) now |
| `:q`, `:new <name>`, `:park`, `:park-all`, `:help` | command line |
| `space`, `?` | which-key menu, all keys |

`ctrl-h` and `ctrl-l` only reach Ephor if your tmux
`vim-tmux-navigator` check treats it like Vim. Add `ephor` to the
process pattern. Like Neovim, Ephor then moves between its own panels
first and hands off to tmux at the edge. When the window is narrow, the cards
panel counts as the right edge, so one `ctrl-l` reaches a docked agent.
The pattern:

```tmux
vim_pattern='([^[:space:]]+/)?g?\.?(view|l?n?vim?x?|fzf|ephor)(diff)?(-wrapped)?'
```

Colors are fixed in meaning: amber needs you, green is working, cyan is
finished and ready for your next instruction, hollow is quiet (nothing new in a
day). The palette is Tokyo Night Moon.

A working session is either actually doing something (`● working`, in the
middle of a turn) or only waiting (`◷ scheduled`): its turn is over and it is
idle until its next scheduled check-in, shown as `every 15m · next in 7m`, or
until a background command finishes. Both count as busy, so neither shows as
follow up or unread; the header counts them separately, busy sessions list
first, and summaries are told a waiting session is idle. `ephor list` shows
`scheduled` (or `waiting`) in the STATE column, and `--json` adds `idle` and
`nextCheck`.

## How it works

Every 3 seconds Ephor lists tmux panes, walks each pane's process tree to
find `copilot` or `claude`, and reads that agent's own session files.

- **Copilot CLI.** Each running process holds
  `~/.copilot/session-state/<id>/inuse.<pid>.lock`, which ties the process to
  its session. State comes from the tail of `events.jsonl`: an unanswered
  `permission.requested` or `ask_user` means it needs you, a finished turn
  means ready, anything else in flight means working. Logs can be gigabytes,
  so they are read backward from the end and cached until they change.
- **Claude Code.** Transcripts live in `~/.claude/projects/<encoded cwd>/`.
  When exactly one Claude process runs in a directory, Ephor uses the
  newest transcript written since that process started. Approval prompts are
  not logged, so it also checks the bottom of the pane for a prompt.

Sessions are identified by the agent's session ID, not the tmux window, so a
session keeps its project when you resume it somewhere else. Sessions without
a known ID fall back to their tmux pane.

Projects, threads, and assignments are stored in
`$XDG_STATE_HOME/ephor/state.json` (default
`~/.local/state/ephor/state.json`). Use `--state` to point elsewhere.
If the file cannot be parsed, Ephor exits rather than overwrite it. You can run several
panels at once: each edit locks the file, rereads it, and applies only that
edit, and every refresh picks up edits made elsewhere.

## Summaries

Each project gets a short, plain-language "happening now" paragraph, written
for someone who knows the project but not the code, plus one line per session.
The summary also carries a bold headline for the card, and a "next up" step
when the agents' own messages make one clear.
If a project has no description, the model also suggests one (`e` to accept or
edit).

- **Input.** For each session in the project: its state, its last few asks,
  its last two completion summaries, and the agent's latest message. Long text
  is clipped. Run `ephor summarize --dry-run <project>` to see the exact
  prompt.
- **When.** Only when that input changes, and at most once per project every
  5 minutes (`--summary-every`). One call runs at a time, starting with the
  project on screen. `space s` rewrites the current project now. A failed call
  keeps the last good summary and waits before retrying.
- **Who writes it.** By default the Copilot CLI, if it is installed, with
  `claude-haiku-4.5`, no tools, and no custom instructions. The prompt goes
  over stdin, so it does not show in `ps`. Calls take about 15-45 seconds.

| Flag | Env | Default |
| --- | --- | --- |
| `--summarizer` | `EPHOR_SUMMARIZER` | `auto`: `copilot` if on PATH, else off. Also `copilot`, `off`, or any shell command that reads the prompt on stdin and prints JSON, for example `'claude -p --model haiku'`. |
| `--summary-model` | `EPHOR_SUMMARY_MODEL` | `claude-haiku-4.5` |
| `--summary-every` | | `5m` |

Things to know:

- Snippets of your agents' transcripts go to the model provider behind your
  CLI, the same one your agents already use.
- Each Copilot summary call is a real Copilot session, so these short sessions
  appear in `copilot --resume` history. They run from
  `~/.local/state/ephor/summarizer`, so they are easy to tell apart.
- Summaries are cached in `summaries.json` next to the state file. Deleting it
  is safe.

## Cloud resources

The project brief has an **INFRASTRUCTURE** section, and the session detail a
shorter **CLOUD** list for that session alone, showing the cloud resources the
agents worked with: VMs, AKS clusters and node pools,
Kubernetes jobs, model deployments, registries, storage, SSH hosts, and so on.
Each row says whether the agent created, used, or deleted it, and when.

It comes from the shell commands the agents ran (`az`, `kubectl`, `helm`,
`ssh`, `scp`, `rsync`), read from their session logs. Then Ephor asks
Azure what is still there (see below). From the logs alone:

- A row means the agent named that resource in a command, not that it still
  exists. "deleted" means the agent ran a delete; it might have failed.
- Names built at run time (`-n "vm-$(date +%s)"`, loop variables) are skipped.
  Variables set earlier in the same command (`RG=x; az ... -g $RG`) are
  resolved.
- Commands run on a remote host over SSH, or through scripts, are not seen.
- Read-only noise is left out: tokens, `az rest`, boards, repos, pipelines,
  role assignments, and listings. Network plumbing, identities, and resource
  groups the agent did not create are counted on one line instead of listed.
- Kubernetes jobs and Helm releases are folded into their cluster's row. The
  cluster is named after `--context` or the kubeconfig file name.

Logs can be gigabytes, so each one is read once and then only from where the
last scan stopped. Offsets and results live in `cloud.json` next to the state
file; deleting it forces a rescan (a couple of seconds, even with gigabyte logs).

The recent resources are also given to the summarizer, so the "happening now"
paragraph can say things like "training is running on the ring1 cluster."

### Checking with Azure

When `az` is installed and logged in, Ephor sends one
[Azure Resource Graph](https://learn.microsoft.com/azure/governance/resource-graph/)
query (`az graph query`) for every resource the logs named. It takes about a
second, covers every subscription you can read, and runs again every 10
minutes, a minute after new resources show up, or when you press `space c`.
It only reads. The rows then say what Azure says now:

| Shown | Meaning |
| --- | --- |
| `running` (green) | VM or cluster is up |
| `stopped, still billed` (amber) | VM stopped from inside; it still holds its hardware |
| `delete failed?` (amber) | an agent deleted it, but it still exists |
| `deallocated` | VM is off and not billed for compute |
| `gone` | it no longer exists |

The detail column shows the VM size or node pools. For clusters with node
auto provisioning (managed Karpenter), the machines it made are found by
their `karpenter.azure.com_cluster` tag and counted by size, for example
`2× D4as_v5 + 2× NC40ads_H100_v5 spot`. Deallocated machines are not
counted. If the reply was cut off, the pool shows as `auto nodes`.
The detail column also shows the real resource group. The project brief groups rows by what they cost:

1. **Running, costing money:** running, stopped but still billed, or a delete
   that did not stick. These are always listed, however long ago an agent
   touched them.
2. **Stopped:** deallocated VMs and stopped clusters, which are cleanup
   candidates.
3. **Used recently:** everything else that still exists or was not checked.
4. **Gone:** deleted.

Within a group, the most recently used comes first.

Limits:

- Only kinds whose logged name is the real Azure name are checked: VMs, scale
  sets, AKS, AI accounts, registries, storage, key vaults, container apps, web
  apps, and resource groups. Model deployments, Kubernetes jobs, and SSH hosts
  are not, except that an SSH address is matched to the VM whose public IP
  it is.
- A kubectl cluster is matched to AKS by its context or kubeconfig name. If
  those differ, it is just not checked.
- "gone" can also mean the resource is in a subscription you cannot read.

`--live off` (or `EPHOR_LIVE=off`) turns it off; `--live on` fails if
`az` is missing. `ephor cloud` and `summarize` use it too, and the
summarizer is told what Azure said.

### Cost

Each running row shows what it costs an hour, and the **Running, costing
money** header totals it per hour and per day. Prices come from the public
[Azure retail price list](https://learn.microsoft.com/rest/api/cost-management/retail-prices/azure-retail-prices)
(no login), are cached in `prices.json` for a week, and are fetched only for
sizes that are running. They are Linux pay-as-you-go list prices for compute
only: no reservations, savings plans, or enterprise discounts, and no disks,
IPs, or network. Spot machines use the spot list price, which moves. Treat the
figure as "about this much", not a bill. A `≥` or "at least" means a size had
no listed price. Cost Management would be exact but lags about a day.

A running resource that no agent has touched for 12 hours is flagged amber,
with a count above the list: it may be something left on.

### Expanding a row

Press `enter` on an INFRASTRUCTURE row to see more:

- **Where and size:** group, region, Kubernetes version, public address,
  subscription, and price.
- **Log in** (VMs): the exact commands an agent last used. When it reached the
  VM through `az network bastion tunnel` and then `ssh -p <port> ...@127.0.0.1`,
  the two are linked by the local port. If no agent logged in, it suggests
  `az ssh vm` and says so. `y` copies a one-liner (tunnel in the background,
  ssh, close the tunnel; just the ssh if the tunnel port is already open) and
  `s` runs it in a new tmux window.
- **Nodes** (clusters): node pools from Azure with count, size, autoscale
  range, and price, and under each pool its nodes from `kubectl get nodes`:
  ready or not, GPUs, uptime, and the job pods on it. Machines made by node
  auto provisioning sit under that pool. Pods waiting for a node are counted
  with the reason.
- **Workloads** (clusters): the jobs and deployments agents started or touched,
  with what kubectl says now (running, complete, failed and why, ready
  replicas, or gone), plus a count of other jobs in the same namespaces.
- **Shell on a node:** `kubectl debug node/<node> -it --image=...busybox`,
  which gives a root shell with the node's filesystem at `/host`. `y` copies
  it for the first GPU node; `s` opens a window that lists nodes and leaves
  the command typed, waiting for a node name.

kubectl runs only for cluster rows you expand, with the same `--kubeconfig`
or `--context` the agent used (else a context named after the AKS cluster),
again every minute while open, and on `space c`. It only reads. It is off
when `kubectl` is not installed or with `--live off`.

## Not yet

- Starting Claude Code from the panel (`i` already works with it).
