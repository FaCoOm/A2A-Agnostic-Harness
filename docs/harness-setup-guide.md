# Multi-Harness Setup & Integration Guide

This guide explains how agents and operators in external harnesses (**OpenCode**, **Claude Code**, **OpenAI Codex CLI**, **Cursor**, **Antigravity**, A2A 1.0 clients, and shell/CI runners) provision, qualify, connect to, and verify `A2A-Agnostic-Harness`.

---

## 1. Architecture & Protocol Boundaries

`A2A-Agnostic-Harness` separates **caller-facing protocols** from the **worker-facing control protocol**:

```text
External Calling Harness (OpenCode, Claude Code, Codex, Cursor, Antigravity, CI)
  ├── MCP Stdio Façade   ──▶ `agy-harness serve-mcp`  (integrations/mcp/server.go)
  ├── A2A 1.0 HTTP + SSE ──▶ `agy-harness serve-a2a`  (internal/a2a/server.go)
  └── CLI Subprocess     ──▶ `agy-harness delegate`   (cmd/agy-harness/main.go)
                                    │
                                    ▼
                        Coordinator + Store + Workspace + Artifacts
                                    │
              ┌─────────────────────┴─────────────────────┐
              ▼ (Outbound ACP Client: internal/acp)       ▼
      `agy acp --stdio`                         `opencode acp --pure`
```

Key architectural facts for external harnesses:

1. **ACP is outbound (harness → worker), not inbound (caller → harness).** External harnesses do **not** speak ACP to `A2A-Agnostic-Harness`. Connect via **MCP stdio (`serve-mcp`)**, **A2A 1.0 HTTP/JSON-RPC + SSE (`serve-a2a`)**, or the **CLI (`delegate`)**.
2. **Do not confuse caller harness with `--worker`.**
   - `--worker agy` makes `A2A-Agnostic-Harness` spawn and supervise `agy acp --stdio`.
   - `--worker opencode` makes `A2A-Agnostic-Harness` spawn and supervise `opencode acp --pure`.
   - For example, to make **OpenCode** delegate work to **AGY**, register `agy-harness serve-mcp --worker agy` inside OpenCode.
3. **Why use `A2A-Agnostic-Harness` instead of raw `agy` or `opencode` CLI calls:**
   - Principal-scoped `requestId` idempotency with canonical SHA-256 payload hashing.
   - Single-owner `contextId` locking and detached Git worktrees pinned to `baseCommit`.
   - Runtime policy mediation (`read-only-review`, `workspace-patch`, `extension-standard`) rather than prompt-only advice.
   - Binary-safe `ChangePackage` diffs, `git apply --check --binary` verification, and pre-approved validation profiles.
   - 16 MB NDJSON reader (handles `agy`'s >130 KB `available_commands_update`), `--include-default-customizations=false` startup optimization, `StatusUnknown` crash tracking, and Windows `taskkill /T /F` process-tree teardown.

---

## 2. Prerequisites & Provisioning

### 2.1 Host Toolchain & Worker Runtimes

Verify these prerequisites on the host machine before building:

| Requirement | Verified Minimum | Purpose |
|---|---|---|
| **Go** | `1.26+` | Builds `agy-harness` (`go.mod` specifies `go 1.26`) |
| **Git** | `2.x+` | Detached worktrees, `baseCommit` verification, `git diff --binary`, `git apply` |
| **Worker CLI (at least one)** | `agy` (`1.5.10+`) and/or `opencode` (`1.19.5+`) | ACP worker runtime on `PATH` (or passed via `qualify --binary`) |
| **Target Git Repository** | Initialized repo with `>= 1` commit | Worktree allocation requires a valid `HEAD` or explicit `baseCommit` SHA |

### 2.2 Credential & Policy Separation

Per [profiles/agy/default-profile.json](../profiles/agy/default-profile.json):

- Keep caller Bearer tokens (`serve-a2a --token`) completely independent from AGY provider credentials.
- For **multi-caller or automated orchestration**, configure AGY with enterprise/API credentials (`gemini-api-key`, `oauth-business`, or `agent-platform`).
- Restrict `oauth-personal` to **local single-owner qualification** only; review [Google's Antigravity FAQ](https://antigravity.google/docs/faq/) before running automated third-party orchestration on consumer accounts.

### 2.3 Build a Durable Standalone Binary

Build `agy-harness` into a fixed location outside any Git repository worktree so branch switches or worktree cleanups never interrupt running MCP or A2A servers.

**Windows (PowerShell):**

```powershell
New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\.local\bin" | Out-Null
go build -o "$env:USERPROFILE\.local\bin\agy-harness.exe" ./cmd/agy-harness
```

**macOS / Linux (bash/zsh):**

```bash
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/agy-harness" ./cmd/agy-harness
```

Add `~/.local/bin` to your `PATH` (or reference the full path in your harness config).

### 2.4 Qualify Live Workers & Run `doctor`

Run `doctor` to verify `go`, `git`, worker binaries, target repo `HEAD`, `.gitignore` hygiene, and state store integrity, then run `qualify` against each worker runtime you intend to use:

```powershell
# Preflight environment & governance check (add --qualify to also run live ACP handshakes)
agy-harness doctor --repo <TARGET_REPO> --state-file <STATE_FILE> --format table

# Qualify Google Antigravity CLI and OpenCode CLI
agy-harness qualify --worker agy --cwd ./docs
agy-harness qualify --worker opencode --cwd ./docs
```

A healthy `qualify` run returns JSON containing `protocolVersion: 1`, `agentInfo`, `authMethods`, `sessionId`, `availableModelsCount`, `currentModelId`, and `availableModes`. If a worker binary is not on `PATH`, pass `--binary /path/to/binary`.

You can also generate ready-to-use harness configs directly via `agy-harness setup`:

```powershell
# Print resolved config for opencode | claude | codex | cursor | a2a (pass --write for opencode/claude/cursor)
agy-harness setup --harness opencode --worker agy --workspace-id <WORKSPACE_ID> --repo <TARGET_REPO> --state-file <STATE_FILE>
```

---

## 3. Target Repository & State Directory Hygiene

Before wiring `agy-harness` to a target repository, note three important runtime behaviors from [cmd/agy-harness/main.go](../cmd/agy-harness/main.go):

1. **`.worktrees/` is created relative to the `agy-harness` process working directory.**
   - `buildCoordinator` initializes `workspace.NewManager(reg, ".worktrees")`.
   - Either ensure `.worktrees/` and `.harness-state/` are in the target repo's `.gitignore`, **or** run `agy-harness` with its working directory (`cwd`) set to a dedicated harness state directory (e.g., `~/.harness-runtime/<project>/`) while passing `--repo /abs/path/to/target-repo` and `--state-file /abs/path/to/state.json`.
2. **One workspace binding per `serve-mcp` / `serve-a2a` process.**
   - `--workspace-id` (default `default`) and `--repo` (default `.`) register a single repository per server instance.
   - If your harness switches between multiple repositories, either register one named MCP entry per project (e.g., `agy-harness-api`, `agy-harness-web`), put a project-local `.mcp.json` / `opencode.json` inside each repo, or invoke `agy-harness delegate --workspace-id <id> --repo <path>` via CLI.
3. **Always share the same `--state-file` between delegation and follow-up commands.**
   - `apply-patch`, `reconcile`, and `snapshot` read from `--state-file` (default `.harness-state/state.json`).
   - Pass an explicit absolute `--state-file` path in `serve-mcp` / `serve-a2a` so CLI recovery commands (`apply-patch`, `reconcile`) always inspect the exact same state store.

---

## 4. Choosing an Integration Interface

| Criterion | MCP Stdio (`serve-mcp`) | A2A 1.0 HTTP + SSE (`serve-a2a`) | Direct CLI (`delegate`) |
|---|---|---|---|
| **Best for** | Local IDE/CLI harnesses with native MCP support | Shared multi-harness daemon, remote callers, async approvals, SSE streaming | Shell-only agents, CI pipelines, one-off scripts |
| **Exposed operations** | `delegate_task`, `get_task`, `cancel_task`, `answer_question`, `get_artifact` | `/.well-known/agent-card.json`, `POST /a2a` (`SendMessage`, `GetTask`, `CancelTask`, `AnswerQuestion`), `GET /a2a/stream` | `qualify`, `delegate`, `reconcile`, `apply-patch`, `snapshot` |
| **Route note** | Uses Direct ACP (`route: "acp"`). Do **not** pass `route: "a2a"` to `serve-mcp` (`a2aClient` is not wired in `serve-mcp`). | Serves A2A `1.0` externally and drives ACP workers internally. Supports `configuration.blocking: false` for interactive approvals. | Supports `--route acp` or `--route a2a` (with `--a2a-url`). |
| **Auth** | Local OS process stdio isolation | `A2A-Version: 1.0` header + optional `Authorization: Bearer <token>` | Local OS user permissions |

---

## 5. Harness-Specific Setup Recipes

Replace `<BIN_PATH>`, `<TARGET_REPO>`, `<WORKSPACE_ID>`, and `<STATE_FILE>` with your environment's absolute paths (forward slashes or escaped backslashes in JSON/TOML on Windows).

### 5.1 OpenCode (`opencode`)

Configure OpenCode to act as the **lead harness** delegating bounded work to **AGY** (`--worker agy`) via OpenCode's local MCP config (`opencode.json` in the project root or `~/.config/opencode/opencode.json`):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "agy-harness": {
      "type": "local",
      "command": [
        "C:/Users/<USER>/.local/bin/agy-harness.exe",
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ],
      "enabled": true
    }
  }
}
```

Or add interactively via `opencode mcp add` using the same command and arguments.

> **Important:** To make OpenCode delegate to AGY, use `--worker agy`. Passing `--worker opencode` makes `agy-harness` launch `opencode acp --pure` as the worker instead.

### 5.2 Claude Code

Add a project-scoped `.mcp.json` at the repository root (or register globally via `claude mcp add`):

**Option A — `.mcp.json`:**

```json
{
  "mcpServers": {
    "agy-harness": {
      "command": "agy-harness",
      "args": [
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ]
    }
  }
}
```

**Option B — CLI registration (`claude mcp add`):**

```bash
claude mcp add --transport stdio agy-harness -- \
  agy-harness serve-mcp --worker agy --workspace-id <WORKSPACE_ID> --repo <TARGET_REPO> --state-file <STATE_FILE>
```

You can register a second server entry (for example `opencode-harness` with `--worker opencode`) if you want Claude Code to delegate to both AGY and OpenCode workers.

### 5.3 OpenAI Codex CLI

Register the MCP server in `~/.codex/config.toml` (or `.codex/config.toml` in a trusted project):

```toml
[mcp_servers.agy-harness]
command = "agy-harness"
args = [
  "serve-mcp",
  "--worker", "agy",
  "--workspace-id", "<WORKSPACE_ID>",
  "--repo", "<TARGET_REPO>",
  "--state-file", "<STATE_FILE>"
]
```

On Windows, prefer the full executable path (e.g., `"C:/Users/<USER>/.local/bin/agy-harness.exe"`) if `~/.local/bin` is not in the system `PATH`.

### 5.4 Cursor, Windsurf, Antigravity & Generic `mcpServers` Harnesses

Most desktop/IDE MCP hosts accept the standard `mcpServers` JSON schema (`.cursor/mcp.json`, Windsurf `mcp_config.json`, or Antigravity MCP config):

```json
{
  "mcpServers": {
    "agy-harness": {
      "command": "agy-harness",
      "args": [
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ]
    }
  }
}
```

### 5.5 A2A 1.0 HTTP + SSE Shared Daemon (Multi-Harness / Networked)

Use `serve-a2a` when multiple harnesses or CI runners share one worker pool, when callers speak A2A `1.0`, or when you need asynchronous `input-required` approval prompts and SSE streaming.

1. **Start the server:**

   ```powershell
   agy-harness serve-a2a `
     --worker agy `
     --addr 127.0.0.1:8080 `
     --workspace-id <WORKSPACE_ID> `
     --repo <TARGET_REPO> `
     --token "<STRONG_BEARER_SECRET>" `
     --state-file <STATE_FILE>
   ```

2. **Discover the Agent Card:**

   ```bash
   curl -s http://127.0.0.1:8080/.well-known/agent-card.json
   ```

3. **Submit a `SendMessage` request:**
   Every request to `/a2a` and `/a2a/stream` **must** include `A2A-Version: 1.0` and (when `--token` is configured) `Authorization: Bearer <token>`.

   ```json
   {
     "jsonrpc": "2.0",
     "id": 1,
     "method": "SendMessage",
     "params": {
       "message": {
         "role": "user",
         "parts": [
           {
             "kind": "data",
             "data": {
               "schemaVersion": "development.delegation.v1",
               "requestId": "req-review-001",
               "operation": "review",
               "workspace": {
                 "id": "<WORKSPACE_ID>"
               },
               "instructions": "Review internal/store/store.go for concurrency edge cases.",
               "policyProfile": "read-only-review",
               "validationProfile": "none",
               "deliverables": ["summary", "result-manifest"]
             }
           }
         ]
       },
       "configuration": {
         "blocking": true
       }
     }
   }
   ```

4. **Stream progress (optional, for non-blocking `blocking: false` tasks):**

   ```bash
   curl -N -H "A2A-Version: 1.0" -H "Authorization: Bearer <token>" \
     "http://127.0.0.1:8080/a2a/stream?taskId=<a2aTaskId>"
   ```

5. **Call via CLI A2A client from another shell harness:**

   ```powershell
   agy-harness delegate `
     --route a2a `
     --a2a-url http://127.0.0.1:8080 `
     --token "<STRONG_BEARER_SECRET>" `
     --workspace-id <WORKSPACE_ID> `
     --repo <TARGET_REPO> `
     --operation review `
     --policy read-only-review `
     --validation none `
     --instructions "Summarize docs/compatibility.md"
   ```

---

## 6. Installing Bundled Harness Skills

This repository ships two self-contained, host-portable skills in `skills/`:

- [skills/agy-harness-setup/SKILL.md](../skills/agy-harness-setup/SKILL.md) — teaches an external harness agent how to provision, qualify, register, and troubleshoot `agy-harness`.
- [skills/agy-harness-delegation/SKILL.md](../skills/agy-harness-delegation/SKILL.md) — teaches an external harness agent the CCG lead/worker delegation contract, `policyProfile`/`validationProfile` matrix, `input-required`/`unknown` recovery, and the `apply-patch --dry-run` acceptance gate.

Install both skills into your calling harness's skill directory:

**Windows (PowerShell):**

```powershell
# Cross-runtime alias (Codex CLI, Gemini CLI, Copilot CLI)
$dest = "$env:USERPROFILE\.agents\skills"
New-Item -ItemType Directory -Force -Path $dest | Out-Null
Copy-Item -Recurse -Force ".\skills\agy-harness-setup", ".\skills\agy-harness-delegation" $dest

# Claude Code (also copy to ~/.claude/skills)
$claudeDest = "$env:USERPROFILE\.claude\skills"
New-Item -ItemType Directory -Force -Path $claudeDest | Out-Null
Copy-Item -Recurse -Force ".\skills\agy-harness-setup", ".\skills\agy-harness-delegation" $claudeDest

# OpenCode (also copy to ~/.config/opencode/skills)
$ocDest = "$env:USERPROFILE\.config\opencode\skills"
New-Item -ItemType Directory -Force -Path $ocDest | Out-Null
Copy-Item -Recurse -Force ".\skills\agy-harness-setup", ".\skills\agy-harness-delegation" $ocDest
```

**macOS / Linux (bash/zsh):**

```bash
# Cross-runtime alias (Codex CLI, Gemini CLI, Copilot CLI)
mkdir -p "$HOME/.agents/skills"
cp -R ./skills/agy-harness-setup ./skills/agy-harness-delegation "$HOME/.agents/skills/"

# Claude Code
mkdir -p "$HOME/.claude/skills"
cp -R ./skills/agy-harness-setup ./skills/agy-harness-delegation "$HOME/.claude/skills/"

# OpenCode
mkdir -p "$HOME/.config/opencode/skills"
cp -R ./skills/agy-harness-setup ./skills/agy-harness-delegation "$HOME/.config/opencode/skills/"
```

> **Note:** Do not expect `.agents/` inside this repository to stay clean in git — `.agents/` is gitignored locally, and `agy` runs with `--include-default-customizations=false` by default to avoid slow `.agents/` scans. Always install skills into your **calling** harness's configured skill root.

---

## 7. End-to-End Smoke Verification

After connecting your harness, run these four checks in order:

1. **Read-only review:** Call `delegate_task` (or `agy-harness delegate`) with `operation: "review"`, `policyProfile: "read-only-review"`, `validationProfile: "none"`, and confirm `executionStatus == "completed"`.
2. **Isolated patch generation:** Pick a disposable branch/test task, pass `operation: "implement"`, `policyProfile: "workspace-patch"`, `validationProfile: "git-diff-check"`, and `baseCommit: "<HEAD_SHA>"`. Verify the main checkout remains unmodified (`git status` clean) and `validationStatus == "passed"`.
3. **Patch dry-run & apply:** Inspect `changePackage.patch` via `get_artifact`, then run:
   ```powershell
   agy-harness apply-patch --task-id <a2aTaskId> --target-dir <TARGET_REPO> --dry-run --state-file <STATE_FILE>
   agy-harness apply-patch --task-id <a2aTaskId> --target-dir <TARGET_REPO> --accept --state-file <STATE_FILE>
   ```
4. **Backup snapshot:** Verify state snapshot round-trip:
   ```powershell
   agy-harness snapshot --action create --snapshot-file <BACKUP_PATH> --state-file <STATE_FILE>
   ```

---

## 8. Troubleshooting

| Symptom / Error | Cause | Fix |
|---|---|---|
| `agy` `session/new` stalls >6s or times out | `--include-customizations` enabled on a repo with 150+ files in `.agents/` | Omit `--include-customizations` (defaults to `false`). |
| `"operation 'implement' cannot run under 'read-only-review' policyProfile"` | Validation rule in `contracts/types.go` | Use `policyProfile: "workspace-patch"` or `"extension-standard"` for `implement`. |
| `"a2a route selected but no A2A client endpoint is configured"` | Passed `route: "a2a"` to `serve-mcp`'s `delegate_task` | Omit `route` or pass `route: "acp"` when calling `serve-mcp`, or call `serve-a2a` directly. |
| `"requestId reused with different payload"` (`ErrPayloadMismatch`) | Same `requestId` reused with changed instructions, model, or options | Generate a fresh `requestId` for every distinct request. |
| `"cross-route dispatch blocked..."` (`ErrRouteConflict`) | Retried an active or `unknown` task on the alternate route or same `requestId` | Verify the worker stopped, run `agy-harness reconcile --task-id <id> --status cancelled --state-file <file>`, then submit a new `requestId`. |
| `"execution context already has an active workspace owner"` (`ErrContextBusy`) | Two concurrent tasks shared the same `contextId` | Omit `contextId` for independent parallel tasks or serialize tasks within a `contextId`. |
| `"baseCommit could not be verified in repository"` (`ErrInvalidCommit`) | Target `--repo` has no commits yet or bad SHA | Ensure the target repository has an initial commit (`git rev-parse HEAD` succeeds). |
| `apply-patch` says task not found | `apply-patch` read a different `--state-file` than `serve-mcp` / `serve-a2a` | Pass the exact same `--state-file` path to both commands. |
| Windows worker launch fails with `%1 is not a valid Win32 application` | Invoking raw `.cmd` wrapper directly | Use `agy-harness` (`pkg/harnesskit.ResolveOSCommand` wraps `.cmd`/`.bat` via `cmd.exe /c`). |
