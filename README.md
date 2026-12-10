<p align="center">
  <img src="assets/icon.png" alt="CCLimitPing icon" width="160">
</p>

# CCLimitPing (`limitping`)

**English** | [中文](README.zh-CN.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![CI](https://github.com/wavever/CCLimitPing/actions/workflows/ci.yml/badge.svg)](https://github.com/wavever/CCLimitPing/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/wavever/CCLimitPing?include_prereleases&sort=semver)](https://github.com/wavever/CCLimitPing/releases)
![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-macOS%20%7C%20Linux-lightgrey)

Start the next **Claude Code** or **Codex** rate-limit window the moment the
previous one resets.

Claude Code and Codex subscription limits run on **5-hour rolling windows**
(plus a weekly cap). A fresh 5h window does not start just because the previous
one reset; it starts when you send the first billable request. If that
happens hours later, the gap is wasted and your window schedule drifts.

`limitping` watches the reset time and sends one tiny request through the
official provider CLI right after rollover. Run it once, keep `watch` in the
foreground, or start a detached `bg` watcher that keeps your window chain alive
after the terminal closes.

Each provider kind can hold several logins. Every account has an ID such as
`claude:work`, and every command takes one, so several subscriptions can be
watched side by side. A single login is still just `claude:default` (or
`codex:default`), and it needs no configuration beyond the login itself.

```
claude:default ✓ pinged (6.6s)
codex:default ✓ pinged (14s, 19,426 tokens (in 19,414 / out 12), $0.0023)
```

## Highlights

- Keeps 5h windows continuous by pinging as soon as a reset is safely available.
- Runs several logins of the same provider side by side: each `[[claude]]` /
  `[[codex]]` / `[[opencode_go]]` entry is an account with its own credential
  directory, ID (`claude:work`), usage, state, hooks and watch lock.
- Runs the way you do: one-shot `ping`, foreground `watch`, or detached
  `bg start` with `bg status`, `bg logs -f`, and `bg stop`.
- Shows 5h and weekly usage, reset countdowns, and background watcher state from
  read-only usage endpoints.
- Counts today's, this week's and this month's tokens and what they would have
  cost at API rates, read from the CLIs' own local session transcripts — the
  number the percentages never show.
- Triggers Claude Code and Codex through their official CLIs using your existing
  logged-in credentials.
- Detects active Claude/Codex turns via CLI hooks, so a ping never interrupts a
  session that is already about to start the window itself.
- Auto-resumes parked tasks: `limitping continue <selector>` proxies the
  official CLI and types your continue message the moment the 5h limit
  recovers, so an overnight task doesn't sit at the limit until morning.
- Spends reset credits before they lapse — Codex reset credits and Claude reset
  cards (the one-off usage-limit resets Anthropic hands out, e.g. at a model
  launch): `status` lists them, `limitping redeem` cashes one in by hand, and
  `auto_redeem = true` lets `watch` / `continue` spend one on its own once it is
  close to expiring — a banked reset is worth nothing after it expires. Off by
  default, because redeeming is irreversible.
- Types short: every command also works as `lmp` (e.g. `lmp s`, `lmp w`).
- Includes dry-run modes, weekly-limit guards, reset buffers, cheap-model
  defaults, macOS notifications, local config, and no telemetry.

## Quick start

```sh
curl -fsSL https://raw.githubusercontent.com/wavever/CCLimitPing/main/install.sh | sh
limitping config init
limitping status
limitping ping --dry-run
limitping watch                # foreground, low-power (Ctrl-C to stop)
# ...or run it in the background, freeing your terminal:
limitping bg start
limitping bg status
limitping bg logs -f
```

Use dry-run first if you want to inspect what would happen without consuming
provider quota: `limitping ping --dry-run`, `limitping watch --dry-run`, or
`limitping bg start --dry-run`.

## Supported providers

| Provider | Read usage (zero-quota) | Trigger | Auth |
|---|---|---|---|
| **Claude Code** | `…/api/oauth/usage` | interactive Claude Code CLI | OAuth (Keychain / `~/.claude`) |
| **Codex** | `…/backend-api/wham/usage` | `codex exec --ephemeral` | OAuth (`~/.codex/auth.json`) |
| **OpenCode Go** | `opencode --standalone api experimental.usage.limits` | `opencode --standalone run` | opencode CLI login (`opencode auth login`) |

Each row is a provider kind. Every configured account of that kind reads and
triggers through its own login, selected by `credential_dir`.

## How it works

Two cleanly separated jobs:

| Job | Mechanism | Cost |
|-----|-----------|------|
| **Trigger** a new window | the official CLI (interactive Claude Code / headless `codex exec` / `opencode run`) | a tiny slice of quota (this is the point) |
| **Read** usage & reset times | zero-quota usage endpoints (the same ones CodexBar / community plugins use) | none — never starts a window |

When `watch` sees a 5h window has reset, it first checks whether a Claude/Codex
session is actively mid-turn. If one is, `limitping` waits and re-reads usage
instead of sending its own ping, because that session's next model request will
start the new window naturally. This check relies on the
[CLI hooks](#active-session-detection-hooks) (installed by the install script
for the native logins). Without them, Claude reports no active task, and
Codex's own session log (a rollout under that account's `sessions/` directory
whose last turn is still open) answers for Codex.

- **Claude**: reads `GET https://api.anthropic.com/api/oauth/usage` using the
  OAuth token from the account's store: the macOS Keychain
  (`Claude Code-credentials`, or a path-hashed item for an explicit directory)
  or `<credential_dir>/.credentials.json` (`~/.claude` by default). Triggering
  uses a TTY-backed interactive
  `claude "<prompt>"` session, so it continues to start the Claude
  subscription-backed window after the headless print command moves to Agent
  SDK/API credits. The ping is kept as bare as the interactive CLI allows: it
  runs under its own `--session-id` and its transcript is deleted afterwards
  (pings used to pile up as "." conversations in `claude --resume`), with your
  hooks off (`disableAllHooks`), no MCP servers (`--strict-mcp-config`), no
  tools (`--tools ""`), no CLAUDE.md and nothing added to your prompt history
  — each flag only when the installed Claude Code supports it. The ping runs in
  the directory `watch` was started from when Claude Code trusts it; otherwise
  (the home directory, say, whose trust Claude Code does not keep) it borrows a
  directory Claude Code does trust and that has no project settings, so its
  workspace-trust prompt never blocks it — and only when the transcript can be
  deleted, so nothing is left behind there. If the usage endpoint returns an ambiguous 429, limitping
  uses the free token-counting endpoint (which does not create a Message) to
  distinguish a real endpoint throttle from Claude Code subscription access
  being disabled.
- **Codex**: reads `GET https://chatgpt.com/backend-api/wham/usage` using the
  OAuth token from the account's `auth.json` under its `CODEX_HOME`
  (`~/.codex` by default). Triggering runs
  `codex exec --ephemeral --json "<prompt>"`. `--ephemeral` is the reason the
  ping is headless: the interactive CLI cannot skip persisting a session, so
  every ping used to leave an "ok" conversation behind in `codex resume` and in
  the Codex Desktop thread list. `--json` makes the ping verifiable — its
  `turn.completed` event is the only local proof that a billable request went
  out, and it is where the reported token count and cost come from. The ping
  also runs with `--disable hooks` and `--sandbox read-only`: your hooks have no
  business firing for a synthetic session (it must not register itself as an
  active Codex session either), and nothing reviews what the model does on this
  path, unlike an interactive session with you at the keys.
- **OpenCode Go**: reads the Go allowance through OpenCode's own local API
  (`opencode --standalone api experimental.usage.limits`), which reports the
  account's 5h, weekly and monthly meters without spending quota. Triggering
  runs `opencode --standalone run --format json --model <model> "<prompt>"`
  under a session id chosen up front, so the synthetic session can be deleted
  afterwards; its `step_finish` events carry the ping's tokens and cost. The
  ping gets a private project and config with every tool denied, so the user's
  AGENTS.md cannot turn a one-request ping into a tool loop. Any paid Go model
  starts a window — the default is one with a large monthly allowance so a ping
  does not eat a scarce model's cap. Enable it with `enabled = true` on an
  `[[opencode_go]]` entry after `opencode auth login`; it is off by default
  because the CLI and subscription are optional. Only the native login (a
  singleton entry with no `credential_dir`) works for now: explicit OpenCode Go
  credential directories are disabled until CLI login isolation is verified.

Claude/Codex tokens are reused from the official tools (no separate login) and
refreshed on 401. OpenCode Go likewise reuses the credentials stored by the
`opencode` CLI, including the OAuth refresh it performs.

## Install

`limitping` ships as a single self-contained binary — **no Go required**.

**One-line script** (macOS / Linux):

```sh
curl -fsSL https://raw.githubusercontent.com/wavever/CCLimitPing/main/install.sh | sh
```

Downloads the right prebuilt binary from the
[latest release](https://github.com/wavever/CCLimitPing/releases/latest) into
`/usr/local/bin` (or `~/.local/bin`). Override with `LIMITPING_INSTALL_DIR`.

**Upgrade** — replace the installed binary with the latest release:

```sh
limitping upgrade
```

`upgrade` checks first and says so if you are already current; `--force`
reinstalls anyway. `status`, `ping`, `bg status` and `continue` also announce a
new release before their own output, once per release:

```
✨ Update available!  0.9.0 -> 0.10.0
   Release notes: https://github.com/wavever/CCLimitPing/releases/latest

     1. Update now (runs `limitping upgrade`)
   ❯ 2. Skip
     3. Skip until next version

   ↑/↓ move · Enter confirm · Esc skip
```

Move with the arrow keys and confirm with Enter, the way the provider CLIs do
it; the number keys still pick an option outright. The cursor starts on Skip
because the notice interrupts the command you actually ran, so Enter, Esc and
Ctrl-C all leave everything as it was. Option 3 records the release in
`~/.config/limitping/version.json` and stays quiet until the next one. The check
runs at most every four hours, never blocks for more than two seconds, and is skipped
entirely without an interactive terminal — so `--json`, the `hook` callback and
background watchers stay silent.

Aliases: `limitping up`, `limitping update`.

**Uninstall** — remove the installed binary plus config/cache:

```sh
limitping uninstall
```

Aliases: `limitping rm`, `limitping remove`.

Use `limitping uninstall --keep-config` to preserve `~/.config/limitping` (or
`$XDG_CONFIG_HOME/limitping`).

**Manual download** — grab the archive for your platform from the
[Releases](https://github.com/wavever/CCLimitPing/releases) page (`.tar.gz` for
macOS/Linux, `.zip` for Windows):

```sh
tar -xzf limitping_darwin_arm64.tar.gz
sudo mv limitping /usr/local/bin/
```

**Homebrew** (macOS / Linux) — `brew install wavever/tap/limitping`
_(works once the Homebrew tap is set up — see `.goreleaser.yaml`)._

**From source** (developers, needs Go 1.25+):

```sh
go install github.com/wavever/CCLimitPing/cmd/limitping@latest
# or, from a clone:
go build -o bin/limitping ./cmd/limitping
```

Each account reads its own CLI login: the directory its `credential_dir` names,
or the native `~/.claude` / `~/.codex` login when it has none. Log in once per
account with that directory:

```sh
CLAUDE_CONFIG_DIR=/path/to/claude-work claude
CODEX_HOME=/path/to/codex-work codex login
XDG_DATA_HOME=/path/to/opencode-work opencode auth login  # explicit dirs disabled for now
```

limitping itself never reads `CLAUDE_CONFIG_DIR`, `CODEX_HOME` or
`XDG_DATA_HOME`: those only tell the CLI where to log in. The configured
`credential_dir` is what every command uses. (Explicit OpenCode directories are
currently rejected until login isolation is verified — see
[account limits](#account-limits).)

## Usage

```sh
limitping config init          # write ~/.config/limitping/config.toml
limitping status               # 5h/weekly % + reset countdowns + today/week/month tokens (alias: s)
limitping status --provider claude:work  # one account
limitping status --json        # machine-readable JSON for each account
limitping status -v            # also print the per-model breakdown and raw JSON
limitping ping                 # trigger all enabled accounts now (alias: p)
limitping ping claude          # every Claude account
limitping ping claude:work     # one account
limitping ping --dry-run       # show the commands without sending
limitping watch                # foreground daemon: ping each window at reset (alias: w)
limitping watch claude         # watch every Claude account (claude|codex|opencode-go)
limitping watch codex:work     # watch one account
limitping watch --live         # optional live heartbeat/status line
limitping watch --dry-run      # log when pings would fire, without sending
limitping schedule codex --at 05:00 --at 13:00  # ping at daily local times
limitping schedule --every 5h  # ping on a fixed interval instead of reset time
limitping redeem --dry-run     # show which reset credit / reset card would be spent
limitping redeem claude:work   # spend a Claude reset card now (irreversible; claude|codex;
                               # refuses while the windows are under half used — --force)
limitping continue codex:work  # proxy the CLI; auto-resume the task on 5h recovery
limitping continue codex:work --yolo        # flags after the selector pass through
limitping continue claude:default --dangerously-skip-permissions
limitping bg start             # run watch in the background, freeing the terminal
limitping bg status            # running? + usage + the next planned ping (alias: limitping bg)
limitping bg logs -f           # follow the background watcher's log
limitping bg stop              # stop the background watcher
limitping hooks install        # install active-session detection hooks for every account
limitping hooks uninstall      # remove those hooks
limitping hooks status         # check they are installed, current and (Codex) trusted
limitping version              # print the version (aliases: v, ver)
limitping upgrade              # update to the latest GitHub release (aliases: up, update)
limitping uninstall            # remove limitping plus config/cache (aliases: rm, remove)
```

Short aliases are also available for config commands: `limitping c i` for
`config init` and `limitping c p` for `config path`.

### Accounts and selectors

A provider *kind* is `claude`, `codex` or `opencode-go`. Each configured login
is an account with the ID `kind:name` (`claude:work`, `codex:default`,
`opencode-go:personal`). `opencode_go` is the TOML key only; commands, IDs and
state paths use `opencode-go`.

Every command that acts on accounts takes one selector, either positionally or
as `--provider`:

| Selector | Meaning |
|---|---|
| omitted or `all` | every enabled account |
| `claude` | every configured Claude account, disabled ones included |
| `claude:work` | exactly that account, even if disabled |

`status` accepts no positional selector, so use `--provider` there. The other
commands take either form; passing both, or an empty `--provider`, is an
error. There are no comma lists and no case folding. `all` is reserved only as
a whole selector, so `claude:all` is an ordinary account name.

Text output, errors, ping lines and schedule announcements name the full ID, so
`status` starts each block with `claude:default` rather than `claude`.

`redeem` selects Claude/Codex accounts only and spends at most one reset per
run. With no selector it considers every enabled Claude/Codex account; if more
than one of them holds a redeemable credit it lists the IDs and asks you to name
one (`--force` does not bypass that). `continue` selects exactly one Claude/Codex
account: a bare kind works only when that kind has a single configured entry,
otherwise name `kind:name`; `all` is rejected.

### Command aliases

`limitping --help` lists aliases inline, for example `ping, p`, and its own
`Aliases:` line shows both binary names so either one is discoverable from the
other.

The binary itself has a short name too: the installer symlinks `lmp` next to
`limitping`, so `lmp status`, `lmp w`, and `limitping status` are the same
command. The installer skips the link if `lmp` already exists or resolves to
another command on your PATH — a symlink in `/usr/local/bin` shadows anything
it collides with. (Building from source? `ln -s limitping /usr/local/bin/lmp`.)

| Command | Aliases |
| --- | --- |
| `status` | `s`, `stat` |
| `ping` | `p` |
| `watch` | `w` |
| `schedule` | `sched` |
| `redeem` | `r` |
| `background` | `bg` |
| `config` | `c`, `cfg` |
| `config init` | `c i` |
| `config path` | `c p` |
| `version` | `v`, `ver` |
| `upgrade` | `up`, `update` |
| `uninstall` | `rm`, `remove` |

`ping` shows the exact command and a live timer (a spinner on a terminal). The
Codex ping reports the turn's tokens and an equivalent API cost, read from
`codex exec --json`; Claude's interactive trigger session exposes no reliable
machine-readable per-ping usage, so it shows elapsed time only:

```
claude:default → claude --model haiku --session-id 6f1c2a9e-4b7d-4e2a-9c31-0d5e8f7a1b23 --settings "{\"disableAllHooks\":true,\"promptSuggestionEnabled\":false}" --strict-mcp-config --tools "" -- .
claude:default ✓ pinged (6.6s)
codex:default → codex exec --ephemeral --json --skip-git-repo-check --disable hooks --sandbox read-only -c model_reasoning_effort=low -m gpt-5.6-luna ok
codex:default ✓ pinged (14s, 19,426 tokens (in 19,414 / out 12), $0.0023)
```

`ping` and the `watch` log always name the model. In the rare case limitping
cannot pick one — no catalog on disk, or no recognizable budget tier in it — the
Codex CLI chooses instead, and the model is reported alongside the command so
you still see what the ping spent quota on:

```
codex:default → codex exec --ephemeral --json … -c model_reasoning_effort=low ok  (model: gpt-5.6-sol)
```

A ping ends by printing the same window view `status` gives, for the providers
it pinged — a ping is far too small to move the used percentage, so its own
output cannot show whether a window started. Reading usage costs nothing and
never starts a window. `--dry-run` skips it: nothing was sent, so there is no
new state to report.

Example `status`:

```
claude:default
  5h     [█████░░░░░]  51.0% used      resets in 3h14m    (Sun 00:10 UTC+8)
  weekly [█████░░░░░]  54.0% used      resets in 7h04m    (Sun 04:00 UTC+8)
  today  55.0M tokens  ≈ $41.03
  week   310.4M tokens  ≈ $198.72
  month  1.02B tokens  ≈ $684.15

codex:default (plus)
  5h     [██░░░░░░░░]  24.0% used      resets in 3h15m    (Sun 00:11 UTC+8)
  weekly [████░░░░░░]  37.0% used      resets in 111h57m  (Thu 12:53 UTC+8)
  today  20.5M tokens  ≈ $10.06
  week   96.3M tokens  ≈ $45.80
  month  412.7M tokens  ≈ $187.24
  reset credits 1 reset available
    - available, granted Jun 17 17:38, expires Jul 17 17:38 UTC+8 (in 24d6h)
```

Each block is labelled with the account's full ID.

Text status defaults to **used** percentage. Set `usage_display = "remaining"` if
you prefer the same mental model as Codex's "Usage remaining" UI.

### Tokens and cost: today, this week, this month

The `today`, `week` and `month` lines answer what the percentages cannot: how
much this machine actually consumed since local midnight, since Monday and since
the 1st of the month, and what that would have cost at published API rates —
the value a subscription is returning. These are calendar periods, not the
provider's rolling 5h/weekly windows. The usage endpoints
only ever report percentages, so the tokens are totalled from the transcripts
the CLIs already write to disk (`projects/` under each Claude account's
credential directory, `sessions/` under each Codex account's) — never from an
ambient `$CLAUDE_CONFIG_DIR` or `$CODEX_HOME` — the same source ccusage and
CodexBar read, and priced with the [LiteLLM](https://github.com/BerriAI/litellm)
dataset limitping already caches for `ping`. Nothing is uploaded: the scan is
local, read-only, and runs alongside the usage fetch; one pass over the month's
transcripts yields all three periods, and only files written to since the period
began are opened.

Two consequences worth knowing: it is a **local** view — sessions run on another
machine, or in the web app, leave no transcript here and are not counted — and
the cost is an **estimate**, since a subscription does not bill per token. A
model too new to be in the pricing dataset still has its tokens counted; it just
adds nothing to the dollar figure (`cost_complete: false` in JSON).

Each request is priced on its own, the way the API would bill it: Claude Code's
one-hour prompt-cache writes at the one-hour rate rather than the five-minute
one, and a request whose prompt runs past a model's long-context threshold
(272K tokens for OpenAI's, 200K where Anthropic has one) entirely at the
long-context rates. A streamed Claude reply is counted once, at its final output
count.

`status -v` breaks each period down by bucket and by model:

```
  today  55.0M tokens  ≈ $41.03
         in 770 · cache 53.6M read / 1.1M write · out 300.6K
         claude-opus-5              54.9M tokens  ≈ $40.95
         claude-haiku-4-5-20251001  67.4K tokens  ≈ $0.09
  week   310.4M tokens  ≈ $198.72
         ...
```

The lines are omitted entirely for a provider whose CLI has never run on this
machine — silence there is honest, where `0 tokens` would claim a quiet month.

`status --json` returns the same data as a JSON array (one object per account),
for scripts and dashboards. Each object carries `provider` (the kind), `account`
(the name) and `id` (`kind:name`). Progress chatter is suppressed so stdout
stays a single valid document; an account that fails to read becomes
`{"provider": "...", "account": "...", "id": "...", "error": "..."}` and the
command exits non-zero. Add `-v` to embed each account's raw response under
`raw`.

`today`, `week` and `month` are omitted for a provider with no local transcripts
at all. When present, each carries `start` (the period's first local day; `today`
also keeps it as `date`), `cost_usd` is the API-rate estimate, and
`cost_complete` is false if a model that ran had no published rates, making that
figure a lower bound.

A window key (`five_hour` / `weekly` / `monthly`) is omitted when the provider
does not currently enforce that limit — e.g. OpenAI temporarily removed Codex's
5h window on 2026-07-12, leaving only the weekly cap, and `monthly` exists only
for OpenCode Go. Text mode prints
`not currently enforced` for such a window, and `watch` schedules its ping at
the weekly reset instead of every 5h.

An enforced limit that nothing has started yet is a different state: text mode
prints `(no active window)` and `resets_at` is absent from the JSON, because a
rolling window has no reset time until a request anchors it. Codex does not
report that state directly — it answers with a full-length window that slides
forward on every read (`reset_after_seconds` equal to `limit_window_seconds`),
i.e. when a window *would* end if you started one now. limitping normalizes that
away, so a reset time is only ever shown for a window that is really running.

```json
[
  {
    "provider": "codex",
    "account": "default",
    "id": "codex:default",
    "plan": "plus",
    "five_hour": {
      "used_percent": 24,
      "remaining_percent": 76,
      "active": true,
      "resets_at": "2026-06-17T05:51:45+08:00",
      "remaining_seconds": 11700,
      "window_seconds": 18000
    },
    "weekly": {
      "used_percent": 37,
      "remaining_percent": 63,
      "active": true,
      "resets_at": "2026-06-24T00:51:45+08:00",
      "remaining_seconds": 403020,
      "window_seconds": 604800
    },
    "credits": { "has_credits": false, "unlimited": false, "balance": "0" },
    "reset_credits": {
      "available_count": 1,
      "credits": [
        {
          "status": "available",
          "granted_at": "2026-06-17T17:38:38Z",
          "expires_at": "2026-07-17T17:38:38Z"
        }
      ]
    },
    "today": {
      "date": "2026-06-17",
      "start": "2026-06-17",
      "input_tokens": 674291,
      "cache_read_tokens": 19719552,
      "cache_creation_tokens": 0,
      "output_tokens": 81039,
      "total_tokens": 20474882,
      "cost_usd": 10.059257,
      "cost_complete": true,
      "models": [
        { "model": "gpt-5.6-sol", "total_tokens": 13774852, "cost_usd": 7.748941 },
        { "model": "gpt-5.6-terra", "total_tokens": 6700030, "cost_usd": 2.310316 }
      ]
    },
    "week": {
      "start": "2026-06-15",
      "input_tokens": 3102544,
      "cache_read_tokens": 92800114,
      "cache_creation_tokens": 0,
      "output_tokens": 398201,
      "total_tokens": 96300859,
      "cost_usd": 45.801276,
      "cost_complete": true,
      "models": [
        { "model": "gpt-5.6-sol", "total_tokens": 71203817, "cost_usd": 38.412530 },
        { "model": "gpt-5.6-terra", "total_tokens": 25097042, "cost_usd": 7.388746 }
      ]
    },
    "month": {
      "start": "2026-06-01",
      "input_tokens": 13250117,
      "cache_read_tokens": 397840326,
      "cache_creation_tokens": 0,
      "output_tokens": 1609771,
      "total_tokens": 412700214,
      "cost_usd": 187.240913,
      "cost_complete": true,
      "models": [
        { "model": "gpt-5.6-sol", "total_tokens": 298114660, "cost_usd": 154.902207 },
        { "model": "gpt-5.6-terra", "total_tokens": 114585554, "cost_usd": 32.338706 }
      ]
    },
    "limit_reached": false,
    "fetched_at": "2026-06-17T01:00:43+08:00"
  }
]
```

## Configuration

`~/.config/limitping/config.toml` (honors `$XDG_CONFIG_HOME`):

```toml
weekly_threshold = 0.99   # skip pinging when weekly usage >= this (0..1), until weekly reset
reset_buffer     = "10s"  # wait this long after a reset before pinging (ensures rollover)
notify           = true   # macOS notifications on ping/skip/failure
usage_display    = "used" # text status: "used" or "remaining"
align_start      = ""     # global RFC3339 anchor; applied to accounts that leave theirs empty
active_hours     = ""     # global local-time range; applied to accounts that leave theirs empty

# One table per login. Repeat the table for more accounts of the same kind.
[[claude]]
# name = "default"                          # optional while this kind has one entry
# credential_dir = "/home/you/.claude-work" # absolute; empty = the native ~/.claude login
enabled    = true
prompt     = "."
model      = "haiku"      # cheapest tier; triggering doesn't need a SOTA model
extra_args = []           # extra Claude CLI args; print/headless-only flags are ignored
align_start = ""          # optional RFC3339 anchor for the first window; empty = inherit global
active_hours = ""         # only ping inside e.g. "07:00-22:00" (local time); empty = inherit global
continue_prompt = "continue"  # message `continue` injects on 5h recovery; empty = "continue"
auto_redeem = false       # let watch/continue spend a reset card that is about to lapse

[[codex]]
# name = "default"
# credential_dir = "/home/you/.codex-work"  # empty = the native ~/.codex login
enabled          = true
prompt           = "ok"
model            = ""     # empty = pick the cheapest model your plan offers
reasoning_effort = "low"  # "minimal" is rejected when web_search/image_gen tools are enabled
extra_args       = []     # extra Codex CLI args; exec-only flags such as --json are ignored
align_start      = ""
active_hours     = ""     # only ping inside e.g. "07:00-22:00"; empty = inherit global
continue_prompt  = "continue"  # message `continue` injects on 5h recovery; empty = "continue"
auto_redeem      = false  # let watch/continue spend a reset credit that is about to lapse

[[opencode_go]]
# name = "default"
# credential_dir = ""     # must stay empty for now: explicit directories are disabled
enabled     = false        # opt-in: needs the opencode CLI signed in to a Go workspace
prompt      = "Do not perform any work. Reply with exactly: OK"
model       = "opencode-go/deepseek-v4.1-flash"  # any paid Go model starts a window
extra_args  = []           # extra `opencode run` args
align_start = ""
active_hours = "07:00-22:00"  # optional: only start windows in this local-time range (overrides global)
```

Top-level keys:

- **`weekly_threshold`** — when the weekly window is at/above this, `watch` stops
  pinging and waits for the weekly reset (unless usable credits exist). It
  re-reads usage every 30 minutes while waiting, so a reset card redeemed in
  the meantime resumes pinging; one redeemed with `limitping redeem` wakes it
  within a minute.
- **`reset_buffer`** — how long to wait after a window's reset time before
  pinging, so the window has definitely rolled over.
- **`usage_display`** — whether text `status` / `bg status` renders each window
  as used percentage or remaining percentage.
- **`align_start`** (global and per account) — pin the phase of your windows:
  set to a future RFC3339 time to delay the very first ping until then;
  afterwards windows chain automatically every ~5h. The top-level value is the
  fallback for every account that leaves its own `align_start` empty.
- **`active_hours`** (global and per account) — only start windows inside this
  local-time range, e.g. `"07:00-22:00"` (start inclusive, end exclusive).
  Outside it, `watch` / `bg` wait for the next start instead of pinging, so a
  17:00 window runs to 22:00 and the next ping happens at 07:00 the following
  morning. The top-level value is the fallback for every account that leaves
  its own `active_hours` empty; empty everywhere allows pings around the clock.
  Use the local timezone, e.g. `TZ=Asia/Ho_Chi_Minh`. `align_start` and
  `active_hours` can be combined.

### Accounts

Each `[[claude]]`, `[[codex]]` and `[[opencode_go]]` table is one login. A
single entry may omit `name`, which becomes `default` — so the sample above is
`claude:default`, `codex:default` and `opencode-go:default`. With two or more
entries of a kind, every entry needs a unique `name` and an absolute
`credential_dir`; names are lowercase letters, digits, `_` and `-`, start with
a letter or digit, and are at most 32 characters.

`credential_dir` is the login's own CLI directory, e.g. `~/.claude-work`
(Claude), `~/.codex-work` (Codex) or `~/.local/share/opencode-work` (OpenCode
Go's `XDG_DATA_HOME`). It must be unique per kind after cleaning: two entries
may not resolve to the same directory, and two accounts of a kind may not share
a credential or hook file through a symlink. A directory that does not exist
yet is accepted. Leave it empty on a single entry to use that kind's native
login (`~/.claude` / `~/.codex`; OpenCode Go's inherited data directory).

Every entry starts from its kind's built-in defaults, listed above: adding a
second Claude account does not copy settings from the first, and disabled
entries are still validated. Only the global `align_start` and `active_hours`
are inherited, by any account that leaves its own value empty; no other field
inherits from a sibling. An omitted `[[kind]]` table keeps the built-in single
entry (`claude` and `codex` enabled, `opencode_go` disabled).

To create the logins, point the CLI at the same directory at login time; the
three commands are under [Install](#install).

On macOS, leave `credential_dir` empty for a login made by plain `claude` /
`codex`: Claude's default Keychain item (`Claude Code-credentials`) belongs to
the native store. An explicit directory uses a Keychain service derived from
that path, and limitping never falls back to the default service for it; the
plaintext `.credentials.json` fallback is read only from the selected
directory. Changing `credential_dir` after logging in points limitping at a
different store, so log in there first.

### Account limits

- **OpenCode Go explicit directories are disabled for now.** Only the native
  singleton login works; selecting an account with a `credential_dir` fails
  with `<id>: explicit OpenCode Go credential directories are disabled until
  CLI login isolation is verified`.
- **Claude Code's `CLAUDE_CONFIG_DIR` does not isolate keyless Console
  sign-ins.** Anthropic keeps those credentials outside the config directory,
  so two such logins cannot be separated by `credential_dir`; keyless Console
  accounts are not supported for multi-account use.
- **Claude active-session detection requires hooks.** For every Claude account,
  `watch` learns about an in-flight turn only from that account's hooks. With no
  hooks installed it has no active-task signal and may ping while you work;
  Claude Code's own session list is not consulted.
- **Old single-login state is ignored.** Nudge and activity files from earlier
  releases are not read, renamed or deleted.
- **Keep each account on its subscription login.** Do not route a configured
  account to an API-key or alternate backend through `extra_args` or the CLI's
  settings: limitping assumes the account's subscription and will read the
  wrong usage or spend the wrong quota.
- **One account acts per command.** `continue` proxies exactly one account, and
  `redeem` spends at most one reset per run (see
  [Accounts and selectors](#accounts-and-selectors)).

### Migrating from a single-login config

The old `[claude]` / `[codex]` / `[opencode_go]` tables are rejected rather
than guessed at:

```
parsing <path>: [claude] is no longer supported; change it to [[claude]] and add name = "default" (set credential_dir if you used a custom CLI directory)
```

To migrate:

1. Stop every watcher: `limitping bg stop`, and Ctrl-C any foreground `watch`.
   A watcher left from the old release owns no account locks, so it will keep
   pinging alongside the new one.
2. Make each provider header an array: `[claude]` becomes `[[claude]]`, and so
   on. A single account may omit `name` (it becomes `default`) but the config
   is clearer with `name = "default"` written out.
3. If the login lived in a directory selected by `CLAUDE_CONFIG_DIR`,
   `CODEX_HOME` or `XDG_DATA_HOME`, set `credential_dir` to that exact path.
   Those environment variables are no longer read when limitping runs.
   (OpenCode Go cannot use an explicit directory yet; keep its singleton
   native login.)
4. Check the result with `limitping status`; each block is labelled with its
   new ID (`claude:default`, ...).
5. Reinstall hooks with `limitping hooks install`, which replaces the old
   bare-kind entries with per-account ones in each configured account.
6. Old `nudge/<kind>` and `activity/<kind>` state can be discarded: the new
   release ignores it.

Do **not** discard unresolved reset claims and redeem them again. The new
release reads `reset-claims/<kind>/acct-<name>/claims.json`; the old
`reset-claims/<kind>.json` is ignored, and redeeming without it can spend a
second reset. Keep `auto_redeem` and manual `limitping redeem` off until the
claim is reconciled, or — with every client that used that login stopped — move
`reset-claims/<kind>.json` to `reset-claims/<kind>/acct-<name>/claims.json` for
the same login only.

Renaming an account starts a new state namespace (activity, claims, nudge,
continue log, watch lock), so do it while nothing is in flight; an unresolved
claim does not follow the new name.

### Why a cheap model

Triggering a window doesn't depend on the model — **any** billable request starts
the 5h clock — so the ping uses each provider's cheapest model to eat the least of
your budget:

- **Claude → `haiku`**: also avoids the separate weekly Opus bucket.
- **Codex → empty, resolved per ping**: limitping reads the Codex CLI's own
  catalog (`~/.codex/models_cache.json`) and picks the cheapest model your plan
  offers — the budget tier OpenAI marks "Fast and affordable", never your
  working model, which is usually a far pricier tier. Because the choice is made
  at ping time it survives OpenAI retiring and adding models. Name a model to
  pin one instead; a pinned model that has since been retired is rejected with
  the current list rather than failing as an opaque server error at rollover.

Claude/Codex don't expose per-model prices at runtime (Anthropic's local
cost cache is empty; Codex's model cache has no price field), so the cheapest
model is a sensible default rather than a live price lookup. Override `model`
per account if you prefer.

### Active-session detection (hooks)

At a window reset, `watch` avoids pinging while you're actively working — that
turn would start the next window on its own. For **Claude**, this relies
entirely on **CLI hooks**: with none installed, limitping has no active-task
signal for that account and may ping mid-turn. **Codex** also falls back to its
own session log: a rollout under that account's `sessions/` directory written
in the last 10 minutes whose last `task_started` has no `task_complete` or
`turn_aborted` after it. `limitping` never guesses from the process list.

Hooks are per account. With no selector, `hooks install` / `uninstall` /
`status` act on every configured Claude and Codex account, disabled ones
included; a bare kind selects all accounts of that kind, and `kind:name`
selects one:

```sh
limitping hooks install              # every configured Claude/Codex account
limitping hooks install codex:work   # one account
limitping hooks install claude       # every Claude account
```

For each account, limitping's handlers are registered in that login's own
`settings.json` (Claude) or `hooks.json` (Codex) inside its `credential_dir` —
`~/.claude` / `~/.codex` for the native store. Your existing settings are
preserved, a `.bak` backup is written, and only limitping's own handlers are
replaced or removed. The hooks invoke the hidden `limitping hook <kind:name>`
command on `UserPromptSubmit` / `PreToolUse` / `PostToolUse` / `Stop` /
`SessionEnd`, plus the events that end a turn without `Stop` — Claude's
`StopFailure` (an API error such as a usage limit ended it) and Codex's
`Interrupt` — to record whether that account has a session mid-turn under
`~/.config/limitping/activity/<kind>/acct-<name>/`. `limitping upgrade`
re-registers them, so a release that relies on a new event picks it up. The
install script only runs its hook step when the native `~/.claude` / `~/.codex`
directory exists, but it then registers hooks for every configured account of
that kind; run `limitping hooks install` if you skipped that or added accounts
later.

```sh
limitping hooks status         # installed? current? (Codex) trusted?
```

`status` also flags hooks that another tool rewrote away or that predate the
current release.

> [!NOTE]
> Claude Code loads its hooks automatically — nothing to do there. **Codex**
> gates custom command hooks behind a one-time trust step: run `/hooks` inside
> Codex once for each Codex account to enable them (and again for hooks a newer
> release adds; `limitping hooks status` lists any Codex account that has not
> trusted them yet). Remove everything later with
> `limitping hooks uninstall` (also done automatically by `limitping
> uninstall`).

## Scheduled pings

Use `schedule` when you want **wall-clock pings** instead of reset-aligned
window chaining. It keeps running in the foreground and fires `ping` at the next
configured interval or daily local time:

```sh
limitping schedule codex --at 05:00
limitping schedule codex --at 05:00 --at 13:00 --at 21:00
limitping schedule --at 05:00,13:00,21:00
limitping schedule codex --every 5h --dry-run
```

You can combine `--every` and `--at`; whichever next occurrence comes first is
used. `--at` values are daily local times in `HH:MM` or `HH:MM:SS` form.

## Run `watch` in the background

`watch` runs in the foreground. To free your terminal, run it as a detached
background process with the built-in `bg` command:

```sh
limitping bg start          # start watch detached from the terminal
limitping bg status         # running? pid, uptime, log, usage, next ping (alias: limitping bg)
limitping bg logs -f        # follow the watcher's log (-n N for last N lines)
limitping bg stop           # stop it
```

`watch` defaults to low-power log output. Add `--live` if you want a foreground
heartbeat/status line. `bg start` takes the same optional selector and
`--dry-run` flag as `watch`, and background output is written to
`~/.config/limitping/bg.log` (honors `$XDG_CONFIG_HOME`). The process detaches
into its own session, so it survives the shell closing — but it does **not**
restart on reboot.

Watching is guarded per account, not by a single global lock: a foreground
`watch` and a `bg` watcher can run side by side as long as their selected
accounts do not overlap. A second watcher for the same account is refused with
that account's ID, the owner's PID and start time, and `--dry-run` takes the
same locks. The lock lives at `<config dir>/<kind>/acct-<name>/watch.lock`; it is
an OS lock that is never unlinked (the JSON inside is only a diagnostic), and a
selection takes every account's lock or none. `ping`, `schedule`, `continue` and
`redeem` take no watch lock.

`bg` itself is one managed job per config directory: `bg start` refuses while
another background watcher is running, so stop that one first. `bg.json` records
the resolved account IDs and each one's credential store. `bg status` reports
those recorded IDs; an account removed from the config is marked
`<id>: removed from config`, and an account whose `credential_dir` changed is
marked `<id>: credential store changed; restart background watch` (its usage
and next ping are skipped until then). A `bg.json` written by an older release
has only a selector: `bg status` shows that selector and the job can still be
stopped. `bg stop` waits up to 5 seconds for the process to exit, then reports
`background watch pid <pid> did not exit within 5s; state retained`.

For **start-at-login** on macOS, use a `launchd` agent instead. Create
`~/Library/LaunchAgents/com.limitping.watch.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.limitping.watch</string>
  <key>ProgramArguments</key>
  <array>
    <string>/ABSOLUTE/PATH/TO/limitping</string>
    <string>watch</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/tmp/limitping.log</string>
  <key>StandardErrorPath</key><string>/tmp/limitping.err</string>
</dict>
</plist>
```

```sh
launchctl load ~/Library/LaunchAgents/com.limitping.watch.plist
```

## Auto-continue a parked task

`watch` and `bg` keep your window chain warm, but they don't resume a task that
has already stalled at the 5h limit. `limitping continue <selector>` does: it
launches the provider's real interactive CLI through a PTY and passes your
terminal straight through, so you drive Codex / Claude Code exactly as usual.
In the background it polls usage and, the moment the 5h limit recovers after
being hit, types your continue message into the session so a long task resumes
itself instead of sitting parked until you come back. It needs exactly one
Claude or Codex account: a bare kind works only when that kind has a single
entry, otherwise name the account (`continue codex:work`); `all` is rejected.

```sh
limitping continue codex                       # drive Codex as usual; auto-resume on recovery
limitping continue codex:work --yolo           # flags after the selector pass through verbatim
limitping continue claude:default --dangerously-skip-permissions
```

- The resume message is the account's `continue_prompt` in config (default
  `"continue"`; set it to e.g. `"继续任务"`). Quit from inside the CLI to exit.
- It only injects on a genuine recovery edge: the 5h window was maxed (or the
  endpoint reported `limit_reached`, or the CLI printed a limit message) and has
  since clearly reset, and the weekly window isn't also exhausted (per
  `weekly_threshold`, credits included) — so it won't resume straight into the
  weekly wall.
- Recent Claude Code can resume a task itself once the limit resets ("Continue
  automatically at usage limit" in `/config`, on by default). `continue claude`
  defers to it: at recovery it waits up to 90 seconds for Claude Code to announce
  the resume or start the turn, and only types the message when it didn't — so
  the task is never continued twice, and older Claude Code still gets resumed.
  For an account with an explicit `credential_dir`, only those proxied
  resumed/declined signals are used; for the native store limitping may also
  ask `claude agents --json` and matches the exact child PID.
- A diagnostic timeline is written per account to
  `~/.config/limitping/continue/<kind>/acct-<name>/continue.log` (rotated to
  `continue.log.1` past 1 MB).
- Unix only for now (needs a PTY); on Windows the command reports that it's
  unsupported.

## Cost & caveats

- See [PRIVACY.md](PRIVACY.md) for local data handling and network behavior.
- See [SECURITY.md](SECURITY.md) for vulnerability reporting and credential
  handling notes.
- Triggering **consumes a little quota** (~one ping per 5h ≈ 33/week). The ping
  uses a minimal prompt and low reasoning, so the cost is tiny but non-zero.
- The **usage endpoints are unofficial** and could change; they're read-only and
  isolated per provider for easy patching.
- macOS-first: Keychain reads and notifications are macOS-only. Codex
  `auth.json` is cross-platform; Claude on Linux uses
  `~/.claude/.credentials.json`; notifications are a no-op off macOS.

## Layout

```
cmd/limitping            CLI entry
internal/config          TOML config (provider account arrays)
internal/usage           normalized usage model
internal/auth            Claude (Keychain) + Codex (auth.json) tokens
internal/provider        per-provider ReadUsage (endpoint) + Trigger (CLI)
internal/activity        hook-based active-session state (shared by the hook cmd + scheduler)
internal/pricing         pricing helpers for providers that expose token usage
internal/spend           today/week/month tokens/cost, read from the CLIs' local session transcripts
internal/scheduler       the watch engine (sleep-until-reset, weekly-respect, backoff)
internal/notify          macOS osascript notifications
internal/cli             cobra commands: status, ping, watch, schedule, continue, background, config, hooks, upgrade, uninstall, version
```

## Contributing

Issues and PRs are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) and
[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md). Before submitting:

```sh
gofmt -l .        # should print nothing
go build ./...
go vet ./...
go test ./...
```

Providers are isolated in `internal/provider` behind a small `Provider`
interface (`ReadUsage` + `Trigger`), so adding a new provider is mostly
self-contained provider code plus wiring in `internal/cli` and `internal/config`.

**Releasing** is one command — push a tag, and GitHub Actions runs GoReleaser to
build the cross-platform binaries and publish a Release:

```sh
git tag v0.10.0 && git push origin v0.10.0
```

Nothing else needs editing. The tag is the only place a version is written down:
the release build stamps it in via `-ldflags`, and any other build derives its
version from the module's build info, so there is no constant to bump and
nothing that can drift from the tag. A local `go build` reports
`dev+<revision>` and never offers to upgrade itself.

Release notes are generated from the commit log, so **commit subjects are the
release notes** — write them as a line a user would want to read. There is no
hand-maintained changelog to keep in sync; published notes live on the
[Releases](https://github.com/wavever/CCLimitPing/releases) page.

## License

[MIT](LICENSE) © wavever
