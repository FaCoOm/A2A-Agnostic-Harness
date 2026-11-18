---
name: agy-harness-setup
description: Use when installing, building, qualifying, registering, or troubleshooting A2A-Agnostic-Harness from an external agent harness such as OpenCode, Claude Code, Codex, Cursor, or an A2A 1.0 client
---

# A2A-Agnostic-Harness Setup

## Overview

`A2A-Agnostic-Harness` bridges a calling agent harness to supervised ACP workers (`agy` or `opencode`) behind MCP stdio (`serve-mcp`), A2A 1.0 HTTP/SSE (`serve-a2a`), or CLI (`delegate`). ACP is the **outbound worker protocol**; external harnesses connect through MCP, A2A 1.0, or CLI.

## Setup Checklist

1. **Verify prerequisites**: `go` (`1.26+`), `git`, at least one worker CLI (`agy` or `opencode`), and a target Git repo with `>= 1` commit (`HEAD` must resolve).
2. **Build a standalone binary** outside any repo worktree so branch switches do not disrupt running servers:
   ```bash
   go build -o "$HOME/.local/bin/agy-harness" ./cmd/agy-harness
   ```
   On Windows PowerShell, build to `"$env:USERPROFILE\.local\bin\agy-harness.exe"`.
3. **Verify environment & qualify target worker(s)** before registering:
   ```bash
   agy-harness doctor --repo <TARGET_REPO> --state-file <STATE_FILE> --format table
   agy-harness qualify --worker agy --cwd ./docs
   agy-harness qualify --worker opencode --cwd ./docs
   ```
4. **Generate or write client config** using `setup`:
   ```bash
   agy-harness setup --harness opencode --worker agy --repo <TARGET_REPO> --state-file <STATE_FILE>
   ```
   Supported `--harness` targets: `opencode`, `claude`, `codex`, `cursor`, `a2a` (add `--write` for `opencode.json`, `.mcp.json`, or `.cursor/mcp.json`).
   - **MCP stdio (`serve-mcp`)** — local IDE/CLI harnesses (`delegate_task`, `get_task`, `cancel_task`, `answer_question`, `get_artifact`).
   - **A2A 1.0 HTTP/SSE (`serve-a2a`)** — shared multi-harness daemon, async `blocking: false` approvals, or networked callers.
   - **CLI (`delegate`)** — shell-only agents and CI scripts.
5. **Align `--state-file` and `.worktrees/` hygiene**:
   - `agy-harness` creates `.worktrees/` relative to the process `cwd` and persists state to `--state-file` (default `.harness-state/state.json`).
   - Add `.worktrees/` and `.harness-state/` to the target repo's `.gitignore`, or launch the server from a dedicated runtime directory with an explicit absolute `--state-file`.
   - Pass the exact same `--state-file` to `apply-patch`, `reconcile`, and `snapshot`.

For ready-to-use client configurations (OpenCode, Claude Code, Codex, Cursor, A2A 1.0), read `references/harness-configs.md`.

## Critical Rules

- **Do not confuse caller and `--worker`**: `--worker agy` delegates *to* `agy acp --stdio`; `--worker opencode` delegates *to* `opencode acp --pure`. OpenCode calling AGY uses `--worker agy`.
- **Do not pass `--include-customizations` unless required**: default `false` prevents `agy` from stalling >6s scanning `.agents/` files.
- **One repository per `serve-mcp` / `serve-a2a` instance**: register separate named server entries (e.g., `agy-harness-api`, `agy-harness-web`) for multiple repos.
- **Separate credentials**: keep A2A `--token` secrets separate from provider auth; use `gemini-api-key`, `oauth-business`, or `agent-platform` for automated orchestration (`oauth-personal` is for local single-owner qualification only).

## Troubleshooting

| Error / Symptom | Fix |
|---|---|
| `session/new` stalls >6s | Omit `--include-customizations` so `agy` skips `.agents/` scan. |
| `baseCommit could not be verified` | Initialize target Git repo with at least one commit (`git rev-parse HEAD`). |
| `apply-patch` reports task not found | Pass the exact `--state-file` used by `serve-mcp`, `serve-a2a`, or `delegate`. |
| Windows `.cmd` launch error | Invoke via `agy-harness`; `harnesskit.ResolveOSCommand` wraps `.cmd`/`.bat` via `cmd.exe /c`. |
