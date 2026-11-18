# A2A-Agnostic-Harness

`A2A-Agnostic-Harness` is a bounded, multi-worker delegation harness written in Go (`1.26`) that allows any primary agent harness (**OpenCode**, **Claude Code**, **OpenAI Codex CLI**, **Cursor**, **Antigravity**, A2A 1.0 clients, or shell/CI runners) to delegate coding, review, and validation tasks to ACP-capable worker runtimes (**Google Antigravity CLI `agy`** and **OpenCode `opencode`**) under a single **Common Execution Contract** (`development.delegation.v1` / `development.result.v1`).

Rather than exposing raw worker CLIs directly, the harness enforces:
- **Caller-facing interoperability:** Narrow MCP stdio façade (`serve-mcp`), native A2A 1.0 HTTP/JSON-RPC 2.0 + SSE server (`serve-a2a`), and CLI (`delegate`).
- **Workspace isolation:** Registry-resolved repositories, single-owner `contextId` locks, and detached Git worktrees pinned to an explicit `baseCommit`.
- **Policy & validation enforcement:** Runtime permission mediation (`read-only-review`, `workspace-patch`, `extension-standard`), binary-safe diff collection, `git apply --check --binary` verification, and pre-approved validation profiles.
- **Reliability & recovery:** Principal-scoped `requestId` idempotency, SHA-256 payload hashing, cross-route conflict guards, sequence-bound approval answers, `StatusUnknown` crash tracking, and atomic state snapshots.

---

## Table of Contents

1. [Architecture & Protocol Boundaries](#architecture--protocol-boundaries)
2. [Repository Layout](#repository-layout)
3. [Common Execution Contract](#common-execution-contract)
4. [Quick Start: Build, Qualify & Run](#quick-start-build-qualify--run)
5. [Caller Interfaces (MCP, A2A 1.0 & CLI)](#caller-interfaces-mcp-a2a-10--cli)
6. [Worker Profiles & Credential Policy](#worker-profiles--credential-policy)
7. [Integrating Other Harnesses & Bundled Skills](#integrating-other-harnesses--bundled-skills)
8. [Testing & Qualification](#testing--qualification)
9. [Documentation Index](#documentation-index)

---

## Architecture & Protocol Boundaries

The harness splits **caller-facing protocols** from the **worker-facing ACP control channel**:

```text
Calling Harness (OpenCode, Claude Code, Codex, Cursor, Antigravity, CI)
  ├── MCP Stdio Façade   ──▶ integrations/mcp      (`agy-harness serve-mcp`)
  ├── A2A 1.0 HTTP + SSE ──▶ internal/a2a          (`agy-harness serve-a2a`)
  └── Direct CLI         ──▶ cmd/agy-harness       (`agy-harness delegate`)
                                    │
                                    ▼
                        internal/coordinator + internal/store
                        + internal/workspace + internal/artifacts
                                    │
              ┌─────────────────────┴─────────────────────┐
              ▼ (Outbound ACP Client: internal/acp)       ▼
     `agy acp --stdio`                          `opencode acp --pure`
```

- **ACP (`internal/acp/client.go`) is outbound (harness → worker).** External harnesses connect through **MCP stdio**, **A2A 1.0 HTTP/JSON-RPC 2.0 + SSE**, or the **CLI**.
- **Do not confuse caller and worker:** `--worker agy` delegates tasks *to* `agy acp --stdio`; `--worker opencode` delegates tasks *to* `opencode acp --pure`. For example, to let OpenCode drive AGY, connect OpenCode to `agy-harness serve-mcp --worker agy`.
- **Platform mitigations baked in:**
  - **16 MB NDJSON reader** (`internal/acp`) to handle `agy 1.5.10` `available_commands_update` lines exceeding 130 KB (Go's default 64 KB `bufio.Scanner` limit).
  - **`--include-default-customizations=false` by default** (`pkg/harnesskit`, `profiles/agy/default-profile.json`) so `agy session/new` does not stall >6 seconds scanning large `.agents/` directories (opt in via `--include-customizations`).
  - **Windows `.cmd`/`.bat` & process-tree handling:** `harnesskit.ResolveOSCommand` wraps `.cmd`/`.bat` shims (such as `opencode.cmd`) via `cmd.exe /c`, and `acp.Client.Close()` uses `taskkill /T /F /PID <pid>` on Windows to prevent orphaned child processes.

---

## Repository Layout

| Path | Role |
|---|---|
| [cmd/agy-harness/main.go](cmd/agy-harness/main.go) | CLI entrypoint (`qualify`, `delegate`, `serve-a2a`, `serve-mcp`, `reconcile`, `apply-patch`, `snapshot`) |
| [contracts/](contracts/types.go) | Immutable `DelegationRequest` (`development.delegation.v1`) & `ResultManifest` (`development.result.v1`) types, JSON schemas, `CorrelationRecord`, validation, canonical SHA-256 hashing |
| [pkg/harnesskit/kit.go](pkg/harnesskit/kit.go) | Reusable `WorkerProfile` definitions (`agy`, `opencode`), `ResolveProfile`, `ResolveOSCommand`, `NewACPClientForProfile`, request builders |
| [integrations/mcp/server.go](integrations/mcp/server.go) | Narrow MCP JSON-RPC 2.0 (`2024-11-05`) stdio server exposing 5 bounded delegation tools |
| [internal/a2a/](internal/a2a/server.go) | Native A2A `1.0` HTTP/JSON-RPC 2.0 + SSE server (`/.well-known/agent-card.json`, `/a2a`, `/a2a/stream`) and A2A client |
| [internal/acp/client.go](internal/acp/client.go) | Supervised ACP stdio client, 16 MB NDJSON reader, `ResumeSession` fallback, `MaxOutputBytes` guard (2 MiB default), `NewPolicyMediator` |
| [internal/coordinator/coordinator.go](internal/coordinator/coordinator.go) | Unified orchestrator enforcing admission, outbound depth/destination guardrails, worktree allocation, escalation, and result collection |
| [internal/store/store.go](internal/store/store.go) | Atomic JSON state store, principal-scoped `requestId` idempotency, sequence-bound approvals, `CreateSnapshot` / `RestoreSnapshot` |
| [internal/workspace/manager.go](internal/workspace/manager.go) | Authorized repository registry, single-owner `contextId` locks, base commit verification, detached Git worktree lifecycle |
| [internal/artifacts/collector.go](internal/artifacts/collector.go) | Binary-safe `git diff --binary` change packages, per-file SHA-256 inventory, `VerifyPatchApplies`, `ApplyPatch`, validation runner |
| [profiles/](profiles/agy/default-profile.json) | Pinned runtime profiles & credential policy for `agy` and `opencode` |
| [skills/](skills/agy-harness-setup/SKILL.md) | Self-contained, host-portable skills (`agy-harness-setup`, `agy-harness-delegation`) for external agent harnesses |
| [docs/](docs/harness-setup-guide.md) | Multi-harness setup guide, architecture plan, compatibility matrix, and ADRs |

---

## Common Execution Contract

All three caller interfaces enforce the same application contract defined in [contracts/types.go](contracts/types.go) and [delegation-request.schema.json](contracts/delegation-request.schema.json) / [result-manifest.schema.json](contracts/result-manifest.schema.json).

### Identity Separation

Every execution keeps protocol, request, attempt, session, and workspace identifiers distinct:
- `principalId`, `requestId`, `attemptId`, `route` (`acp` | `a2a`), `workerId`, `workspaceId`, `baseCommit`, `agySessionId`, `a2aTaskId`, `a2aContextId`.
- `ResultManifest.Correlation()` projects these non-sensitive operational fields plus `durationMs` into a `CorrelationRecord`.

### Three Independent Status Axes

1. **`executionStatus`**: `pending`, `working`, `input-required`, `completed`, `failed`, `cancelled`, `unknown`
   - Transport loss (`ErrTransportLost`) yields `unknown`, **never** false `completed`.
   - `unknown` is non-terminal until resolved via `reconcile` (`cancelled` or `failed`).
2. **`validationStatus`**: `not-run`, `passed`, `failed`
   - Computed independently by running pre-approved commands inside the worktree plus `VerifyPatchApplies` (`git apply --check --binary` against `baseCommit`).
3. **`acceptanceStatus`**: `pending`, `accepted`, `rejected`
   - Owned exclusively by the lead harness (updated to `accepted` via `apply-patch --accept` or `Coordinator.SetAcceptance`).

### Operations, Policy Profiles & Validation Profiles

| Parameter | Allowed Values | Notes |
|---|---|---|
| `operation` | `review`, `implement`, `validate` | `implement` **cannot** run under `read-only-review` |
| `policyProfile` | `read-only-review`, `workspace-patch`, `extension-standard` | `read-only-review` auto-denies edits/shell; `workspace-patch` allows edits & reads, escalates/denies shell; `extension-standard` allows edits, reads, & shell |
| `validationProfile` | `none`, `git-diff-check`, `go-test`, `extension-standard` | `extension-standard` runs both `git diff --check` and `go test ./...`; skipped checks appear in `validationReport.checksNotRun` |
| `retentionPolicy` | `always-clean`, `keep-on-failure`, `keep-until-accepted` | Governs detached worktree retention after completion/failure |
| `deliverables` | `summary`, `patch`, `validation-report`, `result-manifest` | Requested manifest artifacts |

### Safety & Concurrency Guarantees

- **Idempotency & Payload Hashing:** Admission keys are `principalId + ":" + requestId`. Repeating an identical request returns the existing task (`deduped = true`). Reusing a `requestId` with a modified payload returns `ErrPayloadMismatch`.
- **No Silent Cross-Route Failover:** An active or `unknown` attempt blocks implicit dispatch on the alternate route (`ErrRouteConflict`) until reconciled or submitted as a linked new `requestId`.
- **Single-Owner Context Lock:** Only one active attempt may own a given `contextId` at a time (`ErrContextBusy`). Omit `contextId` for independent parallel tasks.
- **Sequence-Bound Approvals:** Permission prompts assign monotonically increasing `sequence` numbers per task and bind answers to `(taskId, attemptId, questionId, sequence)` (`ErrApprovalReplay` on stale/replayed answers).
- **Outbound Guardrails & Output Bounds:** `Coordinator` enforces `MaxDelegationDepth` (default `3`), optional `AllowedDestinations`, and `MaxOutputBytes` (default `2 MiB` in `internal/acp`).

---

## Quick Start: Build, Qualify & Run

### 1. Build a Standalone Binary

Build outside any ephemeral worktree so running MCP/A2A servers survive branch changes:

```powershell
# Windows (PowerShell)
New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\.local\bin" | Out-Null
go build -o "$env:USERPROFILE\.local\bin\agy-harness.exe" ./cmd/agy-harness
```

```bash
# macOS / Linux
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/agy-harness" ./cmd/agy-harness
```

### 2. Run Preflight Checks & Qualify Live Workers

Run `doctor` to verify toolchain, repository `HEAD`, `.gitignore` hygiene, and state store health, then qualify each worker runtime:

```powershell
agy-harness doctor --repo . --format table
agy-harness qualify --worker agy --cwd ./docs
agy-harness qualify --worker opencode --cwd ./docs
```

To generate ready-to-use configuration for an external harness (`opencode`, `claude`, `codex`, `cursor`, or `a2a`), use `setup`:

```powershell
# Print resolved config to stdout (or pass --write for opencode.json / .mcp.json / .cursor/mcp.json)
agy-harness setup --harness opencode --worker agy --repo C:/projects/my-app
```

### 3. Run a Read-Only Delegation & Controlled Edit via CLI

```powershell
# Read-only review (detached worktree, read-only-review policy)
agy-harness delegate `
  --worker agy `
  --route acp `
  --workspace-id harness `
  --repo . `
  --operation review `
  --policy read-only-review `
  --validation none `
  --instructions "Summarize docs/compatibility.md"

# Isolated patch implementation (does NOT modify your main checkout)
agy-harness delegate `
  --worker agy `
  --route acp `
  --workspace-id harness `
  --repo . `
  --operation implement `
  --policy workspace-patch `
  --validation git-diff-check `
  --instructions "Add a unit test for edge case X"
```

### 4. Review, Dry-Run Verify & Apply Patch

Delegated edits remain inside the `ResultManifest.ChangePackage` stored in `--state-file` (`.harness-state/state.json` by default) until explicitly applied:

```powershell
# 1. Verify patch applies cleanly against baseCommit without touching target checkout
agy-harness apply-patch --task-id <a2aTaskId> --target-dir . --dry-run

# 2. Apply patch and mark acceptanceStatus = accepted
agy-harness apply-patch --task-id <a2aTaskId> --target-dir . --accept
```

### 5. Govern Tasks, Reconcile, Prune & Snapshot

```powershell
# List and filter tasks in the state store
agy-harness tasks --format table
agy-harness tasks --status unknown --format json

# Inspect a task's manifest, CorrelationRecord, or raw unified diff patch
agy-harness inspect --task-id <a2aTaskId> --correlation
agy-harness inspect --task-id <a2aTaskId> --patch

# Record lead acceptance/rejection independently of apply-patch (e.g. review tasks or rejected diffs)
agy-harness decide --task-id <a2aTaskId> --status rejected

# Resolve a task stuck in executionStatus=unknown after verifying worker stopped
agy-harness reconcile --task-id <a2aTaskId> --status cancelled --note "verified stopped"

# Safely prune stale/orphaned worktrees (protects active/unknown and unaccepted retained worktrees)
agy-harness prune --dry-run
agy-harness prune

# Create and restore atomic state snapshots before/after upgrades
agy-harness snapshot --action create --snapshot-file .harness-state/backup.json
agy-harness snapshot --action restore --snapshot-file .harness-state/backup.json
```

---

## Caller Interfaces (MCP, A2A 1.0 & CLI)

### 1. Narrow MCP Stdio Façade (`serve-mcp`)

Start via `agy-harness serve-mcp --worker agy --workspace-id <id> --repo <path> --state-file <path>`. Speaks MCP JSON-RPC 2.0 (`protocolVersion: "2024-11-05"`, 4 MB line limit) and exposes 5 tools:

| Tool | Required Args | Optional Args | Behavior |
|---|---|---|---|
| `delegate_task` | `requestId`, `instructions` | `route` (`acp`\|`a2a`, default `acp`), `contextId`, `operation` (default `review`), `workspaceId`, `baseCommit`, `policyProfile` (default `read-only-review`), `validationProfile` (default `none`), `model`, `workerId` | Executes bounded delegation and returns `ResultManifest`. **Note:** `serve-mcp` runs locally over Direct ACP (`route: "acp"`). |
| `get_task` | `taskId` | — | Returns `store.TaskRecord` (`status`, `questions`, `manifest`, etc.) for principal `mcp-caller`. |
| `cancel_task` | `taskId` | — | Cancels active turn and verifies worker process-tree teardown. |
| `answer_question` | `taskId`, `attemptId`, `questionId`, `sequence`, `optionId` | `approved` (bool) | Resolves sequence-bound `input-required` approval prompts. |
| `get_artifact` | `taskId` | — | Returns `executionStatus`, `validationStatus`, `acceptanceStatus`, `changePackage`, `validationReport`, and `summary`. |

### 2. A2A 1.0 HTTP/JSON-RPC 2.0 + SSE (`serve-a2a`)

Start via:

```powershell
agy-harness serve-a2a --worker agy --addr 127.0.0.1:8080 --workspace-id <id> --repo <path> --token <secret>
```

| Endpoint | Method | Headers | Purpose |
|---|---|---|---|
| `/.well-known/agent-card.json` | `GET` | — | Returns A2A `1.0` `AgentCard` (`repository-review`, `workspace-patch`) |
| `/a2a` | `POST` | `A2A-Version: 1.0`, `Authorization: Bearer <token>` (if `--token` set) | JSON-RPC 2.0: `SendMessage`, `GetTask`, `CancelTask`, `AnswerQuestion` |
| `/a2a/stream?taskId=<id>` | `GET` | `A2A-Version: 1.0`, `Authorization: Bearer <token>` (if `--token` set) | Server-Sent Events (`event: task-update`) emitting immediate snapshot + live updates until terminal |

`SendMessage` accepts a `DelegationRequest` inside a `DataPart` (`kind: "data"`) and optional `configuration.blocking` (`true` by default; `false` runs asynchronously with `InteractiveApprovals` enabled).

### 3. Complete CLI Subcommand Reference

| Subcommand | Key Flags |
|---|---|
| `qualify` | `--worker agy\|opencode`, `--cwd PATH`, `--binary PATH`, `--include-customizations`, `--timeout 15s` |
| `delegate` | `--worker`, `--route acp\|a2a`, `--workspace-id`, `--repo`, `--request-id`, `--base-commit`, `--operation review\|implement\|validate`, `--policy`, `--validation`, `--model`, `--instructions`, `--a2a-url`, `--token`, `--state-file`, `--include-customizations`, `--timeout 120s` |
| `serve-a2a` | `--worker`, `--addr 127.0.0.1:8080`, `--workspace-id`, `--repo`, `--token`, `--state-file`, `--include-customizations` |
| `serve-mcp` | `--worker`, `--workspace-id`, `--repo`, `--state-file`, `--include-customizations` |
| `tasks` | `--status`, `--acceptance`, `--workspace-id`, `--worker`, `--limit`, `--format table\|json`, `--state-file` |
| `inspect` | `--task-id` (required), `--patch`, `--correlation`, `--questions`, `--state-file` |
| `decide` | `--task-id` (required), `--status accepted\|rejected\|pending`, `--state-file` |
| `reconcile` | `--task-id` (required), `--status cancelled\|failed`, `--note`, `--state-file` |
| `apply-patch` | `--task-id` (required), `--target-dir .`, `--dry-run`, `--accept`, `--state-file` |
| `prune` | `--repo`, `--worktree-root .worktrees`, `--dry-run`, `--include-unaccepted`, `--state-file` |
| `snapshot` | `--action create\|restore`, `--snapshot-file` (required), `--state-file` |
| `doctor` | `--worker agy\|opencode\|all`, `--repo`, `--worktree-root`, `--qualify`, `--strict`, `--format json\|table`, `--state-file` |
| `setup` | `--harness opencode\|claude\|codex\|cursor\|a2a`, `--worker`, `--workspace-id`, `--repo`, `--state-file`, `--binary`, `--addr`, `--token`, `--write`, `--force` |

---

## Worker Profiles & Credential Policy

| Worker ID | Runtime Command | Default Model | Policy → ACP Mode Mapping | Profile File |
|---|---|---|---|---|
| `agy` | `agy acp --stdio --include-default-customizations=false` | `gemini-3.8-flash` | `read-only-review` → `default`, `workspace-patch` → `accept-edits`, `extension-standard` → `auto` | [profiles/agy/default-profile.json](profiles/agy/default-profile.json) |
| `opencode` | `opencode acp --pure` | `omniroute/auto` | `read-only-review` → `plan`, `workspace-patch` → `build`, `extension-standard` → `build` | [profiles/opencode/default-profile.json](profiles/opencode/default-profile.json) |

**Credential separation:** Keep A2A caller Bearer tokens (`--token`) completely separate from worker provider credentials. Use enterprise/API auth (`gemini-api-key`, `oauth-business`, `agent-platform`) for multi-caller or automated orchestration, and restrict `oauth-personal` to local single-owner qualification.

---

## Integrating Other Harnesses & Bundled Skills

For step-by-step configuration snippets for **OpenCode**, **Claude Code**, **OpenAI Codex CLI**, **Cursor / Windsurf / Antigravity**, **A2A 1.0 HTTP clients**, and **state/worktree directory hygiene**, read the [Multi-Harness Setup & Integration Guide](docs/harness-setup-guide.md).

Two self-contained, host-portable skills are included in [skills/](skills/agy-harness-setup/SKILL.md) so external harness agents can set up and operate this harness reliably:

- **[agy-harness-setup](skills/agy-harness-setup/SKILL.md)**: Provisioning, building, qualifying workers, registering `serve-mcp` / `serve-a2a`, `.worktrees/` hygiene, and troubleshooting.
- **[agy-harness-delegation](skills/agy-harness-delegation/SKILL.md)**: CCG-style lead/worker delegation contract, operation/policy/validation selection, idempotency, `input-required` & `unknown` recovery, and `apply-patch --dry-run` verification.

---

## Testing & Qualification

```powershell
# Build all packages
go build -v ./...

# Run full unit & integration test suite with statement coverage
go test -v -cover ./...

# Live worker qualification
go run ./cmd/agy-harness qualify --worker agy --cwd ./docs
go run ./cmd/agy-harness qualify --worker opencode --cwd ./docs
```

All 9 library/integration packages (`contracts`, `integrations/mcp`, `internal/a2a`, `internal/acp`, `internal/artifacts`, `internal/coordinator`, `internal/store`, `internal/workspace`, `pkg/harnesskit`) include automated tests covering protocol parsing, idempotency, cross-route conflict protection, sequence-bound approvals, worktree isolation, binary-safe patch application, and MCP/A2A endpoints.

---

## Documentation Index

- [Multi-Harness Setup & Integration Guide](docs/harness-setup-guide.md) — Setup recipes for OpenCode, Claude Code, Codex, Cursor, A2A 1.0, and skill installation
- [AGY Compatibility & Qualification Matrix](docs/compatibility.md) — Live-verified protocol, model, edit, and MCP/A2A qualification evidence
- [Architecture & Development Plan](docs/architecture-development-plan.md) — Milestones 0–4 architecture and Common Execution Contract rationale
- [ADR 0001: Dual-Route ACP & A2A 1.0 Architecture](docs/adr/0001-dual-route-acp-a2a-architecture.md) — Architectural decision record
- [Project Setup Requisites & Provisioning](resources/project-setup-requisites-and-provisioning.md) — Host inventory, Milestone 0 findings, and mitigations
- [OpenCode & Harness Integration Guide](resources/opencode-and-harness-integration-guide.md) — Deep dive on ACP vs caller protocols and CCG-style OpenCode → AGY delegation
- [AGY Agent Harness Landscape (2026-11-18)](docs/agy-agent-harness-landscape-2026-11-18.md) — Ecosystem survey and Google FAQ policy context
