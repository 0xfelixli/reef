# reef

**A single-binary local AI gateway, failover router, WebUI & 5-tab interactive TUI for coding agents.**

Designed as a companion to `manta`: `manta` manages your network proxy layer, while `reef` manages all your local AI agents' model routing, failover, token observability, and cost control.

## Highlights

- **Single Go Binary, Zero External Dependencies**: Built-in HTTP gateway (`127.0.0.1:8317`), pure-Go SQLite metrics store (`~/.config/reef/reef.db`), local Admin API + SSE stream, embedded **WebUI** (`127.0.0.1:8318`), and 5-tab **Bubble Tea TUI**.
- **Multi-Protocol & Cross-Protocol Translation**:
  - Exposes `/v1/messages` (Anthropic), `/v1/chat/completions` & `/v1/responses` (OpenAI), `/v1beta/models/*` (Gemini), and `/v1/models`.
  - Bidirectional **Anthropic Messages ↔ OpenAI Chat Completions** translation (including SSE streaming & tool calls).
- **Provider Pooling & Automatic Failover**:
  - Curated preset gallery + live `Test & Fetch` model discovery with multi-keyword search.
  - Per-model aliases with collision checks: set them in the WebUI/TUI provider form or with `reef provider alias <id> <upstream> <alias>`. An alias is the full public name (`Axx`); `providerID/Axx` still pins one provider.
  - Exponential-backoff cooldown on `429` / `402` / `5xx` / timeouts with instant pre-TTFT failover (never penalizes client-cancelled requests).
  - Native upstream proxy support (1-click toggle for `manta` at `http://127.0.0.1:7890`).
- **One-Click Agent Sync (with Automatic Backup & Restore)**:
  - **Codex CLI** (`~/.codex/config.toml`)
  - **Pi Agent** (`~/.pi/agent/models.json` & `settings.json`)
  - **Claude Code** (`~/.claude/settings.json`)
  - Plus shell export helper: `eval "$(reef env claude|codex|pi|opencode|gemini)"`.
- **Request-Level Observability Without the UI**:
  - `reef traffic` reads the local SQLite store directly (no daemon needed) with `--agent`, `--provider`, `--model`, `--errors`, and `--since today|90m|24h|7d|2026-12-01`.
  - `--json` emits full records for scripts; `--follow` tails new requests live over the admin SSE stream.

## Install

### Homebrew (macOS)

```bash
brew install 0xfelixli/tap/reef
```

### From Source

```bash
go build -o reef ./cmd/reef
mkdir -p ~/.local/bin && cp reef ~/.local/bin/reef
```

## Quick Start

```bash
reef init             # Initialize ~/.config/reef/config.yaml
reef up               # Start background gateway (:8317) & WebUI (:8318)
reef web              # Open embedded WebUI (Light / Dark)
reef tui              # Open 5-tab terminal dashboard
reef sync codex       # Sync gateway & model to Codex CLI
reef sync pi          # Sync gateway & models to Pi Agent
reef provider alias relay Axxx Axx  # Expose upstream model Axxx as Axx
reef traffic --errors --since 24h   # Inspect recent requests (works offline)
reef traffic --follow # Tail live requests from the running daemon
reef doctor           # Diagnose gateway, proxy, providers & agents
reef restart          # Cleanly restart daemon
reef down             # Stop daemon
```
