# Project Setup Requisites, Provisioning & Milestone 0 Synthesis

Status: **Established & Provisioned** (18 November 2026).  
Repository: `FaCoOm/A2A-Agnostic-Harness` (`c:\Users\Fate_Conqueror\GitHub\A2A-Agnostic-Harness`)  
Authoritative Plan Basis: [docs/architecture-development-plan.md](../docs/architecture-development-plan.md)

---

## 1. Executive Synthesis & Project Purpose

`A2A-Agnostic-Harness` implements a bounded, dual-route worker delegation harness enabling a primary agent harness to delegate tasks to Google Antigravity CLI (`agy`) over either:

1. **Direct ACP (`agy acp --stdio`)** — recommended local caller boundary.
2. **AGY-backed A2A 1.0 HTTP/JSON-RPC 2.0 + SSE (`/.well-known/agent-card.json`)** — network/interoperable boundary supporting A2A `1.0` callers.

Both routes share a single **Common Execution Contract** (`development.delegation.v1` / `development.result.v1`) enforcing strict identity separation, idempotent request admission, sequence-bound approval handling, Git worktree isolation, and three-axis outcome reporting (`executionStatus`, `validationStatus`, `acceptanceStatus`).

---

## 2. Host & Toolchain Requisites (Verified Inventory)

The following host tools and runtimes were verified on the target Windows (`windows/amd64`) workstation:

| Component | Verified Path / Version | Role in Project | Status |
|---|---|---|---|
| **Google Antigravity CLI (`agy`)** | `C:\Users\Fate_Conqueror\AppData\Local\agy\bin\agy.EXE` (`1.5.10`) | Target ACP worker runtime (`agy acp --stdio`) | Verified live |
| **Go Toolchain** | `C:\Program Files\Go\bin\go.exe` (`go1.26.1 windows/amd64`) | Primary implementation language (`cmd/`, `contracts/`, `internal/`) | Verified |
| **Git** | `C:\Program Files\Git\cmd\git.exe` | Worktree isolation, base commit pinning, binary diff extraction | Verified |
| **Node.js / npm / pnpm / Bun** | `v24.13.0` / `bun 1.3.14` | Available host runtimes (not required for core Go binary) | Verified |
| **Python / uv** | `Python 3.14.3` / `uv 0.11.21` | Available host runtimes for external tooling or A2A TCK | Verified |
| **a2a-cli / a2a-serve** | Not installed locally (`NOT FOUND`) | External reference tools; `a2a-serve` lacks native Windows serving support | Gap mitigated natively in Go |

---

## 3. Live Milestone 0 Qualification Findings (`agy.EXE 1.5.10`)

Before writing code, `agy.EXE acp --stdio` was probed directly over JSON-RPC 2.0 stdio to eliminate protocol assumptions:

### 3.1 `initialize` Capabilities
- **Protocol Version:** `1`
- **Agent Info:** `{"name": "Antigravity ACP Server", "version": "1.5.10"}`
- **Capabilities:**
  - `loadSession: true`
  - `promptCapabilities`: `image: true`, `audio: false`, `embeddedContext: true`
  - `sessionCapabilities`: `resume`, `close`, `load`, `list`, `additionalDirectories`
  - `auth`: `logout`
  - `_meta.antigravity`: `tier: true`, `systemPrompt.append: true`
- **Auth Methods Advertised:** `oauth-personal`, `oauth-business`, `gemini-api-key`, `agent-platform`

### 3.2 `session/new`, Model Selection & Modes
- Verified live tier: `Google AI Ultra` (`g1-ultra-tier`) with `18` available model variants (`gemini-4-carbon-*`, `gemini-4-argon-*`, `gemini-4-hydrogen-*`, `gemini-pro-orchestrator`, `gemini-pro-orchestrator-argon`, `gemini-3.8-flash-*`, `claude-sonnet-4-6`, `claude-opus-4-6-thinking`, `gpt-oss-120b-medium`).
- Verified `modes`: `default`, `accept-edits`, `auto`, `plan`.
- Verified `configOptions`:
  - `model` (`gemini-4-carbon`, `gemini-3.8-flash`, etc.)
  - `thought_level` (`low`, `medium`, `high`)
  - `mode` (`default`, `accept-edits`, `auto`, `plan`)
- Verified `session/set_config_option` switches `model` to `gemini-3.8-flash` cleanly before `session/prompt`.

### 3.3 `session/prompt` Stream & Lifecycle Events
Observed NDJSON notifications during a real read-only prompt (`"Reply with the single word PONG and do not call any tools."`):
1. `session/update` -> `config_option_update`
2. `session/update` -> `available_commands_update` (large payload containing >100 slash commands/skills)
3. `session/update` -> `session_info_update`
4. `session/update` -> `agent_message_chunk` (`type: "text"`, `"PONG"`)
5. `session/update` -> `usage_update` (`used: 30570`, `size: 1048576`)
6. Final JSON-RPC response: `{"result": {"stopReason": "end_turn", "usage": ...}}`

### 3.4 Operational Pitfalls Discovered & Mandated Mitigations
1. **Large Single-Line NDJSON Payloads (>130KB):**
   - `available_commands_update` exceeds Go's default `bufio.Scanner` 64KB token limit, which would silently fail or abort stdout parsing.
   - **Mitigation:** Use `bufio.Reader.ReadBytes('\n')` (or a scanner configured up to 16 MB) in `internal/acp/client.go`.
2. **`.agents/` ECC Customization Scan Latency:**
   - Scanning the repository's `.agents/` directory (150+ ECC skills/agents/rules) during `session/new` stalled startup beyond 6 seconds in default mode. Passing `--include-default-customizations=false` (and targeting clean worktree/subpaths) allowed `session/new` to return reliably.
   - **Mitigation:** Pin `--include-default-customizations=false` in `profiles/agy/default-profile.json` and `coordinator.DefaultACPArgs(false)` by default, exposing explicit `--include-customizations` opt-in in `cmd/agy-harness` when project skills are explicitly requested.
3. **Windows Process-Tree Orphaning:**
   - Terminating only the parent `agy.EXE` PID on Windows can leave worker subprocesses alive.
   - **Mitigation:** Execute `taskkill /T /F /PID <pid>` on Windows during cancellation/teardown, and verify child cleanup.
4. **Policy & Credential Separation Boundary:**
   - Consumer-plan `agy` wrapping carries Google FAQ restrictions (`antigravity.google/docs/faq/`).
   - **Confirmed Credential Policy (`profiles/agy/default-profile.json`):** Caller Bearer tokens remain completely separate from AGY provider authentication. Automated/multi-caller orchestration uses enterprise/API auth methods (`gemini-api-key`, `oauth-business`, `agent-platform`), while `oauth-personal` is restricted to local single-owner qualification.

### 3.5 Live End-to-End Dual-Route Verification (`18 November 2026`)
Both caller-facing routes were verified end-to-end against live `agy.EXE` `1.5.10` (`gemini-3.8-flash`) inside isolated detached Git worktrees:
- **Milestone 1 Read-Only Review (`0fc17dc34aa0be7464045642594896b29c5058ad`):**
  - Direct ACP (`delegate --route acp`): `executionStatus: "completed"`, `agySessionId: "36e2f832-01fb-4587-bf32-d109ba3cba38"`, `summary: "ACP_LIVE_OK"`.
  - AGY-Backed A2A 1.0 (`serve-a2a` + `delegate --route a2a`): `GET /.well-known/agent-card.json` (`1.0`), Bearer auth, and `POST /a2a` (`SendMessage` with `A2A-Version: 1.0`), returning `executionStatus: "completed"`, `agySessionId: "9928ffd4-100f-4a17-a87a-b25fa9798f3c"`, `summary: "A2A_LIVE_OK"`.
- **Milestone 2 & 3 Controlled Edits (`625f74f5c7899fcf4aa25d1de400545bf95242d6`, `workspace-patch` + `git-diff-check`):**
  - Direct ACP (`delegate --route acp --operation implement`): `a2aTaskId: "task-315d62ace35f4886"`, `agySessionId: "1bf06e8f-e76d-4252-a775-d3b09564578d"`, `executionStatus: "completed"`, `validationStatus: "passed"` (`git diff --check` in 42ms), added `MILESTONE2_NOTE.md` (`sha256: 92fab68528104a75c7575a0173336f022e876251c34d122d5cf85c1a7fb8cdca`), `apply-patch --dry-run` clean against `625f74f`, main checkout untouched.
  - AGY-Backed A2A 1.0 (`serve-a2a` + `delegate --route a2a --operation implement`): `a2aTaskId: "task-fcc53c4a0de6abb4"`, `agySessionId: "e632b11d-2d56-45d7-acc9-3388a846da71"`, `executionStatus: "completed"`, `validationStatus: "passed"` (`git diff --check` in 32ms), added `MILESTONE3_NOTE.md` (`sha256: 20516fddc786ca8737c6f0f7c778e7b0af0244ffbbe221645b8f076c00a97994`), `apply-patch --dry-run` clean against `625f74f`, main checkout untouched.

### 3.6 Milestone 2 & 3 Reliability & Conformance Guarantees
- **Patch Integrity & Acceptance (`internal/artifacts/`, `cmd/agy-harness`):** `VerifyPatchApplies` (`git apply --check --binary` on an ephemeral base worktree), `ApplyPatch`, and CLI `apply-patch --dry-run` / `--accept`.
- **Retention & Crash Preservation (`internal/coordinator/`):** `RetentionAlwaysClean`, `RetentionKeepOnFailure`, and `RetentionKeepUntilAccepted`; worker crashes or `ErrTransportLost` preserve partial text and partial `ChangePackage` diffs under `executionStatus: "unknown"`.
- **Session Continuation & Output Bounds (`internal/acp/`, `internal/coordinator/`):** `ResumeSession` (`session/resume` -> `session/load` fallback) discloses `sessionRestored: false` + `sessionResetReason` on restoration failure; `SetMaxOutputBytes` cancels runaway turns with `ErrOutputLimitExceeded`.
- **A2A 1.0 Sequence-Bound Approvals (`internal/a2a/`):** `AnswerQuestion` RPC method and `approval-question` task artifacts bind approvals to `(taskId, attemptId, questionId, sequence)` across A2A callers with replay protection.

### 3.7 Milestone 4: Multi-Worker Onboarding, Kit Extraction, MCP Façade & Guardrails (`18 November 2026`)
- **Second Qualified ACP Worker (`opencode 1.19.5`):** Verified `opencode acp --pure` via `qualify --worker opencode` (`protocolVersion: 1`, `sessionId: ses_e1312ea22ffeqh2GXG8vSTsVY6`) and live read-only delegation (`delegate --worker opencode --route acp` -> `executionStatus: "completed"`, `model: "omniroute/auto"`, `summary: "OPENCODE_LIVE_OK"`, `durationMs: 16607`).
- **Extracted Harness Kit (`pkg/harnesskit/`):** Extracted shared `WorkerProfile`, `ResolveProfile`, Windows `.cmd`/`.bat` wrapper `ResolveOSCommand`, `NewACPClientForProfile`, and request builders (`NewReviewRequest`, `NewPatchRequest`) after proving cross-worker reuse across `agy` and `opencode`.
- **Narrow MCP Stdio Façade (`integrations/mcp/`):** Added `serve-mcp` exposing `delegate_task`, `get_task`, `cancel_task`, `answer_question`, and `get_artifact` over MCP JSON-RPC 2.0 (`2024-11-05`).
- **Outbound Guardrails, Correlation & Snapshots (`contracts/`, `internal/coordinator/`, `internal/store/`):** Added `MaxDelegationDepth`, `AllowedDestinations`, `CorrelationRecord` + `DurationMs`, and atomic `snapshot create` / `snapshot restore` for safe upgrades and rollback.

---

## 4. Architectural & Security Requisites

### 4.1 Common Execution Contract (`contracts/`)
1. **Identity Separation (7 distinct IDs):**
   - `principalId`, `requestId`, `attemptId`, `route` (`acp` | `a2a`), `workspaceId`, `baseCommit`, `agySessionId`, plus `a2aTaskId` and `a2aContextId`.
2. **Idempotent Request Admission & Route Safety:**
   - Keys are scoped to `principalId + ":" + requestId` with deterministic SHA-256 payload hashing.
   - Identical retries return the existing task (`deduped = true`).
   - Same `requestId` with modified payload returns `ErrPayloadMismatch`.
   - Silent cross-route failover is prohibited: an active or `unknown` attempt on one route blocks implicit dispatch on the alternate route until reconciled or explicitly linked as a new `requestId`.
3. **Attempt Ownership & Terminal Immutability:**
   - Completion updates require matching `(taskId, attemptId)` and a non-terminal state; late completions from superseded or cancelled attempts are rejected (`ErrStaleAttempt` / `ErrTaskTerminal`).
4. **Sequence-Bound Permission Mediation:**
   - Permission questions (`session/request_permission`) receive monotonically increasing `sequence` numbers per task and bind answers to `(taskId, attemptId, questionId, sequence)` to block replay attacks (`ErrApprovalReplay`).
   - Policy profiles (`read-only-review`, `workspace-patch`, `extension-standard`) enforce default read-only denial for file/terminal mutations when operating in review mode.
5. **Isolated Workspace Ownership & 3-Axis Outcome:**
   - `workspace.id` resolves strictly through a server-controlled registry (rejecting arbitrary paths or traversal).
   - Independent edits allocate detached Git worktrees (`git worktree add --detach <path> <baseCommit>`) with single-owner context locking.
   - Results separate `executionStatus`, `validationStatus`, and `acceptanceStatus`; transport loss produces `executionStatus = "unknown"`, never false success.

---

## 5. Repository Provisioning Layout

```text
A2A-Agnostic-Harness/
├── .gitignore
├── go.mod                                  # github.com/FaCoOm/A2A-Agnostic-Harness (Go 1.26)
├── README.md
├── cmd/agy-harness/main.go                 # CLI: qualify, delegate, serve-a2a, serve-mcp, reconcile, apply-patch, snapshot
├── contracts/
│   ├── delegation-request.schema.json      # development.delegation.v1 JSON Schema
│   ├── result-manifest.schema.json         # development.result.v1 JSON Schema
│   ├── types.go                            # Immutable domain types, CorrelationRecord, validation, SHA-256 hash
│   └── types_test.go
├── docs/
│   ├── adr/0001-dual-route-acp-a2a-architecture.md
│   ├── agy-agent-harness-landscape-2026-11-18.md
│   ├── architecture-development-plan.md
│   └── compatibility.md                    # Live Milestone 0-4 compatibility matrix & evidence
├── integrations/
│   └── mcp/                                # Narrow MCP stdio façade (5 bounded delegation tools)
├── internal/
│   ├── a2a/                                # A2A 1.0 Agent Card, JSON-RPC 2.0, SSE & Client
│   ├── acp/                                # Direct ACP stdio client, 16MB reader, policy mediator
│   ├── artifacts/                          # Binary-safe git diff change package & validation runner
│   ├── coordinator/                        # Dual-route orchestrator enforcing Common Execution Contract
│   ├── store/                              # Atomic state store, snapshots, idempotency, sequence-bound approvals
│   └── workspace/                          # Registry, context ownership lock, detached Git worktrees
├── pkg/
│   └── harnesskit/                         # Extracted multi-worker profiles, OS launcher & request builders
├── profiles/
│   ├── agy/default-profile.json            # Pinned AGY 1.5.10 runtime profile & credential/policy presets
│   └── opencode/default-profile.json       # Pinned OpenCode 1.19.5 runtime profile & mode presets
└── resources/
    └── project-setup-requisites-and-provisioning.md
```
