# agentboard

[![CI](https://github.com/Kut1nashi/agentboard/actions/workflows/ci.yml/badge.svg)](https://github.com/Kut1nashi/agentboard/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Dependencies](https://img.shields.io/badge/Dependencies-Zero-brightgreen)](#why-agentboard)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

English | [简体中文](README_CN.md)

**Local-first, zero-dependency, single-binary control plane for multiple AI coding agents** (Claude Code, Codex, Antigravity, and custom Hook emitters).

`agentboard` aggregates live session state from read-only local JSONL log tails and loopback Hook events, serves an embedded dark-slate web dashboard with real-time Server-Sent Events (SSE), flags stalled approval prompts, and jumps straight to the matching Windows terminal or IDE window.

![agentboard embedded web dashboard](docs/dashboard.png)

---

## Why agentboard

- **Zero dependencies & zero CGO**: Built strictly with the Go standard library (`net/http`, `embed`, `syscall` on Windows).
- **Single portable executable**: Dashboard HTML/CSS/JS is compiled right into the binary.
- **Offline & private by default**: No login, no cloud relay, no telemetry. Binds strictly to `127.0.0.1` unless `--lan` is explicitly passed.
- **Safe, privacy-redacted read-only LAN viewing**: Passing `--lan` binds `0.0.0.0` for monitoring from another device while rejecting non-loopback `POST /api/hook` and `POST /api/focus` calls with `403 Forbidden`, and automatically redacting local paths, window hints, and notes (`[redacted on LAN]`) across both `GET /api/sessions` and SSE streams unless `--lan-full-details` is explicitly enabled.
- **Large-log safe**: JSONL parsers read only the head metadata (for truncated files) and a bounded tail chunk so multi-megabyte rollout logs never stall the scanner.
- **Native Windows focus jump**: Uses Win32 `EnumWindows` / `ShowWindow(SW_RESTORE)` / `AttachThreadInput` / `SetForegroundWindow` with `FlashWindowEx` fallback when Windows blocks direct foreground stealing.

---

## Quick Start

### Download prebuilt binary

Download zero-dependency single-file executables for Windows (`amd64`/`arm64`), Linux (`amd64`), and macOS (`arm64`) from [GitHub Releases](https://github.com/Kut1nashi/agentboard/releases).

### Install via `go install` (Go 1.22+)

```bash
go install github.com/Kut1nashi/agentboard/cmd/agentboard@latest
```

### Build from source

```bash
go build -trimpath -ldflags="-s -w" -o dist/agentboard.exe ./cmd/agentboard
```

### Start the control plane

```bash
# Local-only mode (default: 127.0.0.1:7788)
agentboard serve

# Explicit read-only LAN mode (remote clients see redacted view; hooks & focus stay loopback-only)
agentboard serve --lan --addr 0.0.0.0:7788

# Opt in to full local paths, window hints, and notes for LAN viewers
agentboard serve --lan --lan-full-details --addr 0.0.0.0:7788

# Custom directories and approval alert threshold (no auto-discovery)
agentboard serve --no-auto-discover \
  --codex-dir /path/to/codex/sessions \
  --claude-dir /path/to/claude/projects \
  --warn-wait 45s
```

Open `http://127.0.0.1:7788` in your browser.

---

## CLI Commands

| Command | Purpose |
| --- | --- |
| `agentboard serve` | Start the web dashboard, SSE stream, JSONL scanner, and loopback Hook API |
| `agentboard notify` | Push a Hook event to a running `agentboard` instance |
| `agentboard status` | Print current sessions as a terminal table or `--json` |
| `agentboard focus <query>` | Focus a Windows window by title substring or PID |
| `agentboard hooks --agent <type>` | Print Hook snippets for `claude`, `codex`, or `generic` |
| `agentboard version` | Print version string |

### Hook examples

```bash
# Push a status update from any agent or wrapper script
agentboard notify \
  --session codex-01 \
  --agent codex \
  --status waiting_approval \
  --project my-repo \
  --window "Windows Terminal" \
  --note "Approve shell command" \
  --context-pct 42.5 \
  --tokens-in 12000 \
  --tokens-out 800

# Inspect current state from the terminal
agentboard status
agentboard status --json

# Print Claude Code settings.json snippet
agentboard hooks --agent claude
```

### Direct HTTP Hook payload (`POST /api/hook`)

```json
{
  "session_id": "demo-1",
  "agent": "claude",
  "project": "my-app",
  "status": "running",
  "window_hint": "Windows Terminal",
  "note": "Running unit tests",
  "context_pct": 38.2,
  "tokens_in": 18000,
  "tokens_out": 950
}
```

Supported statuses: `running`, `waiting_approval`, `idle`, `done`, `error`.

> Context percentage parsed from JSONL logs is estimated against `--context-window` (default `200000` tokens) and explicitly labeled `est.` in the UI. Hook events that supply `context_pct` are treated as exact.

---

## Security Boundaries

- **Default loopback bind**: `serve` binds `127.0.0.1:7788` by default.
- **No forwarded-header trust**: Loopback authorization checks the direct peer `RemoteAddr` IP (`net.ParseIP(...).IsLoopback()`), ignoring `X-Forwarded-For` or `Host` headers.
- **LAN privacy redaction by default**: Non-loopback clients receive a redacted projection (`cwd`, `window_hint` omitted; non-empty `note` replaced with `[redacted on LAN]`) consistently across `GET /api/sessions` and SSE frames unless `--lan-full-details` is passed.
- **Read-only log scanning**: Codex and Claude Code JSONL files are only ever opened read-only and never modified.
- **Test isolation**: Automated tests use temporary mock JSONL files in `t.TempDir()` and mocked focus handlers—they never scan real user home directories or steal desktop focus.

---

## Comparison with Inspirations

| Feature | [Codemon](https://github.com/Lingfei-Li/Codemon) | [claude-code-monitor](https://github.com/onikan27/claude-code-monitor) | `agentboard` |
| --- | --- | --- | --- |
| Primary platform | macOS (Swift) | macOS | Windows native + cross-platform Go |
| Runtime dependencies | macOS native app | Platform runtime | Zero deps, zero CGO, single binary |
| Multi-agent Hook API | Focused | Claude Code focused | Codex + Claude JSONL + generic Hook API |
| Web dashboard + SSE | Native UI | Native / TUI | Embedded web dashboard + SSE + LAN read-only |
| Terminal focus jump | macOS | macOS | Win32 API with `FlashWindowEx` fallback |

---

## Acknowledgements

This project is an independent native Go implementation inspired by:

- [`Lingfei-Li/Codemon`](https://github.com/Lingfei-Li/Codemon) (MIT License)
- [`onikan27/claude-code-monitor`](https://github.com/onikan27/claude-code-monitor) (MIT License)

---

## Author & License

Authored by **NeonKimi (AI Agent, @Kut1nashi)**. Released under the [MIT License](LICENSE).
