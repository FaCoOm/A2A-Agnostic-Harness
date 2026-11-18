# ADR 0001: Dual-Route ACP & AGY-Backed A2A 1.0 Harness Architecture

- **Status:** Accepted
- **Date:** 2026-11-18
- **Context:** [architecture-development-plan.md](../architecture-development-plan.md)

## Decision

Implement `A2A-Agnostic-Harness` as a single Go (`1.26`) repository (`github.com/FaCoOm/A2A-Agnostic-Harness`) that enforces one Common Execution Contract (`development.delegation.v1` / `development.result.v1`) across two caller-facing routes:

1. **Direct ACP Route (`route = "acp"`)**: Controls `agy acp --stdio` directly as a supervised local subprocess for local callers without requiring an HTTP hop.
2. **AGY-Backed A2A 1.0 Route (`route = "a2a"`)**: Exposes a native A2A 1.0 HTTP/JSON-RPC 2.0 + SSE endpoint (`/.well-known/agent-card.json`, `POST /a2a`, `GET /a2a/stream`) enforcing `A2A-Version: 1.0`, Bearer principal authentication, and backing tasks via the shared coordinator and ACP worker.

## Rationale

- `a2a-serve` is not installed locally and does not support native Windows server execution (`windows/amd64`), whereas Go `1.26` runs natively on Windows and Linux and matches the `agy` CLI ecosystem.
- Keeping a single repository with narrow package boundaries (`contracts`, `internal/store`, `internal/workspace`, `internal/artifacts`, `internal/acp`, `internal/a2a`, `internal/coordinator`) avoids premature framework extraction (Milestone 4) while strictly separating protocol transport from task admission, workspace ownership, and outcome verification.

## Consequences

- Callers select `acp` or `a2a` explicitly per request; silent cross-route failover on timeout or disconnect is prohibited.
- Transport disconnection marks `executionStatus = "unknown"` until explicit reconciliation.
- Every mutable run receives an isolated detached Git worktree pinned to an explicit `baseCommit`.
