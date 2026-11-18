# A2A-Agnostic-Harness

Dual-route delegation harness enabling a primary agent harness to delegate bounded coding, review, and validation tasks to **Google Antigravity CLI (`agy`)** via either:

1. **Direct ACP (`agy acp --stdio`)** — local subprocess control without an HTTP hop.
2. **AGY-backed A2A 1.0 (`/.well-known/agent-card.json`, `POST /a2a`, `GET /a2a/stream`)** — interoperable HTTP/JSON-RPC 2.0 + SSE endpoint enforcing `A2A-Version: 1.0`.

## Architecture & Key Safeguards

- **Common Execution Contract (`contracts/`)**: Separate request, task, attempt, route, workspace, base commit, and AGY session IDs; three independent status axes (`executionStatus`, `validationStatus`, `acceptanceStatus`).
- **Idempotency & Attempt Ownership (`internal/store/`)**: Principal-scoped `requestId` deduplication with SHA-256 payload hashing, cross-route conflict protection, sequence-bound permission answers, and atomic disk persistence.
- **Workspace Isolation & Artifacts (`internal/workspace/`, `internal/artifacts/`)**: Registry-resolved repositories, single-owner context locks, detached Git worktrees pinned to `baseCommit`, binary-safe diff extraction, and pre-approved validation profiles.
- **ACP Process Supervisor (`internal/acp/`)**: 16 MB bounded NDJSON line reader (accommodating `agy 1.5.10`'s >130KB `available_commands_update`), policy-mediated permissions, transport-loss detection (`StatusUnknown`), and Windows process-tree cleanup (`taskkill /T /F`).

## Build, Test, and Live Qualification

```powershell
# Build all packages
go build -v ./...

# Run full unit & integration suite with coverage
go test -v -cover ./...

# Run live Milestone 0 qualification probe against local agy.EXE
go run ./cmd/agy-harness qualify --cwd ./docs

# Run a read-only Direct ACP delegation (pass --include-customizations to opt into .agents/)
go run ./cmd/agy-harness delegate --route acp --workspace-id harness --repo . --instructions "Summarize docs/compatibility.md"

# Verify and apply a generated ChangePackage patch from a completed task
go run ./cmd/agy-harness apply-patch --task-id <task-id> --target-dir . --dry-run

# Reconcile an interrupted task stuck in 'unknown' state
go run ./cmd/agy-harness reconcile --task-id <task-id> --status cancelled --note "verified stopped"
```

## Documentation

- [Project Setup Requisites & Provisioning Synthesis](resources/project-setup-requisites-and-provisioning.md)
- [Architecture & Development Plan](docs/architecture-development-plan.md)
- [AGY Compatibility Matrix](docs/compatibility.md)
- [ADR 0001: Dual-Route ACP & A2A 1.0 Architecture](docs/adr/0001-dual-route-acp-a2a-architecture.md)
