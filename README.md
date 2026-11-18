# A2A-Agnostic-Harness

Dual-route multi-worker delegation harness enabling a primary agent harness to delegate bounded coding, review, and validation tasks to **Google Antigravity CLI (`agy`)** or **OpenCode (`opencode`)** via:

1. **Direct ACP (`agy acp --stdio` / `opencode acp --pure`)** — local subprocess control without an HTTP hop.
2. **AGY/Worker-backed A2A 1.0 (`/.well-known/agent-card.json`, `POST /a2a`, `GET /a2a/stream`)** — interoperable HTTP/JSON-RPC 2.0 + SSE endpoint enforcing `A2A-Version: 1.0`.
3. **Narrow MCP Stdio Façade (`integrations/mcp/`)** — exposes `delegate_task`, `get_task`, `cancel_task`, `answer_question`, and `get_artifact`.

## Architecture & Key Safeguards

- **Common Execution Contract & Kit (`contracts/`, `pkg/harnesskit/`)**: Separate request, task, attempt, route, worker, workspace, base commit, and session IDs; three independent status axes (`executionStatus`, `validationStatus`, `acceptanceStatus`); `CorrelationRecord`; and reusable `WorkerProfile` launch helpers.
- **Idempotency, Guardrails & Snapshots (`internal/store/`, `internal/coordinator/`)**: Principal-scoped `requestId` deduplication with SHA-256 payload hashing, cross-route conflict protection, outbound `MaxDelegationDepth` and `AllowedDestinations` limits, sequence-bound permission answers, and atomic `CreateSnapshot` / `RestoreSnapshot`.
- **Workspace Isolation & Artifacts (`internal/workspace/`, `internal/artifacts/`)**: Registry-resolved repositories, single-owner context locks, detached Git worktrees pinned to `baseCommit`, binary-safe diff extraction, `VerifyPatchApplies`, and pre-approved validation profiles.
- **ACP Process Supervisor (`internal/acp/`)**: 16 MB bounded NDJSON line reader (accommodating `agy 1.5.10`'s >130KB `available_commands_update`), `ResumeSession` fallback disclosure, `MaxOutputBytes` limits, policy-mediated permissions, transport-loss detection (`StatusUnknown`), and Windows process-tree cleanup (`taskkill /T /F`).

## Build, Test, and Live Qualification

```powershell
# Build all packages
go build -v ./...

# Run full unit & integration suite with coverage
go test -v -cover ./...

# Qualify both live ACP workers (agy 1.5.10 and opencode 1.19.5)
go run ./cmd/agy-harness qualify --worker agy --cwd ./docs
go run ./cmd/agy-harness qualify --worker opencode --cwd ./docs

# Run a read-only Direct ACP delegation (or pass --worker opencode / --route a2a)
go run ./cmd/agy-harness delegate --worker agy --route acp --workspace-id harness --repo . --instructions "Summarize docs/compatibility.md"

# Start the A2A 1.0 HTTP server or narrow MCP stdio façade
go run ./cmd/agy-harness serve-a2a --worker agy --addr 127.0.0.1:8080 --workspace-id harness --repo .
go run ./cmd/agy-harness serve-mcp --worker agy --workspace-id harness --repo .

# Verify/apply patches, reconcile unknown tasks, and manage upgrade snapshots
go run ./cmd/agy-harness apply-patch --task-id <task-id> --target-dir . --dry-run
go run ./cmd/agy-harness reconcile --task-id <task-id> --status cancelled --note "verified stopped"
go run ./cmd/agy-harness snapshot --action create --snapshot-file .harness-state/backup.json
```

## Documentation

- [Project Setup Requisites & Provisioning Synthesis](resources/project-setup-requisites-and-provisioning.md)
- [Architecture & Development Plan](docs/architecture-development-plan.md)
- [AGY Compatibility Matrix](docs/compatibility.md)
- [ADR 0001: Dual-Route ACP & A2A 1.0 Architecture](docs/adr/0001-dual-route-acp-a2a-architecture.md)
