# attend

`attend`is a tool for shaping the quality and direction of your attention while using the computer.

rules can be applied to domains, paths, and apps. Designed to be
driven by AI agents as well as humans.

## Status

v0.1. Single-user, macOS-only. Working: focus bundles, block, friction,
nudge, allow, recurring schedules, browser-side path-level enforcement,
/etc/hosts-based domain enforcement, app polling/quit for blocks, native-app friction
(SwiftUI overlay over the frontmost app, with daemon-side cooldowns), and
user-session app activation pokes for low-latency app friction.

## Components

- **`attend`** — CLI client (Go). Talks to the daemon over localhost HTTP.
  All output is JSON, all errors are structured.
- **`attendd`** — long-running daemon (Go). Owns the rule store; enforces
  via `/etc/hosts` and a macOS app-polling loop. Run as a root LaunchDaemon
  for system-wide effect.
- **Browser extension** — Chromium MV3 extension. Required for path-level
  rules and for enforcing block/friction at the page-load layer (which works
  even when Chrome's Secure DNS bypasses `/etc/hosts`).
- **`AttendFriction`** — minimal SwiftUI helper for native-app friction
  screens. Spawned by the daemon via `launchctl asuser` when a friction
  rule matches the frontmost native app; posts the result back to the daemon
  to set a cooldown.
- **`AttendWatch`** — user LaunchAgent that listens for macOS app activation
  notifications and pokes the daemon to enforce immediately.
- **`AttendMenu`** — minimal menu bar app for seeing the active focus and
  starting/stopping saved focuses.

## Install

Two flavors: user-level (no sudo, but `/etc/hosts` writes will fail) and
system-wide (LaunchDaemon as root, full enforcement).

```sh
# Build + install as a user LaunchAgent. /etc/hosts blocks will be no-ops.
./install/install.sh

# Build + install as a root LaunchDaemon. /etc/hosts writes work.
sudo ./install/install-system.sh
```

After install, load the browser extension at `chrome://extensions/` →
Developer mode → Load unpacked → select the `extension/` directory.

NOTE: When making changes to the unpacked extension, you must reload it
explicitly at `chrome://extensions` (click the reload button on the card).
A plain browser restart is not enough because Chrome caches the service
worker.

If your browser ships with DNS-over-HTTPS on (Chrome does), turn it off at
`chrome://settings/security` so `/etc/hosts` rules apply. Or rely on the
extension and skip the system-wide daemon entirely.

## Quick start

```sh
# Block, hard
attend block twitter.com
attend block app:Slack --schedule-json '{"tz":"America/Los_Angeles","windows":[{"days":["mon","tue","wed","thu","fri"],"start":"09:00","end":"17:00"}]}'

# Friction (default level: intent — type why you're opening this)
attend friction reddit.com --cooldown 10m

# Focus bundle
attend focus create Writing
attend focus add Writing block app:Slack
attend focus add Writing friction reddit.com --cooldown 30m
attend focus start Writing --for 90m

# Nudge
attend nudge youtube.com --message "is this the move?"

# Carve-out: block reddit, allow one subreddit through the browser
attend block reddit.com
attend allow reddit.com/r/LocalLLaMA

# One-shot
attend block youtube.com --for 2h

# Pause everything for a meeting
attend pause --for 1h
attend resume

# Always check state first (especially from agents)
attend status
attend ls
attend rm <id>
```

## Page RPC

Inspect and control live browser tabs via the browser extension:

```sh
# List open tabs
attend page tabs

# Open a URL in a new tab (optionally in background)
attend page open --url https://example.com --background

# Open in a new unfocused window (for pages requiring visibility, e.g. tweet details)
attend page open --url https://example.com --window

# Open in a new window, bringing it to front after load completes
attend page open --url https://example.com --window --focus

# Bring an existing tab and its window to front
attend page focus --tab-id 42

# Unfocus the window enclosing a tab (macOS may treat as no-op if no other window claims focus)
attend page unfocus --tab-id 42

# Navigate an existing tab
attend page open --url https://example.com --tab-id 42

# Scroll a tab (by pixels or to bottom)
attend page scroll --tab-id 42 --by 1200
attend page scroll --tab-id 42 --to-bottom

# Close a tab
attend page close --tab-id 42

# Open a URL in a background tab and capture matching network response bodies
attend page capture --url https://x.com/user/status/123 --match TweetDetail

# List buffered network captures for a tab
attend page captures --tab-id 42

# Dump page outerHTML to a temp file
attend page dump --tab-id 42

# Execute JavaScript in a tab
attend page exec --tab-id 42 --js 'document.title'
```

## Architecture

```
attend (CLI) ──HTTP──► attendd ──┬──► /etc/hosts        (domain blocks)
                                 ├──► osascript quit    (app blocks)
                                 ├──► AttendFriction    (app friction)
                                 └──► state file        (rules + settings)
                                          ▲
                                          │
                              AttendMenu starts/stops focuses,
                              displays remaining time
                                          │
                              active focuses expand into effective rules
                                          │
                              AttendWatch posts /v1/enforce on app activation
                                          │
                              browser extension polls /v1/status,
                              renders block / friction overlays at
                              document_start time
```

Rule precedence: `allow > block > friction > nudge`. When a path-allow rule
falls under a domain block, the daemon drops the domain from `/etc/hosts`
so the browser can load the page and enforce the carve-out itself.

## Limitations

- macOS only. The daemon assumes `/etc/hosts`, `osascript`, and `launchd`.
- Only Chromium-family browsers tested. Firefox manifest would need a
  separate build.
- No HTTPS interception, so path-level rules require the browser extension.
  System-wide path-level blocking would require a local proxy with a
  trusted CA, which is intentionally out of scope.
- Block rules on `domain:reddit.com` cover `www.reddit.com` (subdomain),
  but `/etc/hosts` only sinkholes the bare host. Apps that hit
  `www.reddit.com` directly are not affected by a `reddit.com` rule.

## Development

See `CLAUDE.md` for layout, build/test, and hot-reload workflow. The
`SKILL.md` file is the agent-facing usage guide; symlink it into
`~/.claude/skills/attend/SKILL.md` (or your IDE's equivalent) to make it
discoverable.

## License

MIT. See `LICENSE`.
