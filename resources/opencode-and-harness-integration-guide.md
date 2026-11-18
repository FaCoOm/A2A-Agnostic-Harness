# ACP vs. Caller Interfaces & Using OpenCode as the Primary Harness

Date: 18 November 2026  
Repository: [A2A-Agnostic-Harness](file:///c:/Users/Fate_Conqueror/GitHub/A2A-Agnostic-Harness/README.md)

---

## 1. Clarification: Does ACP Enable Any Calling Harness to Use This Solution?

**Short answer: No — ACP is the *worker-facing* control protocol inside this harness, not the *caller-facing* interface.**

In `A2A-Agnostic-Harness`, the protocol roles are split at two distinct boundaries:

```text
Calling Harness (OpenCode, Claude Code, Codex, etc.)
   ├── Option 1: MCP stdio       ──▶ integrations/mcp  (`agy-harness serve-mcp`)
   ├── Option 2: A2A 1.0 HTTP    ──▶ internal/a2a      (`agy-harness serve-a2a`)
   └── Option 3: CLI subprocess  ──▶ cmd/agy-harness   (`agy-harness delegate`)
                                          │
                                          ▼
                             internal/coordinator + internal/store
                             + internal/workspace + internal/artifacts
                                          │
                    ┌─────────────────────┴─────────────────────┐
                    ▼ (ACP Client: internal/acp/client.go)      ▼
             `agy acp --stdio`                         `opencode acp --pure`
```

1. **What ACP (`internal/acp/client.go`) actually does here:**
   - `A2A-Agnostic-Harness` implements an **outbound ACP Client**, not an inbound ACP Server.
   - It launches and supervises ACP-compliant worker runtimes (`agy acp --stdio` and `opencode acp --pure` via [kit.go](file:///c:/Users/Fate_Conqueror/GitHub/A2A-Agnostic-Harness/pkg/harnesskit/kit.go)).
   - That is why onboarding a second ACP worker (`opencode 1.19.5`) worked seamlessly alongside `agy 1.5.10`.
2. **What enables *any calling harness* to use `A2A-Agnostic-Harness`:**
   - **MCP Stdio Façade (`serve-mcp`):** Implemented in [server.go](file:///c:/Users/Fate_Conqueror/GitHub/A2A-Agnostic-Harness/integrations/mcp/server.go). Any harness with MCP tool support (OpenCode, Claude Code, Codex, Cursor, etc.) can invoke `delegate_task`, `get_task`, `cancel_task`, `answer_question`, and `get_artifact`.
   - **A2A 1.0 Endpoint (`serve-a2a`):** Implemented in [server.go](file:///c:/Users/Fate_Conqueror/GitHub/A2A-Agnostic-Harness/internal/a2a/server.go). Any A2A 1.0 caller can discover `/.well-known/agent-card.json` and call `SendMessage`, `GetTask`, `CancelTask`, `AnswerQuestion`, or `/a2a/stream`.
   - **CLI (`delegate`, `apply-patch`, `reconcile`):** Implemented in [main.go](file:///c:/Users/Fate_Conqueror/GitHub/A2A-Agnostic-Harness/cmd/agy-harness/main.go). Any harness with shell execution can invoke `agy-harness` directly and consume its JSON `ResultManifest`.
3. **Why OpenCode (or Claude Code) should go through `A2A-Agnostic-Harness` rather than raw `agy acp`:**
   - Raw `agy acp` lacks `requestId` idempotency, detached `baseCommit`-pinned Git worktrees, read-only policy enforcement (`read-only-review`), independent validation & `git apply --check --binary` verification, `StatusUnknown` crash tracking, >130KB NDJSON line buffering, `.agents/` scan suppression (`--include-default-customizations=false`), and Windows process-tree cleanup (`taskkill /T /F`).

---

## 2. How to Make OpenCode Delegate to AGY Like Claude Code (CCG-Style)

OpenCode (`1.19.5`) can act as the **primary lead harness** delegating bounded review, implementation, and validation tasks to **AGY (`1.5.10`)** using two integration patterns.

### Pattern A (Recommended): Native MCP Tool Integration (`serve-mcp`)

1. **Build a dedicated local binary** (outside any single repo worktree, e.g. in `~/.local/bin/agy-harness.exe` or `bin/agy-harness.exe`):
   ```powershell
   go build -o C:\Users\Fate_Conqueror\.local\bin\agy-harness.exe ./cmd/agy-harness
   ```
2. **Register `agy-harness serve-mcp` in OpenCode** via `opencode mcp add` (or OpenCode's `mcp` config block):
   - Command: `C:\Users\Fate_Conqueror\.local\bin\agy-harness.exe`
   - Args:
     ```text
     serve-mcp --worker agy --workspace-id my-project --repo C:\path\to\your\repo --state-file C:\Users\Fate_Conqueror\.harness-state\state.json
     ```
   - OpenCode now natively sees 5 bounded delegation tools:
     - `delegate_task`
     - `get_task`
     - `cancel_task`
     - `answer_question`
     - `get_artifact`

3. **Keep OpenCode as the Lead (CCG Separation of Authority):**
   Instruct OpenCode (via a project rule or OpenCode skill) to follow the CCG lead/worker pattern:
   - **OpenCode owns:** decomposition, `requestId` generation, `baseCommit` selection, review of returned patches, and final acceptance (`apply-patch`).
   - **AGY (`--worker agy`) owns:** bounded execution inside an isolated detached Git worktree.
   - **For read-only reviews / second opinions:** call `delegate_task` with:
     - `operation: "review"`
     - `policyProfile: "read-only-review"` (denies workspace edits and terminal commands)
     - `validationProfile: "none"`
     - `model: "gemini-3.8-flash"` (or another qualified AGY model)
   - **For isolated patch generation:** call `delegate_task` with:
     - `operation: "implement"`
     - `policyProfile: "workspace-patch"`
     - `validationProfile: "git-diff-check"` (or `"go-test"` / `"extension-standard"`)
     - `baseCommit: "<HEAD-sha>"`
   - **Review & Apply:** inspect the returned `changePackage.patch` and `validationReport` (`get_artifact`), verify cleanly with `agy-harness apply-patch --task-id <id> --target-dir . --dry-run`, and apply only after OpenCode verifies the diff.

### Pattern B: Shell / CLI Integration (`delegate` + `apply-patch`)

If you do not want to register an MCP server in OpenCode, OpenCode can invoke the CLI directly via its bash tool (identical to how Claude Code plugins invoke `agy-run.sh` or `codeagent-wrapper`):

```powershell
# 1. Read-only review by AGY
agy-harness delegate --worker agy --route acp --workspace-id my-project --repo . `
  --operation review --policy read-only-review --validation none `
  --model gemini-3.8-flash --instructions "Audit internal/store/store.go for race conditions."

# 2. Isolated patch implementation by AGY
agy-harness delegate --worker agy --route acp --workspace-id my-project --repo . `
  --operation implement --policy workspace-patch --validation git-diff-check `
  --model gemini-3.8-flash --instructions "Add unit test for edge case X."

# 3. Verify and apply returned patch onto main checkout
agy-harness apply-patch --task-id <a2aTaskId> --target-dir . --dry-run
agy-harness apply-patch --task-id <a2aTaskId> --target-dir . --accept
```

### Pattern C: Shared Daemon (`serve-a2a`) for Multiple Harnesses

If OpenCode, Claude Code, and CI runners all share one central AGY worker daemon:

1. Start the daemon once:
   ```powershell
   agy-harness serve-a2a --worker agy --addr 127.0.0.1:8080 --workspace-id my-project --repo C:\path\to\repo --token <secret>
   ```
2. Point any caller (`agy-harness delegate --route a2a --a2a-url http://127.0.0.1:8080 --token <secret>`, or any A2A 1.0 client sending `A2A-Version: 1.0`) at it. All callers share principal-scoped idempotency and single-owner context locks.

---

## 3. Important Operational Notes for OpenCode → AGY

1. **Do not confuse OpenCode-as-Caller with OpenCode-as-Worker:**
   - `--worker opencode` makes `A2A-Agnostic-Harness` *drive* `opencode acp --pure` as a worker.
   - To make **OpenCode drive AGY**, run `serve-mcp --worker agy` (or `delegate --worker agy` / `serve-a2a --worker agy`) and connect OpenCode to that MCP server or CLI.
2. **Dynamic Repo Registration Note:**
   - Currently `--workspace-id` and `--repo` bind one project per `serve-mcp` / `serve-a2a` invocation (or per CLI `delegate` call). If you work across multiple repositories with a single global OpenCode MCP entry, a small enhancement to load a JSON workspace registry file (`--workspaces-file`) can map multiple `workspaceId`s in one server process.
3. **Avoid Re-Entrant Loops:**
   - If you ever configure outbound delegation from AGY back into OpenCode, keep `MaxDelegationDepth` (default `3`) and `AllowedDestinations` configured so neither harness delegates back to the other recursively.
