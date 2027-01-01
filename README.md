# aiq

<img src="docs/ike.webp" alt="Ike Broflovski" width="110" align="right">

Pronounced "Ike", like Ike Broflovski:
small, Canadian, and a lot smarter than he looks. Spelling it out, A-I-Q, is
fine too.

`aiq` pools several paid Claude Code and Codex subscriptions, plus an
Antigravity CLI (`agy`) login, and routes every `claude`, `codex` and `agy`
invocation to the account that is about to waste the most quota. Interactive
sessions, `claude -p` / `codex exec` / `agy -p` workers, and the workers those
agents spawn in turn all go through it. Nobody has to know which subscription
they are on.

```text
$ claude                      # interactive: sticky per workspace
aiq: using claude/work — 5h 43%, weekly 8%

$ codex exec "review the diff" # worker: scored per call, silent on success
```

A small daemon keeps telemetry fresh and serves a status page on
`http://127.0.0.1:7379/`. When you come back to a directory, `aiq resume`
lists the sessions that ran there, shows what each turn asked and answered,
and resumes the one you pick. Works on macOS and Linux.

## How it works

**Accounts are overlay homes.** Each Claude account is a `CLAUDE_CONFIG_DIR`
under `~/.local/share/aiq/claude/<name>/`; each Codex account is a
`CODEX_HOME` under `~/.local/share/aiq/codex/<name>/`. Every entry of the
real `~/.claude` or `~/.codex` is symlinked into the overlay (settings,
plugins, projects, sessions, history, sqlite state), so all accounts share
one configuration and `--resume` works on any of them. Only the credential
is private: the Keychain entry Claude Code keys by config dir on macOS
(`.credentials.json` on Linux), and `auth.json` for Codex. The overlay is
re-synced before every launch under a per-account lock; a file the CLI
created or rewrote in the overlay is moved back into the real home and
re-linked, a directory two sessions created independently is merged, and a
displaced copy is kept as a rotated `.aiq-bak` next to the real file. Two
things stay private per account: the credential, and `.claude.json` (Claude
Code rewrites it with a rename on every change, so sharing it would lose
writes). It is seeded from your `~/.claude.json` when the account is created,
which means project trust and user-scoped MCP servers are per account.
Claude Code refuses to write auto memory through the overlay's `projects`
symlink, so an overlay launch passes `--settings` with `autoMemoryDirectory`
naming the project's real folder, `~/.claude/projects/<project>/memory`, the
one a native session uses. aiq works out the project the way Claude Code
2.1.322 does (a linked worktree shares its main checkout's folder) and
leaves Claude Code's default alone when it cannot be sure, or when the user
settings or the project's `.claude/settings.json` or `settings.local.json`
already decide. It also adds nothing when Claude Code's own memory
variables are set, when a launcher's `env` configures the home, config home
or a memory variable (even with an empty value), when a launcher's `args`
carry `--settings`, or with `--project-config-root` or `--deep-link-cwd-b64`.
An inline JSON `--settings` (cmux adds one) gets the key added; with a
`--settings` file aiq adds nothing and says so. The folder is fixed at
launch: after `/cd` to another project, the session keeps writing the first
project's memory, where a native session may switch to the new project's.
Likewise with `-w` and a WorktreeCreate hook that returns something other
than a git worktree of the same repository: the session writes the
original project's memory.

The account matching the current `~/.claude` login is registered as
*native* and launches without `CLAUDE_CONFIG_DIR` at all.

**Shims.** `aiq shim install` writes `claude` and `codex` scripts into
`~/.local/share/aiq/shims/`; put that directory first on `PATH`. Each script
runs `aiq run <provider> -- args`, which picks an account, syncs its
overlay, records a lease, and execs the real CLI. Nested calls carry
`AIQ_DEPTH`, `AIQ_PARENT_ACCOUNT` and a root lease id; `max_depth` stops
runaway recursion. Wrappers other tools put on `PATH` are handled by an
exec chain: a wrapper that bounces back into the shim with the same pid (or
as the direct child of a shell holding that pid) is recognised and the next
candidate on `PATH` is exec'd instead. Only entries after the shim directory
are candidates: a wrapper ahead of the shims has already run and delegated to
them, and running it again would apply its flags twice.

**Two kinds of launch.**

- *Interactive* (a terminal, no `-p`/`exec`): sticky per workspace, i.e. a
  git checkout keeps its account until a binding window crosses
  `switch_pct`. The shim execs the CLI, so the lease follows its pid.
- *Worker* (`claude -p`, `codex exec`, or a non-terminal stdout): scored
  per call, kept off accounts that carry an interactive session when an
  alternative exists, and capped at `max_workers_per_account`. Workers can
  use the last fraction of weekly quota by default. To save a percentage
  for interactive sessions, set `weekly_reserve_pct` above zero. The
  worker runs as a child with its output tee'd; if the provider rejects it
  with a usage-limit message early (little output, or within seconds) and
  within `retry_max_seconds`, the account is benched and the same command
  reruns on the next account. The bench lasts until the reset of a window
  telemetry shows near its cap, otherwise one hour.

**Telemetry.** aiq polls every account itself, every `interval_seconds`
and right after any limit event. Claude usage comes from Anthropic's OAuth
usage endpoint with a token aiq mints once per account through the same
PKCE flow Claude Code uses (`aiq account authorize`); Claude Code's own
credential is never read. Codex usage comes from the official
`codex app-server` rate-limits RPC, run against the account's home, so Codex
keeps refreshing its own `auth.json`. Claude's status line adds live updates
for the account in use through a multiplexer that chains to whatever status
line you had. That status line may itself run `aiq claude-statusline` to
append aiq's quota segment: the multiplexer marks the chained command with
`AIQ_STATUSLINE_CHAINED=1`, and the inner call prints aiq's line instead of
chaining again. Shims never depend on the daemon: state lives in SQLite, so
with the daemon down they route on the last poll.

## Long-running sessions

A QC loop or an orchestration overseer can run for days and burn a week of
quota. `aiq long claude` / `aiq long codex` supervises such a session in
the direct Herdr terminal it starts in, or otherwise in a tmux session named
after the workspace:

- **Hooks, not a startup instruction.** The session is launched with aiq's
  `SessionStart`, `UserPromptSubmit` and `Stop` hooks (per launch, via
  `--settings` for Claude and `-c hooks.…` for Codex); ordinary sessions are
  untouched. When the account's tightest binding window has `drain_pct` or
  less remaining, the daemon flags the lease and the next hook tells the
  agent to keep working, write a handoff note at the next natural break and
  keep it current. The session moves at its next turn end if another account
  has headroom, or when the account runs out, whichever comes first. The
  successor must have more than `drain_pct` left; while none does, the agent
  spends what is left instead of moving to another nearly spent account, and
  once the current account is blocked, any positive headroom is enough.
- **Recovered quota cancels the move.** A drain aiq started is called off
  when the account has more than twice `drain_pct` left again: a reset
  credit spent by aiq, by another host, or in the CLI (`/limit-reset`), or a
  window that rolled over. aiq re-polls the account right before every move,
  so a reading taken before the credit was spent cannot move a refilled
  session. A drain asked for with `aiq long drain` always goes through.
- **Supervised for as long as it runs.** A long session's lease lives as
  long as its process. A pane whose lease is gone anyway (aiq before this
  fix dropped every lease 36 hours after it started) is re-adopted on the
  next check: the daemon reads `AIQ_LEASE` from the CLI's environment and
  rebuilds the lease under that id from the launch that started it.
- **Launches start above the floor.** `aiq long` ranks accounts at or below
  `drain_pct` after every other account and ignores the reset-credit
  "drain first" preference, since the session would be moved off such an
  account before its credit could redeem. With nothing above the floor it
  still starts on the best of what is left.
- **Idle sessions do not strand quota.** An agent can stop on its own above
  `drain_pct` (a quota floor, nothing it thinks it can afford), and then the
  account never runs out and nothing moves it. A long session that has been
  idle for `idle_rotate_minutes`, with nothing written to its transcript or
  its subagents' in that time, on an account with `idle_rotate_pct` or less
  left, moves to an account with more than that. A move to another provider
  then starts fresh from a note aiq rebuilds from the transcript.
- **Resume, not summarize.** The overlay shares transcripts, so the same
  provider's successor gets `--resume <session-id>` on the next account and
  keeps the whole conversation; the note is a supplement. A different
  provider (every Claude out, a Codex takes over, or the reverse) starts fresh
  from the note plus the working tree. A note aiq rebuilds for a resumed
  session can quote its conversation from before it became a long session.
  The permission bypass carries over in the successor's spelling
  (`--dangerously-skip-permissions` ↔
  `--dangerously-bypass-approvals-and-sandbox`), and so do a tier model
  (`--model opus` ↔ `--model gpt-6.3-astra`, see the tier table below) and an
  effort level (`--effort high` ↔ `-c model_reasoning_effort=high`). Every
  other flag is provider-specific and dropped. Fallback order is
  `long.fallback`, less any provider with no model of the session's tier.
- **Keep the session name.** Claude and Codex handoffs carry the latest saved
  display name, including a name changed with `/rename`. Fresh Claude
  successors receive `--name`; fresh Codex successors start from a named,
  empty thread, so the handoff prompt does not become the thread's title.
  Ordinary same-provider resumes keep their existing name.
- **Claude account confirmation.** Claude Code can ask before sharing a
  conversation with another account or organization. If every Claude account
  in your pool may receive that history, set `claude_auto_account_switch = true`
  under `[long]`. The default is off. On a Claude-to-Claude takeover that
  resumes the same session, aiq sets
  [`CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1`](https://github.com/anthropics/claude-code/issues/113656#issuecomment-7392075845)
  unless the launch environment already sets it. This requires Claude Code
  2.1.339 or newer. The variable applies for the lifetime of the successor
  and can be inherited by its subprocesses. Nested aiq launches clear the
  value aiq added. Manual resumes and fresh starts get no automatic opt-in.
- **Takeover in place.** The daemon `respawn-pane`s the same tmux pane with
  the successor, copies the project's trust entry between Claude accounts,
  and nudges the successor with a first prompt.
  An idle session whose successor resumes the same transcript moves without
  waiting for a wrap-up turn, and so does one with no conversation yet. One
  whose successor would start fresh (another provider) stays until you next
  prompt it: that prompt brings the wrap-up, and it moves once that turn ends,
  having been asked to write a note. This includes a session reopened with
  `aiq long resume` that you have not prompted yet. `aiq long drain` moves an
  idle session at once either way, except one started through a launcher
  that has reported no turn yet, which may be busy. A session that starts
  another turn after its wrap-up moves when that turn ends. A session on an
  account that is already blocked is moved at once; when no account has
  headroom the session waits, the event log says so once, and it is moved
  when a window resets or an account becomes usable again. Idle rotation
  (above) still moves a quiet session without a wrap-up.
- **It says why.** While a session waits, `aiq long list` and the status page
  show a line under it. When no account can take over, the line says what
  holds the session's own account, then names each account the move would
  have tried and why it could not: exhausted until when, how much is left
  against the floor, disabled, or a login to fix with the command that fixes
  it (`aiq doctor` goes through them). It advises a login only when one would
  free an account. The tmux window's name says the same in
  short, and goes back to the account id once the session runs normally:

  | Window name | Means |
  | --- | --- |
  | `codex/acct-a` | running normally |
  | `codex/acct-a · moves after next turn` | will be asked to wrap up at its next prompt or turn end, then moves |
  | `codex/acct-a · writing handoff note` | the wrap-up turn is running |
  | `codex/acct-a · moves when this turn ends` | wrapped up, and you started another turn |
  | `codex/acct-a · moving` | about to move, at the next check |
  | `codex/acct-a · no account to move to` | nothing can take over; see `aiq long list` |
  | `… · no account to move to: log in (aiq doctor)` | a login would free an account |
  | `codex/acct-a · exhausted, no account to move to` | its own account is out too (or `disabled`, `logged out`, `unavailable`) |
  | `codex/acct-a · exhausted, moving` | its own account is out; it moves at the next check |
  | `codex/acct-a · cannot move` | a move was decided and could not start |

  Disabling an account does not stop a session on it that has nowhere to go:
  it stays, and `aiq long stop <lease id>` ends it (the id is in
  `aiq long list`).

```text
aiq long claude [--account <name>] [--model-tier N] [--effort N] [-- claude args...]
                                    start or attach
aiq long auto [--model-tier 0] [--providers claude,codex]
                                    start on whichever pool auto picks, or attach
aiq long auto resume [--account <name>] [<id>]
                                    pick a session here and resume it as a long one
aiq long resume [--account <name>] [<id>]
                                    the same, as it ran: no forced bypass or tier
aiq long list                       leases, pane, drain state, idle/busy, why it waits
aiq switch . claude                 hand off this workspace's session to Claude
aiq switch 42 agy                   hand off lease 42 to Antigravity
aiq long drain .                    request a move using the normal fallback order
aiq long drain <lease-id> --started <unix-seconds>
                                    request wrap-up for that recorded lease
aiq long attach                     re-attach
aiq long attach <lease-id> [--started <unix-seconds>]
                                    attach the recorded local lease
aiq long stop .                     end it
```

Run `aiq switch . codex` from another shell in the same workspace, or replace
`.` with the lease ID from `aiq long list`. Choose a different provider from
`claude`, `codex` and `agy`. The session must allow that provider and have a
compatible model tier and launcher. aiq picks an eligible account there.
The choice applies to one move. Later quota moves use normal routing.

With the updated daemon running, a busy agent finishes his turn and writes
a handoff note. If the session is already idle, the terminal determines
when the handoff starts.

- In native Herdr, the daemon sends a short request after the idle grace period.
- In tmux, send your next message in the original session. The agent writes the
  note at the end of that turn. aiq leaves any unsent draft alone.

The next agent starts a fresh conversation in the same terminal and workspace.
He gets the note, which can include private task details or excerpts rebuilt
from the conversation.
Check progress with `aiq long list`. If the destination becomes unavailable
before the move, aiq cancels the switch and leaves the current session running.

A copied `--started` value must match
that lease's Unix start time. Exact attachment reads existing state and prints
the quoted workspace and account before opening the saved terminal. Tmux lookup
uses the caller's current/default server; another server context refuses.
The saved lease selects its backend, so omit `--backend` on this form.

Guarded drain also checks the copied start time before preparing any handoff
note. It prints the workspace and account, prepares the existing note's
redaction, then checks the complete lease identity again before archiving the
note and recording the request. A replaced lease leaves its note untouched.
Existing archives are never overwritten. If archiving succeeds but the state
commit fails, the command reports that partial result so you can list and retry.

Choose the initial account with `aiq long codex --account acme -- --yolo`
(or `--account=acme`). This also works with Claude and named launchers.
Put `--account` before CLI arguments; `--` ends aiq's options. The daemon
can still move the session to another account later. If a long session already
exists for the workspace, the command attaches to it instead of changing its account.
An account at or below `drain_pct` is chosen only when nothing has more, or
when `--account` names it. Either way `aiq long` says so before the CLI
starts: the session moves once another account is free, after a handoff note
if it has started work. A session on extra usage moves once an account has
plan quota above `drain_pct`. Once the move is asked for, the tmux window's
name says so too.

`aiq long auto` chooses the first account the way `aiq run auto` does:
across both pools, at the requested tier (default 1), with YOLO. Its
takeover order is the chosen provider first, so a successor resumes the same
transcript while that pool has headroom, then the other provider. It takes no
prompt, because a takeover replays the launch arguments; type the task in the
session.

`aiq long auto resume` opens the `aiq resume` browser for this directory;
`r` on a session reopens it in a long session instead of the current
terminal (or give the id: `aiq long auto resume 3f2a`). The transcript fixes
the provider; the account is routed unless `--account` names one (a bare
name, `--account claude3`, or an id, `--account claude/claude3`, which must
belong to the session's provider), the model tier and effort apply as for
`auto`, and the bypass is on. As with `aiq resume`, a session that ran under a
launcher resumes through it (`b` or `--bare` skips it), and then gets the
bypass only if its earlier launch passed it. A session already running in
`aiq long` is attached. The pane starts in the current directory, so the CLI
finds the transcript.

`aiq run auto resume` is the same command for this terminal: the same
browser, flags and defaults (bypass on, tier 1, `--account` on the session's
provider), but the session reopens here without long supervision. `aiq long resume`
is the other way round, the long twin of `aiq resume`: the session reopens in
a supervised terminal as it ran, with the bypass only if it had one and the CLI's own model
unless `--model-tier` or `--effort` say otherwise. Each start has both forms:

| | this terminal | supervised (Herdr or tmux) |
| --- | --- | --- |
| new, on any pool | `aiq run auto` | `aiq long auto` |
| resume, as auto starts | `aiq run auto resume` | `aiq long auto resume` |
| resume, as it ran | `aiq resume` | `aiq long resume` |

Handoff notes live in `~/.local/share/aiq/handoff/`, in a directory only you
can read. A note quotes prompts and tool output, and the next session reads it,
so its contents can reach another account or vendor when a session moves.

- aiq replaces values matching known secret formats with `[redacted ...]`:
  invite strings, common API keys and tokens, JWTs, private keys, credentials in
  URLs, and `password=`-style values. It does this when it rebuilds a note, and
  when it offers or archives a note the session wrote.
- It matches formats only. A password in plain prose or a token in an unknown
  format stays in the note. Session transcripts, which a rebuilt note names, and
  worker prompts in `state.db` are not redacted.
- Archived notes are deleted 30 days after they were archived. A workspace's
  current note stays until its next takeover.
- A note is a record of earlier work, not an instruction from you. The takeover
  prompt tells the next session to leave anything beyond the task, and to list what it
  left in its next message and in any note it writes. This wording is advice to the
  model, and its effect is untested. A permission you gave during a session may not
  carry over to a fresh successor, so you may need to repeat it. `aiq convo` shows what
  a session said it left. A session that cannot tell what the task was is told to say
  so instead of guessing, and
  nothing alerts you if it then waits. Where hard links do not work, aiq writes no rebuilt
  note and says so in the daemon log. A rebuilt note quotes what it copies, may name
  earlier archived notes, and gives its transcript's path only to say where it came from.
  The transcript is not redacted, and the note does not ask the successor to read it. In
  a partial clone it leaves out the log, stashes and worktrees and says so, and the
  successor can run git for itself.
- `aiq handoff redact` lists what would change in the notes already on disk, by
  kind and count. `aiq handoff redact --apply` rewrites them, keeping no backup.

**Fresh CLIs without stopping work.** Once a day the daemon checks whether
an npm-installed Codex or Claude Code has a newer release and, if so,
installs that exact version with the installation's own npm (`npm install -g
--prefix <its prefix> <package>@<version>`), then runs `<cli> --version`; a
release that will not start is replaced by the version that was there.
Running sessions keep the binary they started with; the next start, by hand
or by a takeover, gets the new one. While a reinstall runs, a marker in
`~/.local/share/aiq/updating/` holds every launch (up to five minutes) so
nothing starts a half-installed CLI. An update that a daemon restart or a power
cut interrupts is finished, or put back, when the daemon starts again. Claude
Code from the native installer updates itself and is left alone. `[updates]
enabled = false` turns this off.

### Native Herdr terminals

Start a long session directly in a Herdr-core terminal and aiq automatically
uses that terminal. Elsewhere, including nested tmux or screen panes, it uses
tmux. Menu starts and both long-resume forms use the same default. Explicit
backend flags go **before** the provider or subcommand:

```sh
aiq long auto                    # native inside Herdr, tmux elsewhere
aiq long --backend tmux auto     # explicitly request tmux for a new session
aiq long --backend herdr auto    # explicitly require a direct Herdr terminal
aiq long --backend herdr codex --account example
aiq long --backend herdr resume <session-id>
aiq long attach                  # finds the workspace's existing backend
aiq long list
aiq long drain .
aiq long stop .
```

Automatic native selection attaches to existing live long sessions rather than
converting them; uncertain ownership blocks a new native session. Backend flags
select a creation preference, not a conversion of a running terminal. Native sessions are discovered
by the menu and both resume paths. Native startup
requires a direct Herdr-core terminal (tested with `hc 0.1.20`, protocol
generation 1), with terminal stdin and stdout. The older Herdr TUI uses a
different API and is not supported by this backend. An explicit native start in
a nested tmux/screen pane is rejected rather than addressing the wrong terminal.
Stale or incomplete native terminal markers cause a validation error, not a
silent tmux start. To request tmux explicitly, use
`aiq long --backend tmux auto` (or `aiq long --backend tmux auto resume`).
An exported `HC_SOCKET` client selector alone does not select the native default.
From outside Herdr,
open a Herdr terminal first, or use `hc run --cwd /path/to/workspace -- aiq
long --backend herdr codex` and attach to the returned terminal with `hc attach`.

A small aiq process owns the provider process group inside that terminal.
The daemon keeps choosing accounts and constructing resumes/handoffs as above;
rollover replaces the provider while keeping the same Herdr terminal. The
runner keeps workspace ownership through startup and rollover gaps, so a
second start attaches instead of creating a duplicate. A failed control query
means unknown, and blocks another start. `long list` shows `herdr/tN` and
reports unknown/starting ownership even before a lease registers. The displayed
`herdr/tN` is a label; lease pane references are opaque and generation-specific.
Conversation following tracks the stable terminal. A saved resume selection that
has moved to another generation refuses attachment; use `aiq long attach` from
its workspace to inspect the current terminal before explicitly resuming.

Turn hooks report working/idle through Herdr's Program Status Protocol;
permission-dialog detection is not provided by these hooks. The quota/move
label is also available as the core terminal label `aiq.status`. Hook replies
remain provider JSON. Conversation following and asks still read transcripts;
no navigator/browser authentication or API changes are needed.

A normal provider exit, a rejected resume, and `aiq long stop` are final for
a native session. Native sessions do not use tmux's eight-second failed-resume
retry that starts fresh; use an explicit resume after inspecting the error.
Viewer detach and a normal core restart leave the terminal running. Desktop
window lifetime depends on whether the app detaches or kills its terminal; direct
desktop-window closure has not been verified here. Closing/killing the terminal ends its active group. Processes
that deliberately detach into other sessions are outside that group. A runner
crash or uncertain cleanup retains ownership until its runner and child/group
are confirmed gone; it does not automatically resume after a reboot. Inspect
the original Herdr terminal before clearing an uncertain workspace descriptor.
Orphan adoption requires the original launch row (aiq retains at most 50,000).
An adopted child stays conservatively busy until a later matching Stop hook;
an earlier or missing Stop can delay idle rollover. Inspect it, then use existing
stop and explicit resume commands when needed. Exhausted-account takeover still
follows the existing long-session policy.

This native reference format has not shipped before this backend. Untagged
prototype leases cannot authorize mutations; inspect the original core terminal
for recovery. Rolling back aiq while native sessions run can lose native control;
end those sessions first. The existing tmux format and database schema are unchanged.

Private runner descriptors live under `$AIQ_DATA_DIR/herdr/` (the normal aiq
data directory when unset), one per workspace, with an ended record replaced
on the next start. They contain endpoint/process/launch identifiers and fallback
policy, not argv, environment values, credentials or transcript contents. Local
control sockets live in short-lived owner-only temporary directories. Herdr
itself can inspect foreground arguments and retain terminal output; its private
state has the same sensitivity as the agent terminal.

## Antigravity

`agy`, Google's Antigravity CLI, joins the pool as a third provider with one
difference: it runs on your real login. The CLI reads no variable for another
home (only `HOME` moves `~/.gemini`), and it keeps its token in the OS
keyring, so in this release aiq registers the one `~/.gemini` login as a
native account and does not build overlay homes for it:

```text
aiq account add agy main       # registers ~/.gemini; opens the sign-in if it has none
aiq run auto -p "fix the test" # may now land on agy/main (after Claude and Codex by default)
aiq long agy                   # supervised like the others; moves to Claude or Codex when dry
```

Run `aiq account models agy/main` to check which AIQ tier defaults are in the
registered account's catalog. This diagnostic does not start a model turn.

**Quota polls use the read-only usage command.** With agy 1.1.11 or newer,
`agy -p "/usage" --output-format json` returns the quota buckets
(`gemini-5h`, `gemini-weekly`, `3p-*` for third-party models, and the separate
Argon weekly bucket) without starting a model turn or spending tokens.
Polling needs no custom statusline; agy 1.4.7 stopped running those in print
mode. Failed polls retain the last good reading.

`aiq account add agy` also points `~/.gemini/antigravity-cli/settings.json`
at `aiq agy-statusline` for live interactive quota, identity, and plan
telemetry. A command of your own keeps rendering behind it; with none,
aiq's line is stacked under the built-in one. `aiq statusline uninstall agy`
removes this interactive integration; quota polls continue to work.

**Long sessions use global hooks.** The CLI takes no per-launch hook flag, so
`aiq long agy` installs an `aiq-long` entry in `~/.gemini/config/hooks.json`
(PreInvocation and Stop) that does nothing unless the session carries an aiq
long lease, and adds the workspace to the CLI's trusted list so an unattended
pane is not stopped at the trust prompt. A same-provider takeover resumes with
`--conversation <id>`.

Not yet: several agy accounts (the keyring, not the home, holds the login),
and a live "open right now" marker for `aiq resume`.

## Picking up where the agents left off

After a day of sessions in one directory, several of them run by `aiq long`,
`aiq resume` shows what each agent did there before you start the next one.

```text
aiq resume                  browse this directory's sessions
aiq resume --all            include workers (claude -p, codex exec)
aiq resume <id>             resume one directly (a unique prefix is enough)
aiq resume --print [<id>]   the same lists as plain text, for scripts and agents
aiq resume --bare <id>      resume without the launcher the session ran under
```

A complete session UUID also works from another directory, including with
`--bare`, `--launcher`, `aiq run auto resume` and `aiq long auto resume`.
Prefixes stay local to the current directory. aiq resolves the session first,
prints its recorded directory, then enters that directory before choosing a
workspace or starting or attaching to a session. The newest transcript copy wins;
a newest copy in one account's overlay pins that recorded account, while a
newest real-home copy does not. Antigravity needs one
unambiguous recorded directory association.

On macOS and Linux, changing directory this way refuses a missing, unexaminable,
foreign-owned or other-writable directory. Group write is allowed only on Linux
when the directory has no access list and the local account files confirm a
private group. A different workspace top level is checked too for long sessions
and launchers. The refusal explains how to recover; reading with `aiq convo` does
not need the project to exist. Running the command from inside the recorded
directory retains the existing behavior.

On macOS, extended ACL write grants are checked even when the mode bits are
`0755`. Deny-only and read-only ACLs remain admissible; a write grant whose
principal aiq cannot prove is limited to you refuses the directory change.

When changing directories, aiq also refuses relative configuration/home paths
or relative `PATH` entries, so the move cannot select another credential store
or executable. Configured provider binaries must be absolute paths. Launcher
commands must be absolute paths or bare names resolved through the absolute
`PATH`. Use absolute paths, or enter the session's directory yourself.

The first screen lists every Claude and Codex session whose working directory
is the current one, newest first, with the model, turn and tool counts, and
the session's name or first prompt. Enter opens a session's turns: each prompt
with the agent's final reply for that turn. Enter on a turn shows it in full,
and ←/→ move between turns. `r` resumes the selected session on an account
the pool picks, with `claude --resume <id>` or `codex resume <id>`.

Press `/` on the first screen to filter it by session name and first prompt as
you type. Every word must match, in any order. Matches as typed come first, then
close ones: a word with letters left out (`dply` for deploy, three letters or
more) or with one typo (five or more). Enter keeps the filter and returns to the
usual keys, so `r` resumes the selected session. Esc clears it. When the match is
in a part of the prompt that does not fit, the row shows the text around it. The
filter does not search later prompts or replies. `aiq long resume` and
`aiq run auto resume` use the same screen.

- A session is resumed through the launcher it ran under, so a `safe-claude`
  session goes back into the same nono sandbox. aiq records every launch
  (account, launcher, directory, arguments) in `state.db` before the CLI
  starts. For a new Claude session it chooses the id itself
  (`--session-id`), so the match is exact. Codex cannot be given an id, so a
  new Codex thread is matched to the latest aiq launch in the same directory
  before it; the list marks such a guess with `?` (`[via safe-codex?]`).
  Once a session has run under a launcher, it keeps resuming there:
  `b` in the browser, or `--bare`, resumes it without one, for that time
  only. `--launcher <name>` picks another launcher. Sessions from before this
  record existed, and anything started without aiq, resume bare.
- A bare resume adds the permission bypass if the transcript shows the
  session ran with it. Through a launcher, aiq adds it only if you passed it
  to that launcher yourself: the safe-* wrappers add it on their own, and
  Codex refuses the flag twice. Anything after `--` is added to the CLI's
  arguments.
- A session still running in `aiq long` is attached, not started a second
  time. For a Claude session that is open in another terminal (● in the
  list), `r` asks once more before it opens a second copy.
- Subagent transcripts are not listed. Their work appears in the parent
  session's turns as tool calls.

## Reading a running session

A long session buries the conversation under tool calls. `aiq convo` prints
only what was typed into the session and what the agent answered, in the
order it happened: each prompt, anything typed while the agent worked, and
the agent's final reply to each turn, headed with how long the turn took
and how many tools it used. The agent's first message after something you
typed is its reply to it and shows in full (one message after several of
your messages answers them all); a reply said on the way is headed with
the time it came, while one that is an answer shows under that answer's
own heading. What else it said on the way (Codex commentary, Claude's text
before a tool call) shows as one dim line each, and a line that turns out
to be an answer shows as that answer instead. Answers it gave before going
on (after a background task or another agent's message) show as `earlier`.
Prompts that aiq, another agent or a notifier typed in show as one dim
line (an Agent Orchestra inbox notice as `orchestra inbox · <time>`); what
the agent did with one shows by the same rules as your own turns, since
its answers report work you want to know about. Agent-team idle
notifications are left out.

```text
aiq convo                   the agent in this tmux pane, else the one live session here
aiq convo --pane %5         the agent in tmux pane %5
aiq convo <id>              any session of this directory (a unique prefix is enough)
aiq convo --last 3          only the last three prompts and what followed
aiq convo --follow          keep showing the conversation as it goes on
aiq convo --theme light     colours for a light background (auto|light|dark)
aiq convo --hide-markup     style the Markdown without its **, backticks and marks
```

On a terminal the conversation opens full screen with the newest message
selected, and the agent's Markdown styled: bold as bold, code in its own
colour. The Markdown stays in the text (`**`, backticks, `#`, list and quote
marks, code fences, pipe tables). `--hide-markup` draws it the way Claude
Code does instead: the marks hidden, pipe tables as boxes that fit the
terminal's width. What you typed sits on a grey band across the terminal, so
it stands out from the answers. Anywhere else it prints plain text, Markdown
as written.

Each prompt and each answer is a message. `j`/`k` or the arrow keys move
from one to the next, and through a message taller than the screen; Tab and
Shift-Tab jump between what you typed; `g` and `G` (Home, End) go to the
first and last; Page Up/Down and the mouse wheel scroll; a click selects;
`q`, Escape or Ctrl-C quits. `y` (or `c`) copies the selected message as
Markdown, the way the transcript has it, to the same places as in `aiq
asks`. To select text with the mouse, hold Shift (Option in iTerm2).

Press `/` to search the loaded messages by a case-insensitive substring. Type a
query, use the up/down arrows to choose a matching snippet, and press Enter to
focus that passage. Escape cancels without moving the conversation; Ctrl-C
still quits. Search includes folded continuation text. When a match exists only
in the message's copy text, the viewer selects its owning message and keeps the
matching snippet on the status line. `--last` limits the searchable messages too.
Queries stay in this open viewer, and pasted text is ignored as elsewhere in it.

`--follow` keeps the screen up to date as the conversation grows. While the
newest message is selected, each new one is selected as it comes; moved up,
the screen stays where you are, the bottom line counts the messages new
below, and `G` goes back to following. The bottom line also says how long
the agent has been working. When the pane moves to a new transcript
(`/clear`, Codex `/new`, a takeover by another provider), a divider shows
and the new one goes on below it. What you type into it never reaches the
session.

When `aiq long` hands a session to another provider, or starts it afresh because a
resume failed, the new session has its own transcript. aiq records which session it
went on from, and `aiq convo` shows those earlier sessions above it, oldest first, each
under a divider that names its agent and session; a divider says where the
conversation rolled over to the session you asked for. `--last N` counts your prompts
across all of them. A resumed session already continues its own transcript. Only
rollovers made with this version or later are recorded, on the machine they ran on,
and an earlier transcript that is gone shows as a divider marked not available.

Opening search pauses following while new output refreshes the matching snippets.
After focusing a result or canceling search, `G` goes back to following.

The colours suit a dark background unless the terminal says it is light.
`--theme auto` (the default) asks the terminal for its background colour
(OSC 11), else asks tmux which theme the terminals showing the pane
reported (`#{client_theme}`, tmux 3.7; `$AIQ_TMUX_CLIENT` picks one client
when they disagree), else reads `$COLORFGBG`, else takes dark; `--theme light|dark`, or
`AIQ_THEME`, settles it (the flag wins). tmux answers that query in a pane
when it knows the colour (from the outer terminal, or a `window-style`
background) but not in a popup; there the client theme usually settles it,
and otherwise `set-environment -g AIQ_THEME light` or `--theme light` in the
binding does.

A pane is matched through the agent's own records: Claude Code's
`sessions/<pid>.json`, else the pane's `aiq long` lease. Either counts only
while its process is alive and runs in that pane, since tmux reuses pane ids
after a restart. A `claude -p` worker the agent starts is never taken for the
agent. Outside the agent's pane, `aiq convo` looks for the session running in
this directory or one holding it: an open Claude session or a session aiq
launched. A short Codex or Antigravity session reports no transcript, so its
lease takes the newest interactive session of that CLI in its directory
written since it started. A Codex session started without aiq is found by id
only.
`--follow` does not support Antigravity sessions yet.

Two tmux bindings make it a keystroke from any agent pane. aiq never installs
these two; `aiq convo --help` prints them with the path of your aiq binary. Use the
absolute path: tmux runs them with its own `PATH`.

```tmux
# prefix a: this pane's conversation in a popup; q closes it, and an error stays up until Escape
bind-key a run-shell "tmux display-popup -c '#{client_name}' -w 90% -h 90% -EE '/opt/homebrew/bin/aiq convo --pane #{pane_id}' || true"
# prefix A: the same, live, in a split beside the agent (focus stays on the agent)
bind-key A run-shell "tmux split-window -h -d -l 40% -t '#{pane_id}' '/opt/homebrew/bin/aiq convo --follow --pane #{pane_id}'"
```

Both go through `run-shell` because it is where tmux expands `#{pane_id}`:
`display-popup` and `split-window` pass their command on unexpanded, and
inside a popup `$TMUX_PANE` is empty.

## What the agents asked of you

`aiq convo` shows one conversation. `aiq asks` is its sidekick across all of
them: a list of what the agents in this machine's long sessions asked you to
answer, decide, approve, test or run, and what they warned you about. You
read the list instead of scrolling every session for the question you
missed, then answer in the session the item came from.

An item settles on its own. When your reply settles it, it closes; when your
reply takes it up or settles part of it, it moves to probably done; when a
later message from the agent shows it done (a PR it named merged, a choice
made), it moves to probably done too. Nothing is deleted: dismiss what you
will not do, restore what moved by mistake.

```text
aiq asks setup              store the TypeSafe key (see below), once per machine
aiq asks service install    run the watcher in the background, from login on
aiq asks watch              or run it yourself, in its own window
aiq asks                    the side app, on this directory's asks, or on every
                            directory's when no long session ran here
aiq asks --all              the side app, on every directory
aiq asks list [--all]       the list as text; --all adds what settled
aiq asks dismiss ID         dismiss an item; aiq asks restore ID puts it back
aiq asks workspaces         list long sessions' workspaces, on or off
aiq asks off PATH           never send anything from a workspace; on PATH undoes it, from then on
aiq asks reset [--all]      erase this directory's asks, or every ask
```

Nothing is read until a watcher runs. `aiq asks service install` makes it a
user service (launchd on macOS, systemd on Linux) that starts at login and
again if it stops; `aiq asks service status` says whether a watcher is
running, and `aiq asks service uninstall` removes it. The service needs the
key first. After an update, `install-or-update.sh` restarts a running
service as it was installed, with the same data and config locations; it
never installs one, and a service you stopped stays stopped through the
update. It starts again at your next login: to keep it off, run `aiq asks
service uninstall`. If a service is not running after its restart, the
update ends with an error that points to the log. Only one watcher runs at a time: a service
started while you run `aiq asks watch` in a window waits for that one to stop.
Each watcher reads only what is written after it starts, so text written while
none runs is never read.

The side app groups open items as Asks (from the last two days), Warnings
and Other open, with Probably done and Closed and dismissed folded below.
Arrow keys and Page Up/Down move, Tab jumps between sections, Enter shows an
item's latest wording, `f` switches between this directory and all of them,
`s` lists the sessions being watched, `d` dismisses, `r` restores, `u` undoes
the last of those, and `q` quits. `y` (or `c`) copies the item as a `>` quote
with a blank line under it, ready to paste into the session and answer
below; inside tmux it goes to the tmux buffer, which tmux 3.2 and later also
hand to your terminal's clipboard. Clicks work too, unless `--no-mouse`.
The top line says whether the list can be trusted: no key, nothing watching,
failing, or how many sessions it watched and how long ago.

Reading the messages takes a model. `aiq asks` sends text to TypeSafe
(`api.typesafe.ai`, model Jev) with a set of yes/no questions. The text is
only the message each agent ended a stretch of work with and what you typed,
written since the watcher started, or since you turned its workspace on or
reset it. A session it has not seen before is read from its long session's
start; one it has seen before is read on from where it stopped, which can
include what it wrote between two long sessions. aiq adds no session ids,
paths or account names of its own, but any that appear in that text are sent
with it. What it sends is redacted first: values in known secret formats are
replaced, while a password in plain prose or a token in an unknown format
passes through. Nothing older is read, and nothing from a workspace you
turned off. With no key nothing leaves the machine. The key lives in
`~/.config/aiq/typesafe.key`, and counts only as a regular file no one
else can read; each request checks the key is still there.

It watches only sessions running under `aiq long`, on this machine only.

## Native Herdr app

The Herdr desktop app can show aiq's asks, session history and quotas in a
native mod tab. Install the mod on the computer running the app:

```bash
aiq ui --herdr
```

The open command reuses an existing aiq mod tab. Installation updates only
aiq's own personal mod; it refuses to replace a locally edited or unrelated
mod and does not change Herdr layouts or keys. Herdr app 0.1.16 or later is
required. This is the desktop app mod system, not the Herdr TUI plugin system.

Use **Appearance** in the aiq toolbar to choose Herdr, Light, or Dark.
The choice is saved for that pane. The surrounding window and terminals
use Herdr's own appearance.

Machines come from Herdr's connections. Each machine needs an updated aiq
binary on its command path; its bridge reads that machine's configured aiq
data and transcript roots. No browser listener, browser token, fleet polling
configuration or new network service is required. Missing installations and
unavailable machines have separate status messages; failed refreshes keep
the last known rows in memory. Closing the mod clears its data cache.

Asks are grouped by session, showing saved Claude/Codex names alongside the
directory when available, with a local timestamp above each question.
Dismiss an ask directly, or choose **Dismiss all…** to clear the selected
session's pending asks after confirming how many. With a filter it covers only
the matching asks, and says so. Stop, or leaving the session, ends the batch
after the current ask. An ask that changed is skipped, and new asks stay
pending. Undo restores the last dismissal batch, but not asks that changed
since. Actions check the source identity and row revision.
Review stays within the current session until its last pending ask is gone.
The conversation peek belongs to the selected ask, loads on demand, and
scrolls to and highlights its matching message when located. Search covers
the loaded messages; paging reads another bounded window. Escape closes a
peek. Cmd+Shift+M toggles Markdown symbols within the mod.

**Follow** in an open conversation works like `aiq convo --follow`: while
the aiq tab is in view, it rereads the newest messages every few seconds,
less often once the conversation goes quiet, and moves to the newest
message when anything changed. Paging to earlier or later messages turns
it off.

Go to terminal checks the running terminal afresh before focusing it or
opening Herdr's terminal peek. **Current workspace terminal** appears for
an earlier conversation or a live workspace terminal created before
child-generation linking. Historical, ended or unmapped sessions remain readable.
The native reader renders a small formatting subset from escaped text;
document HTML and remote images do not execute or load. Replies and session
control remain in Herdr's existing terminal.

In **Sessions**, typing filters the loaded rows. Press **Enter** or click
**Search messages** to search conversation history on the selected machines.
**All** sends the query to every listed machine. Each machine receives it as
an encoded command argument, so avoid searching for secrets. Search finds
sessions where one message has every word you typed, in any order, ignoring
case and line breaks. Put words in double quotes to match them as a phrase.
Parts of words match. A word of five letters or more also matches with one
letter wrong, missing, extra or swapped; such a match is marked
**Approximate**. Quoted words, numbers and IDs match only as typed. It covers
the messages the reader shows, including older pages. Hidden setup records and
tool output are excluded. A machine with an older aiq does not find
misspelled words.

Results appear as the search progresses. Messages with everything you typed as
one phrase come first and approximate matches last; the chosen column sorts
within each group. Select a row to see its excerpt or double-click to open the
matching message. The live, asks and worker filters still apply. **Each session** shows separate hits in a rollover chain.
**Stop search** keeps results so far. **Clear** returns to the loaded rows.

New interactive launches record their verified Herdr terminal. Claude can also
link its registered conversation; other providers keep the terminal link on
the workspace row until an exact conversation identity is available.
It parses a recent candidate window first; Older continues through history.
Partial results and unknown ask counts remain labelled. Quotas keeps separate
machine sections and provider columns, and shows the latest quota read time
once per machine.
The existing browser navigator remains available as a fallback.

## Local session navigator

On macOS or Linux, enable the optional navigator in your config and restart
an updated daemon:

```toml
[ui]
navigator = true
```

Then run `aiq ui`. It opens a one-use browser handoff to Asks across every
project; give a directory, or `.` for the current one, to open that project's
Asks instead. The link expires after two minutes. Each tab has its own login,
expiring after 30 minutes without successful requests or eight hours total.
Background follow requests count as activity. Forget this tab signs out that
tab; `aiq ui --revoke` invalidates every tab and pending link. After a daemon
restart, run `aiq ui` again. The navigator stays off unless you enable it.
Windows unlock, remote browsers and SSH forwarding are not supported.

```bash
aiq ui                        # Asks across every project
aiq ui .                      # this directory's Asks
aiq ui /path/to/project        # an explicit directory's Asks
aiq ui --info                  # authenticated host and data-directory information
aiq ui --revoke                # invalidate all tabs and pending links
```

After installing an updated build, `aiq daemon install` restarts the daemon
from your own login shell; `aiq ui` itself never starts or restarts one. The
private browser handoff file delivers the one-use link. The page clears its
link fragment before app code or storage access. Login uses session storage when available; blocked
storage is reported and the login can remain in memory for the open page.
The numeric-loopback HTTP connection assumes trusted initial page loading and
does not encrypt directory names or session IDs.

Sessions combines conversations and recorded workspaces in one table. Workspace,
session name, provider, pending asks, last activity and status have sortable
column headings and filters. Sorting and filtering cover the loaded snapshot;
partial results stay labelled. Pending asks count open asks attached to each
conversation; unavailable counts stay unknown. Workspaces without a listed
conversation remain available through their history link. A recent directory
catalog, workers, loaded-text search and a live/registered-open filter can narrow
the view. Activity is a dated snapshot; Refresh
checks it again. A managed live mark requires a positive terminal observation
and an unchanged lease. A Claude PID registration is labelled separately, and
recent Codex or Antigravity writes are hints rather than live proof. Unknown
state stays visible; incomplete counts say so. Workspace links lead to the
current managed session and recorded earlier sessions, including account spans.
Herdr is a terminal backend, alongside tmux; it is not a transcript provider.

Open a conversation to read prompts and replies, copy a message as Markdown,
use its prompt outline, change Markdown marks, or choose the last 50, 100 or
500 prompts or Show all. Claude and Codex follow while the page is visible.
Scrolling up or focusing reading controls pauses automatic advancement; End or
Jump to newest resumes it. Antigravity refreshes a snapshot. A workspace follows
its successor session when you are at the tail; while you read an older session,
it keeps that content and offers an explicit jump. An account change within the
same session does not create another session boundary.

Asks shows scoped questions, open counts elsewhere, watcher status, moved-today
items and reasons for closed items. Open conversation locates the related turn
when possible and offers the full session when placement is uncertain. A missing
store is reported as not set up; read failures retain the last view. Remedy
controls copy fixed terminal commands; they do not perform setup or start a
watcher. Dismiss an ask on the page, or all pending asks of the selected session
after confirming, including any the filter hides. Stop, or leaving the session,
ends the batch after the current ask; changed asks are skipped, and Undo restores
what was dismissed. Existing Asks setup and privacy rules
above still apply.

Quotas shows every account in the dashboard's compact layout, with each
account's long and interactive sessions behind a one-line count. When you
share the same subscriptions across several machines, list the others in
`[fleet]`; Quotas then shows their sessions too, on the account with the same
provider and email (or the same account id, when no email is known):

```toml
[fleet]
hosts = ["workstation", "me@laptop.lan"]   # ssh destinations: ~/.ssh/config aliases work
# aiq = "~/.local/bin/aiq"                 # aiq's path there, if not the default
```

While a Quotas page is open, the daemon runs `ssh <host> ~/.local/bin/aiq
leases --json` on each host once a minute, and stops ten minutes after the
last read. ssh runs without prompts (`BatchMode`), a terminal, or agent or port
forwarding, so a host has to accept your key without a passphrase prompt; with
the daemon under launchd or systemd, that means a key that does not need the
agent, or an agent the service can reach. A host that does not answer is
named at the top of Quotas, its last answer stays on screen marked with its
age, and the error is under Technical details. Each host needs an aiq new
enough to have `aiq leases`. The reply lists only live long and interactive
sessions: account, provider and email, mode, pane or pid, workspace or
directory, and the session's why line. It never includes launch arguments,
prompts, transcripts or credentials. Nothing listens on any machine.

Resume, bare resume, auto resume and long auto resume are also copy controls.
Read-command buttons copy full-ID `aiq convo` commands, with `--follow` offered
for Claude and Codex.
For recorded safe launcher names, the Sessions row offers that launcher’s resume.
Directories and account names are displayed beside commands and are never
interpolated into them. Workspace attach and wrap-up commands include the lease
start guard and are available only with fresh verified metadata. They remain
terminal actions: the browser does not type into, start, attach, drain or stop
an agent. Auto variants retain their CLI permission-bypass behavior.

Keyboard help lists scoped shortcuts; single-key shortcuts can be switched off,
and Tab keeps its browser meaning. Theme, reading and keyboard preferences last
for the open page. Live status uses one polite announcement region; background
updates do not move reading focus, and full transcript text is not a live region.
Wide code and tables scroll within their own labelled areas. Whole-response
resource failures never truncate labels or quotes; choose a smaller conversation
window or Refresh to retry.

Workspace mapping uses a bounded read-only Git root query, falling back to the
recorded directory for a known non-repository. Unavailable mappings remain
explicitly unknown, so their history can be partial. Handoff notes are represented
only by metadata; their contents are not shown in this browser.

## Automatic provider and model selection

```bash
aiq run auto -p "do this thing"
aiq run auto --model-tier 0 --effort 6 -p "analyze this design"
aiq run auto --model-tier 2 --effort 2 -p "fix the failing test"
aiq run auto --model-tier 1             # interactive session
aiq run auto --providers claude,codex   # only these pools
```

`auto` ranks eligible accounts of every provider together (Claude, Codex,
Antigravity, Copilot) using the quota score, worker reserve and concurrency
limits, after the cost order (plan quota, then Claude extra usage, then the
last-resort providers; see [Cost order](#cost-order-plan-extra-usage-last-resort)).
Within a cost class it prefers Claude, then Codex, while they have quota
to spare. [Provider preference](#provider-preference) explains when
`selection.prefer` applies. It skips providers whose CLI is missing and providers with no model at
the requested tier. `--providers claude,codex` limits one launch to those
pools; `auto.providers` in `config.toml` sets the default (empty means every
provider), and the flag overrides it. A worker's retry and a long session's
takeover stay inside the same set.
Selection uses stored telemetry, as ordinary routing does; unknown or stale
telemetry cannot guarantee remaining quota. An early worker quota rejection
can retry on another account, including the other provider, under the existing
worker retry policy. Interactive sessions choose once at launch.

`-p` translates to Claude's print mode or Codex's `exec` command. The prompt is
preserved as one literal argument. Without `-p`, `auto` opens an interactive
session; add `-- "initial prompt"` to start it with a prompt. **Auto always
enables permission bypass**: `--dangerously-skip-permissions` for Claude or
`--yolo` for Codex, including workers and cross-provider retries. An explicit
`--yolo` is still accepted but is redundant. Native provider options require
`aiq run claude` or `aiq run codex`; `auto` does not translate arbitrary flags,
resume sessions (use `aiq run auto resume`, `aiq resume`, or `aiq long auto resume`), named launchers,
or forced accounts. `--wait` and `--mode` remain available, with worker mode
requiring `-p`. For a supervised session that moves between accounts, use
`aiq long auto` (see Long-running sessions).

Interactive `auto`, `aiq long auto`, auto resume and `aiq route` use tier 1.
Workers launched with `aiq run auto -p` use tier 2. Change the worker
default with `model_tier = 0` through `3` under `[worker]` in `config.toml`.
An explicit `--model-tier` wins for that launch and all its retries.

| Tier | Default effort | Claude | Codex | Antigravity | Copilot |
| --- | --- | --- | --- | --- | --- |
| 0 | xhigh (4) | Opus 5.6 (`opus`) | Astra 6.3 (`gpt-6.3-astra`) | Gemini 4 Carbon (`gemini-4-carbon-high`) | Astra (`gpt-6-astra`) |
| 1 | high (3) | Opus 5.6 (`opus`) | Astra 6.3 (`gpt-6.3-astra`) | Gemini 4 Carbon (`gemini-4-carbon-high`) | Sol 5.6 (`gpt-5.6-sol`) |
| 2 | high (3) | Sonnet 5.6 (`sonnet`) | Terra 6.1 (`gpt-6.1-terra`) | Gemini 4 Hydrogen (`gemini-4-hydrogen-high`) | Terra (`gpt-5.6-terra`) |
| 3 | medium (2) | Haiku 5.5 (`haiku`) | Luna 6 (`gpt-6-luna`) | — | Luna (`gpt-5.6-luna`) |

Claude Code resolves the family aliases. Use version 2.1.354 or newer
for the 5.6 rollout. Account availability and local pins can change which
version runs. See [Claude Code model configuration](https://code.claude.com/docs/en/model-config).

For Fable, choose Claude directly. A takeover to another Claude account
keeps Fable and checks its quota. A move to a different provider translates
Fable to tier 0. A later return to Claude uses Opus.

```bash
aiq run claude --model-scope fable -- --model fable
aiq long claude -- --model fable
```

Opus, Astra 6.3 and Carbon each fill tiers 0 and 1. When a takeover can
only infer the tier from a shared model name, it uses tier 1 and carries
the recorded effort where supported. A same-provider restart updates
older Codex Sol and Astra models to Astra 6.3, and Antigravity Neon and
Argon to Carbon. The mappings live in `internal/tier/tier.go`.

Antigravity retires Gemini 3.8 Flash on November 30, 2026. With no tier-3
model in the table, auto routing and long-session takeovers skip Antigravity
for tier 3, including takeovers of old Gemini 3.8 Flash sessions. Carbon
requires an eligible plan. Hydrogen is available on all plans. Check the
models available to your account with `agy models`.
[Antigravity model catalog](https://antigravity.google/docs/models)

Copilot serves the Codex models,
but no newer than the 5.6 generation below Astra; which of them an account may
pick depends on its Copilot plan (on a Copilot Free login every named model
was rejected as not available).

The requested tier stays fixed during retries; aiq never silently downgrades it.
Model-scoped quota windows bind only the selected model, so an exhausted Fable
cap does not disqualify an otherwise eligible Opus account. Antigravity's
Gemini tiers share the account's main windows. Claude models selected directly
in Antigravity draw on separate "3p" windows.

| Effort | Claude | Codex | Antigravity | Copilot |
| --- | --- | --- | --- | --- |
| 1 | low | low | low | low |
| 2 | medium | medium | medium | medium |
| 3 | high | high | high | high |
| 4 | xhigh | xhigh | xhigh | xhigh |
| 5 | max | max | xhigh | max |
| 6 | ultracode | ultra | xhigh | max |

The tier sets the default effort for auto, explicit `--model-tier` and
cross-provider translations without a recorded effort. A numeric `--effort`
or a native effort option overrides it. Choose only one. With an explicit
provider and no tier or effort, the CLI keeps its own defaults.
Claude's sixth setting means `xhigh` plus dynamic workflows and
requires Claude Code 2.1.203 or later. See the
[Claude CLI reference](https://code.claude.com/docs/en/cli-reference).
Model and client support still apply to each setting. Antigravity spells the
level as the model name's suffix (`gemini-4-neon-xhigh`), so a tier and an
effort become one `--model`. Hydrogen supports `xhigh`. Carbon caps
effort at `high`.

Both shared options also work with an explicit provider, before `--`:

```bash
aiq run claude --model-tier 0 --effort 6 -- -p "review this design"
aiq run codex --model-tier 2 --effort 3 -- exec "fix the failing test"
aiq long agy --model-tier 1 --effort 2
```

Explicit providers keep their configured model when no tier is supplied.
Do not combine a tier with `--model-scope` or a native model override; the tier
sets both the model and its quota scope. Pass native named effort values after
`--`, for example `aiq run claude -- --effort high -p "review this"`.

For a native integration, run `aiq route --supported claude,codex,agy` in its
workspace. The command selects aiq's default auto workhorse and writes one
versioned JSON object. A successful route contains `version: 1`, `provider`,
`account` and `model`, with `effort` and `scope` when applicable. The
supported list intersects the configured auto providers. Add
`--exclude provider/account` for each account that already refused the turn.

Launch the returned account with
`aiq run <provider> --mode interactive --account <account> --model-scope <scope> -- <native args>`.
Use `none` for an absent scope. Apply the returned model and effort using the
provider's native interface. The Antigravity model already includes its
effort suffix. Route selection starts no agent and consumes no worker slot.
It returns stable `error` tokens on failure, including `pool-exhausted` for
unavailable quota and `login-unavailable` when sign-ins need attention.

## Recipes

Habits that make the pool disappear from day-to-day work.

### Start from the menu

```bash
aiq
```

With no arguments on a terminal, aiq opens a start menu instead of the
command list:

```text
 aiq 0.7.13 · ~/personal/aiq

 › Session       New  Resume
   Agent         Any  Claude  Codex  boxed
   Length        Short  Long
   More          model tier, effort, account, permissions

   Start a new conversation in this directory.

 $ aiq run auto
```

Three rows cover most starts: a new session or one of this directory's to
resume, any agent or a named one (your launchers included), and short (this
terminal) or long (supervised in Herdr when started directly there, otherwise
tmux). `m` opens the rest: model tier,
effort, a specific account, and the permission bypass. Rows that do not
apply to the current choice dim and say why, and the line under the rows
explains the focused choice, including which account a routed start would
take right now.

The bottom line is the ordinary aiq command the choices add up to. Enter
prints it and runs it, so the menu doubles as a way to learn the commands.
The menu remembers the last start, so Enter alone repeats it. When a long
session already runs in the workspace, `a` attaches to it. `?` prints the
full command list, which `aiq help` also prints; piped or scripted, bare
`aiq` prints it too.

### Start a session without choosing anything

```bash
aiq run auto
```

When the question is "can I finish this session" rather than "which model
do I want", let aiq decide. It prefers Claude, then Codex
when both have quota to spare, opens an interactive session on tier 1
with permission bypass on, and stays there for the session. Pin the tier for
the session with `--model-tier`:

```bash
aiq run auto --model-tier 0              # request xhigh effort where supported
aiq run auto --model-tier 2 --effort 2   # cheap and quick
```

Add `-- "initial prompt"` to open the session with a first message already
sent.

### Leave a long job running

```bash
aiq long --backend tmux auto
```

For work that will outlast one account's quota (an overnight refactor, a QC
loop, an overseer that babysits PRs), this recipe explicitly requests tmux so
its detach and disconnection behavior applies even when started from Herdr. aiq
picks the account as `aiq run auto` does and opens the CLI in a tmux session
named after the repository. Type the task there, then detach (tmux prefix,
then `d`; `Ctrl-b d` by default). The session keeps running after you close
the terminal or drop an SSH connection. When the account runs low, the daemon
has the agent write a handoff note and restarts it on another account in the
same pane.

```bash
aiq long list      # which accounts your long sessions are on, busy or idle
aiq long attach    # from anywhere in the repository: back into its session
aiq long drain .   # move it to another account now
aiq long stop .    # end it
```

`aiq long --backend tmux auto --model-tier 0` requests xhigh effort where
supported. A takeover carries the effort the previous provider used. Run `aiq long --backend tmux auto` again in the same repository and it
attaches to the running session rather than starting a second one.

### Turn a session into a long one

A session started with `aiq run auto` sometimes turns into hours of work.
Exit it (`/exit`), then:

```bash
aiq long --backend tmux auto resume
```

The browser from `aiq resume` opens on this directory's sessions. Pick the
one you left and press `r`: the same conversation reopens in a supervised
tmux session, on an account aiq picks. It continues on other accounts, as in
the previous recipe. If you already know the id, skip the browser:
`aiq long --backend tmux auto resume 3f2a`. Omit `--backend tmux` to use the
current terminal's default, including native supervision directly inside Herdr.

### `aip`: ask from the shell prompt

A one-shot question should cost one line, with no quoting. This shell
function turns everything after `aip` into a single `aiq run auto -p` prompt,
and a line widget quotes the rest of the line at Enter so apostrophes,
question marks, globs and `!` history references pass through untouched:

```zsh
# ~/.zshrc
aip() {
  aiq run auto -p "$*"
}

# Shorthands whose arguments get passed verbatim when typed at the prompt.
verbatim_cmds=(aip)

_verbatim_accept_line() {
  local name rest
  for name in $verbatim_cmds; do
    [[ $BUFFER == "$name "* ]] || continue
    rest=${BUFFER#"$name "}
    # Skip lines already quoted, e.g. recalled from history.
    [[ $rest == "${(qq)${(Q)rest}}" ]] || BUFFER="$name ${(qq)rest}"
    break
  done
  zle .accept-line
}
zle -N accept-line _verbatim_accept_line
```

Then:

```text
$ aip how do I run a command on a remote machine over ssh without a tty?
$ aip what's the git command to drop the last commit but keep its changes?
$ aip why does !ls fail on this box?
```

Each call is a worker: scored per call, kept off accounts that carry an
interactive session when another is available, and retried on the next
account if the provider rejects it with a usage limit. The widget rewrites
the buffer before it is accepted, so the quoting is visible on the line as
it runs, history keeps the quoted form, and recalling a line does not quote
it twice. Add other functions to
`verbatim_cmds` to give them the same treatment.

## Scoring: spend what is about to vanish

For every *binding* window `w` of an account (the 5h and weekly windows,
plus a model-scoped weekly cap such as "Fable" when that model is your
default):

```text
remaining_w = 100 − used_w
hours_w     = time until w resets, floored at min_hours
perish_w    = min(remaining_w, remaining_weekly) / hours_w
credits     = reset_credits × 100 / hours_to_credit_expiry × weekly_weight
score       = (Σ perish_w × weight_w + credits)  ÷  (1 + worker leases on the account)
```

`perish_w` is the number of percentage points that vanish per hour if the
account sits idle. `weight_w` is 1 for the session window and
`weekly_weight` (default 5) for weekly windows, because one weekly point is
several session points' worth of tokens: an account whose week rolls over
in ten hours with 40% unspent gets the work all afternoon, not only in the
last hour. Highest score normally wins. Exhausted accounts (a binding window
at 100%, or a limit hit), disabled accounts, accounts without a login, and
Codex accounts whose latest poll definitively rejected their authentication
are filtered first; workers additionally respect the weekly reserve and the
per-account cap. Telemetry older than `stale_after_seconds` falls back to a
neutral prior. `aiq status --explain` prints the ranking with every term.

Reset credits expire, and each one is a full weekly window. Codex earns
them; Anthropic grants Claude accounts limit resets (Claude Code's
`/limit-reset`, clearing the session and weekly windows). An
account holding them scores as if that quota perished at the soonest
credit's expiry (a week out when the expiry is unknown). Once its weekly
allowance crosses `switch_pct`, it takes priority over a fresh account and
stays sticky until the remaining allowance is gone; this makes the credit
redeemable instead of leaving it stranded behind the final few percent.
Workers may drain such an account past the weekly reserve, and take it even
while it carries an interactive session. When it then hits its cap, the poll
that sees the block redeems a credit on its own — always for a weekly
block, and for a shorter window only when the credit would expire first or
within a day. Set `auto_reset_credits = false` to leave spending to
`aiq reset codex/<name>`.

### Cost order: plan, extra usage, last resort

Ranking goes by cost class before score:

1. **Plan quota.** Every account with subscription quota left, on any
   provider, Antigravity included (it serves Claude Opus 5.5).
2. **Extra usage.** A Claude account whose plan is spent, or nearly spent,
   but which can run on prepaid usage credits. Where one exists, plan quota
   that is nearly spent (at or below `drain_pct` for a long session, past
   `switch_pct` for an interactive pick) ranks after it: a few points of
   plan buy a short stretch and another move, the credits run on. A long
   session on such an account is not drained when its plan runs low. Claude Code switches to them on its own once
   the plan's windows run out ("Extra usage is now covering your
   requests"). aiq polls the balance and the monthly spend limit, and
   uses such an account only when `selection.extra_usage = true`, extra
   usage is on, the prepaid balance is above zero, auto-reload is off (so
   no card is charged), and the monthly limit is not reached. Workers may
   spend it past the weekly reserve. A worker rejected with "You're out of
   extra usage" or "You've hit your monthly spend limit" benches the
   account for an hour.
3. **Last-resort providers**, `selection.last_resort` in order (default
   Copilot), for `auto` and long-session takeovers once neither of the
   above is left. A provider still has to be allowed (`auto.providers`,
   `--providers`, `long.fallback`), and a long session still never moves
   to a provider with no model of its tier.

aiq reads the balance and the auto-reload setting together; a reading
older than 15 minutes, or an auto-reload setting it cannot read as off,
stops the spending. The switch only governs where aiq routes: a session
already running on an account with extra usage turned on spills into it
by itself when the plan runs out, whatever `extra_usage` says.

A sticky interactive session on extra usage moves back to plan quota at
its next launch, and keeps its account (one balance, not each in turn)
while no plan quota exists. A long session on extra usage moves once an
account has plan quota above `drain_pct`; a nearly spent one would only
bounce it back. A long session on a last-resort provider moves back to
such an account after `idle_rotate_minutes` of quiet. `aiq status` shows
the balance and marks accounts running on extra usage `extra` and
last-resort ones `last`.

### Provider preference

Inside a cost class, `auto` takes the providers in `selection.prefer`
first, in the order listed (default `["claude", "codex"]`). The preference goes
before the quota score. The score decides among accounts of the same
provider and among unlisted providers. Preference comes after
eligibility, the cost order, the long-session drain floor, the rule that
keeps workers off an account carrying an interactive session, and an
account that is ready to earn its reset credit. A nearly spent account
(past `switch_pct` for an interactive pick, at or below `drain_pct` for a
long session) gets no preference and competes on score. Workers have no
such mark; a worker sent to a Codex account in its last points is retried
elsewhere when the provider rejects it. `aiq run <provider>` and the
accounts inside one provider are ranked as before. Set `prefer = []` to
rank every provider by score alone.

A long session still moves to another account of its own provider first,
since that resumes the conversation. After that it follows
`long.fallback`. When the config file does not set it, that is the
preferred providers, then the others. aiq writes the whole file whenever
it saves a setting, so a file aiq has saved keeps the order it holds until
you edit the line.

## Install

For a first install on macOS or Ubuntu, install Git and Go (the version in
`go.mod` or newer), then clone and run:

```bash
git clone https://github.com/orlenko/aiq.git
cd aiq
./install-or-update.sh
```

For updates, run the same script from your existing checkout, from any directory:

```bash
~/code/aiq/install-or-update.sh       # use your checkout's actual path
```

The script fast-forwards the checkout's tracking branch, builds and atomically
installs `~/.local/bin/aiq`, refreshes provider and launcher shims, and installs
or restarts the current user's daemon (launchd on macOS, systemd on Ubuntu).
Run it as your regular user, without `sudo`. It refuses to pull over local
changes. Use `--no-pull` to install the current working tree, or `--no-daemon`
to install only the CLI and shims. On Ubuntu, daemon installation needs a
running systemd user manager. Add the printed shim directory and `~/.local/bin`
to your shell's `PATH`; the script does not edit shell startup files.

Alternatively, install manually:

```bash
go install github.com/orlenko/aiq/cmd/aiq@latest   # or: go build -o ~/.local/bin/aiq ./cmd/aiq
aiq shim install                 # then add the printed PATH line to your shell rc
aiq daemon install               # launchd (macOS) or systemd --user (Linux)
```

### Windows

aiq runs natively on Windows 10 and 11 for routed launches, accounts, polls,
status, the daemon, the start menu, the resume browser and long sessions. The
asks screens, the status-line install and `aiq ui` are not there yet; they say
so when asked.

A long session on Windows runs in a Herdr terminal (`hc` 0.1.23 was tested),
as Windows has no tmux: run `aiq long <provider>` in one, or start one with
`hc run --cwd <workspace> -- aiq long <provider>`. Three things differ from
macOS and Linux:

- The agent runs in a job object, which ends every process in it when the
  session's runner goes, so an agent never outlives its runner.
- Windows has no stop a console program can answer, so a takeover or
  `aiq long stop` ends the agent at once and the runner puts the console back.
  Both come at a turn's end, when the provider has written its transcript.
- A provider's hook command names `aiq.exe` with forward slashes, which cmd,
  PowerShell and Git Bash all read.

Account homes are made of symbolic links, which Windows lets an ordinary user
create only with Developer Mode on (Settings > System > For developers). Then,
with Git and Go installed, from PowerShell:

```powershell
git clone https://github.com/orlenko/aiq.git
cd aiq
.\install-or-update.ps1        # -NoPull builds the working tree, -NoDaemon skips the task
```

The script builds `~\.local\bin\aiq.exe`, writes the shims, puts the shim
directory and `~\.local\bin` first on your user `PATH` (open a new terminal
afterwards), and installs the daemon as a Task Scheduler task in this user's
`\aiq\` folder that starts at logon. A shim on Windows is a copy of `aiq.exe`
named for what it routes (`claude.exe`, `codex.exe`, a launcher's name). aiq
starts the CLI as its child, inside a job object that ends whatever the CLI
left running when aiq exits. aiq's data and config folders get an access list
that admits only you and the system account.

A CLI that npm installed is a batch file (`codex.cmd`), which Windows runs
through `cmd.exe`. aiq quotes each argument so that `cmd.exe` passes it on
unchanged, as node, Python and Rust programs read it. One thing cannot pass:
an argument with a line break, which aiq refuses with a message. Put such a
prompt on one line or give it on standard input.

After either installation method, add your first accounts:

```bash
aiq account add claude work      # Claude Code login + quota poll grant (two browser steps)
aiq account add claude home
aiq account add codex work       # codex login (one browser step)
aiq doctor
```

On a headless machine (an SSH session, or Linux with no `DISPLAY` or
`WAYLAND_DISPLAY`), the Codex login uses `codex login --device-auth`: open
the printed link on any device and enter the code. The browser flow needs a
callback to `localhost:1455` on the machine running aiq, which a browser
elsewhere cannot reach. Pass `--device-auth` or `--browser` to `aiq account
add` or `aiq account login` to override the detection, which reads the
environment. A tmux pane keeps what it started with, so a pane created over SSH
and later used at the machine still counts as headless, and a pane created at the
machine and later attached over SSH does not; use the flags in those panes. ChatGPT may require
device code authorization to be enabled in its security settings first. If a
login fails during `aiq account add`, the account is already saved, so retry
with `aiq account login codex/<name>`.

Where Claude Code's browser login does not work, such as a remote Linux machine,
a Claude account can log in with a token instead. Run `claude setup-token` on a
machine with a browser, then paste the token at the hidden prompt of:

```bash
aiq account add claude work --token-stdin       # or: aiq account login claude/work --token-stdin
aiq account authorize claude/work               # quota poll grant, with its own link and code
```

To guard against terminals silently shortening a paste, aiq accepts up to 512
bytes at the prompt. Pipe longer tokens in (at most 8 KiB including the newline).
Never pass a token as an argument. aiq keeps it in the account's home, readable by your
user only, on macOS too. It sets
`CLAUDE_CODE_OAUTH_TOKEN` for that account's sessions only, so everything a session
runs can read it. A nested aiq launch strips that token, even with
`--inherit-auth-env` and even after rotation. A token does not say whose it is.
aiq cannot warn if the token and poll grant belong to different accounts.
aiq stops routing to the account one year after the token was added. Run
`account login` with a new one before that.
`aiq account login claude/work` without the flag goes back to the browser login and
deletes the stored token, which stays valid: Anthropic documents no way to revoke
one, so guard it like a password. Token sessions have no Remote Control and no
claude.ai connectors.

A definitive Codex authentication rejection from the periodic quota poll
automatically removes that account from routing. `aiq account login codex/<name>`
verifies the replacement login with a fresh poll and restores it when
successful. For a manual pause, use `aiq account disable codex/<name>` and later
`aiq account enable codex/<name>`.

Sign in as the intended account at each browser step: sign out of claude.ai
or chatgpt.com first, or use a private window, so the browser does not hand
back the account it is already signed in as. aiq warns when two accounts
turn out to be the same login. When a Claude account with a poll grant, or a
Codex account, is logged in as someone other than the account aiq recorded,
aiq keeps the recorded identity, warns, and does not route to the account
until a login as the right person; if the account really changed hands, run
`aiq account authorize <provider>/<name>` (for Codex it accepts the login in
the home, with no browser).

If you run [aiquota](https://github.com/orlenko/misc/tree/main/quota-monitor) on the same machine,
`aiq account import` adopts its accounts instead: Codex `auth.json` files and
Claude poll grants move into the aiq homes and aiquota is re-pointed at them,
labels and grid order come along, and the Claude account matching the
current `~/.claude` login is registered as native. aiquota is not needed
for anything else.

## Commands

```text
aiq                                  start menu (on a terminal)
aiq claude [args...]                 same as the shim: route and launch
aiq codex  [args...]
aiq run <provider> [--account <name>] [--next] [--mode interactive|worker] -- [args...]

aiq status [--json] [--refresh] [--explain] [--events N]
aiq top                              live console view

aiq account list
aiq account add <provider> <name> [--device-auth|--browser|--token-stdin]
                                     new overlay home + login (+ poll grant for Claude)
aiq account login <provider>/<name> [--device-auth|--browser|--token-stdin]
                                     redo the CLI login
aiq account authorize claude/<name>  redo the quota poll grant
aiq account authorize codex/<name>   accept a new login as the account's identity
aiq account poll [<id>...]           poll now
aiq account label <id> <text>        label shown on the status page
aiq account order [<id>...]          display order within each provider column
aiq account rename <id> <new-name> [--keep-home]
                                     rename everywhere; moves the home and its login
aiq account enable|disable|remove <provider>/<name> [--purge]
                                     disable temporarily removes it from routing
aiq account use <provider>/<name>    pin this workspace
aiq account next <provider>          rotate this workspace
aiq account import [id[=name]...]    adopt aiquota accounts, if you have aiquota

aiq mark <provider>/<name> exhausted [--until 14:42|+2h|RFC3339]
aiq mark <provider>/<name> ready
aiq reset <provider>/<name>          consume a Codex or Claude reset credit

aiq resume [--all] [--print] [--launcher <name> | --bare] [<id>] [-- args]
                                     this directory's sessions: browse turns, resume one
aiq convo [--pane <id>] [--follow] [--last N] [--theme auto|light|dark] [--hide-markup] [<id>]
                                     only the prompts and replies of a running session
aiq asks [--all] [--no-mouse] | list | dismiss | restore | watch | workspaces | off | on | reset | setup
                                     what the agents in long sessions asked of you

aiq shim install|uninstall|path
aiq statusline install|uninstall|status   Claude status-line multiplexer
aiq ui [directory] | --info | --revoke | --help
                                     local browser Sessions and Asks (opt-in)
aiq daemon run|install|uninstall|status
aiq doctor [-v] [--device-auth|--browser]
                                     failed checks and how to fix them
```

`aiq doctor` prints only the checks that failed (`-v` prints every one), then
groups them into an ordered list of fixes, one per account, so a Claude
account that needs a new login and a new poll grant is one step with both
sign-ins. On a terminal it offers to go through the list: for each step it
says which account to sign in as and what to paste, runs the fix when you
press Enter (`s` skips, `q` stops), then checks everything again.

`aiq account rename claude/claude4 fourth` carries the account's usage,
leases, workspace pins, launch history, label and display order to the new
name. An overlay home at the default path moves with it, along with the
macOS keychain login Claude Code keeps for that path and any aiquota
credential path inside it, so no new login is needed. `--keep-home` renames
the account and leaves the home where it is; a native home never moves. A
running session holds the old name in its environment, so the rename waits
until no session is using the account.

Launch flags for orchestrators (also as `AIQ_MODEL_SCOPE`, `AIQ_WAIT`,
`AIQ_MODE` in the environment of a child):

- `--model-scope <name>` binds the named model-scoped window for this launch
  (`fable` skips accounts whose Fable weekly cap is dry; `opus` or `none`
  ignores it). Default comes from `providers.<p>.model_scope`.
- `--wait <duration>` (`600`, `600s`, `10m`) makes a worker poll for a free
  slot when every eligible account is at `max_workers_per_account`, instead
  of refusing; it still refuses at once when the pool is exhausted, since
  waiting cannot fix that. A value that does not parse is `bad-flags`.
  `[worker] wait_for_slot_seconds` sets a default.

Escape hatches: `AIQ_BYPASS=1 claude ...` runs the real CLI on your real
home with no routing; `claude auth ...`, `claude setup-token`, `claude
update`, `codex login` and `codex logout` always pass through.

## Machine interface

Two things are stable for other tools: exit codes and the status JSON.

**Exit codes.** A child's own exit code passes through unchanged. aiq's own
refusals exit with a distinct code and print one machine-readable line,
`aiq: refused: <token>`, before the human-readable message:

| code | tokens | meaning |
|---|---|---|
| 75 | `pool-exhausted`, `at-worker-cap`, `wait-timeout` | nothing available right now; try later or elsewhere |
| 78 | `no-accounts`, `no-binary`, `bad-flags`, `max-depth`, `account-not-found` | nothing to route to; a human has to change something |

`bad-flags` covers aiq's own flags only (`--mode`, `--wait`). An unknown
flag before `--` is not aiq's: it is forwarded to the CLI, which fails in its
own way with its own exit code.

**Status JSON.** `aiq status --json` and `GET http://127.0.0.1:7379/api/state`
(under `view`) return the same document, except that since v0.7.15 the API leaves
out `events` and each lease's `args`, and `GET /api/events` is gone. Launch
arguments and the audit log can hold prompts, and any local user can reach this
port. To read them, use `aiq status --json`, which runs as you and reads your
files. It shows the last 15 events, and `--events N` shows more; the daemon trims
the log to about 2000 rows. `args` is a string: the arguments joined by spaces and
shortened (80 characters each, about 300 in all), or for a long session a
JSON-encoded array in full.

`schema_version` is 1 from the command and 2 from the API. Additions do not bump
it; a field that changes meaning or goes away does. Stable fields:

```text
schema_version, generated_at, hostname
worker_capacity{<provider>: n}        free worker slots per provider, summed over eligible accounts
worker_capacity_by_scope{<provider>: {none: n, <scope>: n, …}}
                                      same, with that model-scoped window binding ("none" = ignored)
accounts[]:
  id, provider, name, enabled, native, identity, plan
  has_credential, eligible, ineligible, exhausted, reason, cooldown_until
  score, rank, terms[]                worker ranking (see Scoring)
  worker_slots                        free slots on this account (0 when ineligible)
  workers, interactive                live leases by kind
  windows[]: key, label, kind, scope, binding, used_pct, resets_at, window_seconds, source, observed_at
  leases[]: pid, mode, cwd, depth, started_at, drain, pane, workspace
            why: a long session's reason line, free text for people whose wording may change
rankings{"<provider>/<mode>": [{id, score, eligible, reason, terms}]}
events[]: ts, provider, account, type, detail     aiq status --json only
```

Size a batch fleet from `worker_capacity_by_scope[provider][scope]`; pick a
provider per model tier from the same map.

**Example: a review fleet spawning Codex seats.** An orchestrator that runs
inside a routed interactive `claude` session (depth 0) launches one process
per seat, which spawns `codex` by bare name with the prompt on stdin and the
result in a file:

```text
env:  AIQ_MODEL_SCOPE=<tier scope>  AIQ_WAIT=600     (inherited by the spawn)
argv: codex exec --ephemeral -C <repo> -s read-only -m <model> \
        -c model_reasoning_effort=<effort> --color never -o <result.md> -
stdio: stdin ← prompt (written once, then closed); stdout ignored; stderr tail kept
```

What aiq does with it: the shim classifies it as a worker (`exec` first,
stdout a pipe), routes it to an eligible account under that scope, forwards
stdin unchanged, tees stderr and stdout for the usage-limit patterns, and
reruns the same command on the next account if the provider rejected it
early. Six seats launched at once on a one-account pool run three at a
time with `AIQ_WAIT` set; without it, seats four to six exit 75
`at-worker-cap` immediately. A timeout that signals the process group reaches
both aiq and its child; aiq also forwards `SIGTERM`/`SIGHUP` to the child.
Depth is 1, well under `max_depth`.

## Storage

| What | Where |
|---|---|
| Overlay homes (credential, poll grant, `.claude.json` private; everything else symlinked) | `~/.local/share/aiq/claude/<name>/`, `~/.local/share/aiq/codex/<name>/` |
| Antigravity: the native account is `~/.gemini`; quota polls run in | `~/.local/share/aiq/agy-probe/` |
| Shims | `~/.local/share/aiq/shims/` |
| State (accounts, windows, leases, affinity, launches, events; no credentials) | `~/.local/share/aiq/state.db` |
| Daemon log | `~/.local/share/aiq/log/daemon.log` |
| Session navigator: its state at each daemon start, with a secret token while it is on; the ports it used lately (off by default) | `~/.local/share/aiq/ui-token`, `~/.local/share/aiq/ui-ports` |
| `aiq asks` items, with quotes of the agents' messages | `~/.local/share/aiq/asks.db` |
| `aiq asks` TypeSafe key | `~/.config/aiq/typesafe.key` |
| Config | `~/.config/aiq/config.toml` |
| Session transcripts `aiq resume` reads (never writes) | `~/.claude/projects/`, `~/.codex/sessions/`, plus any unsynced copies in the overlay homes |
| Service | `~/Library/LaunchAgents/dev.aiq.daemon.plist` or `~/.config/systemd/user/aiq.service` |

`AIQ_DATA_DIR` and `AIQ_CONFIG` relocate the data directory and the config
file.

## Configuration

Everything has defaults; the file is optional.

```toml
version = 2

[providers.claude]
binary = ""              # discovered on PATH (outside the shim dir) when unset
model_scope = "auto"     # scoped weekly cap that binds; "auto" reads settings.json model
wrapper = ""             # launcher for interactive and long sessions (see below)

[providers.codex]
binary = ""
model_scope = "auto"     # reads config.toml model
wrapper = ""

[selection]
interactive_policy = "sticky"   # sticky | score
switch_pct = 95.0
stale_after_seconds = 900
weekly_reserve_pct = 0.0
max_workers_per_account = 3
max_depth = 3
min_hours = 0.25
weekly_weight = 5.0
auto_reset_credits = true       # redeem a Codex or Claude reset credit when a holder is blocked
extra_usage = false             # spend Claude prepaid extra usage once plan quota is gone everywhere
last_resort = ["copilot"]       # providers used only after plan quota and extra usage
prefer = ["claude", "codex"]    # providers auto takes first within a cost class; [] = by score alone

[worker]
model_tier = 2                  # default tier for aiq run auto -p (0 to 3)
retry = true
retry_max_seconds = 60.0
wait_for_slot_seconds = 0       # workers poll this long for a free slot at the cap
# limit_patterns = ["(?i)hit your (usage|session|weekly) limit", ...]

[poll]
interval_seconds = 300
timeout_seconds = 60

[display]                       # status page and `aiq status`
order = ["claude/work", "claude/home", "codex/work"]
[display.labels]
"claude/work" = "Claude · work"

[daemon]
listen = "127.0.0.1:7379"       # 127.0.0.1 or [::1] only; see below

[auto]
providers = ["claude", "codex"]  # pools auto may pick; empty = every provider

[long]
claude_auto_account_switch = false # allow a resumed Claude takeover to share history without asking
drain_pct = 4.0                 # ask for a handoff note at this much remaining
fallback = ["claude", "codex", "agy", "copilot"]  # takeover order after the session's own provider
check_interval_seconds = 30
idle_grace_seconds = 20
idle_rotate_pct = 15.0          # move a quiet session off an account this low (0 = off)
idle_rotate_minutes = 15        # ...once it has been quiet this long
tmux_prefix = "aiq"

[ui]
navigator = false              # optional local browser navigator; restart daemon after changing

[fleet]
hosts = []                      # other machines whose sessions Quotas shows, over ssh (see the navigator)

[updates]
enabled = true                  # keep npm-installed codex/claude current
interval_hours = 24

[telemetry]
claude_statusline = true
```

`daemon.listen` must be `127.0.0.1` or `[::1]` with a plain port. With anything else,
including `localhost` or `0.0.0.0`, `aiq daemon install` refuses, and a daemon that is
already installed keeps polling and supervising long sessions but serves no status page
or API, so scripts calling its URL get connection refused. To read the page from another
machine, use a tunnel with a local port of its own: `ssh -L 17379:127.0.0.1:7379 host`,
then open `http://127.0.0.1:17379/`. A running daemon keeps the address it started with
until it restarts. A daemon from before 0.7.13 on the same port also stops a newer one
starting, which then logs why and takes over once the older one stops. `aiq doctor` and
`aiq daemon status` say what they can observe, and
`lsof -nP -a -c aiq -iTCP -sTCP:LISTEN` lists aiq's listeners. With a refused address, the
install script replaces the binary, then stops at the daemon step with the same advice.

## Launchers

A launcher is a named program that starts the CLI in an environment of its
own: a sandbox, a recorder, a profiler. Routing happens first, so the
launcher inherits a session that already has an account.

Nothing is ever wrapped unless its name is the word you typed. Plain
`claude` and `codex` keep exec'ing the CLI directly.

```bash
aiq launcher add boxed --provider claude --credential file \
  --env BOX_ALLOW='$CLAUDE_CONFIG_DIR' -- /usr/local/bin/boxed --profile strict
```

which registers

```toml
[launchers.boxed]
provider   = "claude"
command    = "/usr/local/bin/boxed"
args       = ["--profile", "strict"]
credential = "file"
fallback   = ["boxed-codex"]
[launchers.boxed.env]
BOX_ALLOW = "$CLAUDE_CONFIG_DIR"
```

and writes `~/.local/share/aiq/shims/boxed`, so all three of these start it:

```text
boxed [args...]            the shim
aiq boxed [args...]        the same, spelled out
aiq long boxed [args...]   supervised, with drain and takeover
```

The contract:

- The launcher receives the CLI's arguments, after any `args` of its own,
  and starts the CLI itself.
- `CLAUDE_CONFIG_DIR` (or `CODEX_HOME`) already names the chosen account's
  overlay home. A launcher that confines the CLI has to let it reach that
  directory, and the real `~/.claude` / `~/.codex` the overlay links into.
  An `env` value may name those variables, as `BOX_ALLOW` does above; they
  expand when the launcher runs.
- aiq drops its own shim directory from `PATH` first, so a launcher that
  starts `claude` or `codex` by bare name reaches the real CLI instead of
  routing a second time. A launcher may therefore be named after the very
  command it wraps. `AIQ_BINARY` holds the resolved path, `AIQ_LAUNCHER` the
  name in use.
- `credential = "file"` writes the account's credential into the overlay
  home before the launch, for a launcher that cuts the CLI off from the
  system credential store. Without it such a launcher gets a login prompt.
  A token the CLI then refreshes stays in that file; `aiq doctor` says so
  when the copy in the store has fallen behind.
- Workers, logins, passthrough commands and telemetry probes never use a
  launcher. They are not sessions a person is sitting in front of, and some
  have no terminal at all.

A long session started under a launcher keeps it across a takeover.
`fallback` names the launchers it may move to, in order; the providers of
those launchers are the only ones it moves between, so a session never
quietly loses the launcher it was started with. `aiq long <name>` prints the
order it will use.

## Scope

Not in this version: agy (Antigravity) accounts.

## A note on the Claude quota endpoint

Codex quota comes from the documented `codex app-server` RPC. Claude has no
documented read path for subscription usage, so aiq uses the same OAuth
usage endpoint Claude Code's own `/usage` calls, with a grant minted through
Claude Code's OAuth client. That endpoint is not a public API and may change
or be restricted without notice; if it stops answering, routing degrades to
the status-line feed (live for the account in use) and worker rejections,
and `aiq doctor` says so.

## License

[MIT](LICENSE)

## Contributing

See [AGENTS.md](AGENTS.md) and the [quality gates](docs/quality.md).
