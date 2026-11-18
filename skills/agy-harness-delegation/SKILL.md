---
name: agy-harness-delegation
description: Use when delegating coding, review, or validation tasks via A2A-Agnostic-Harness (MCP delegate_task, A2A SendMessage, or agy-harness delegate), handling input-required or unknown states, or reviewing and applying returned patches
---

# A2A-Agnostic-Harness Delegation

## Overview

Operate `A2A-Agnostic-Harness` with **lead/worker separation**: your calling harness owns task decomposition, `requestId` generation, `baseCommit` pinning, diff inspection, and patch acceptance; the worker (`agy` or `opencode`) executes inside an isolated detached Git worktree.

## Operation & Profile Selection

| Task Goal | `operation` | `policyProfile` | `validationProfile` |
|---|---|---|---|
| Read-only code audit / second opinion | `review` | `read-only-review` | `none` |
| Generate code/test patch (no shell) | `implement` | `workspace-patch` | `git-diff-check` (or `go-test`) |
| Implement + run repo tests/commands | `implement` | `extension-standard` | `extension-standard` (or `go-test`) |
| Run validation checks only | `validate` | `read-only-review` | `go-test` or `extension-standard` |

Hard constraints enforced by `contracts/types.go`:
- `implement` **cannot** run with `policyProfile: "read-only-review"`.
- When calling MCP `delegate_task` on `serve-mcp`, omit `route` or pass `route: "acp"` (`serve-mcp` does not wire an outbound A2A client; passing `route: "a2a"` fails).
- Every distinct request requires a fresh `requestId` matching `^[A-Za-z0-9._-]{1,128}$`. Never reuse a `requestId` with modified fields (`ErrPayloadMismatch`).
- Omit `contextId` for parallel independent tasks (`ErrContextBusy` rejects concurrent runs sharing a `contextId`).

## Mandatory Patch Review & Acceptance Gate

Delegated edits never touch your main checkout automatically. When `executionStatus == "completed"`:

1. Fetch artifacts via `get_artifact` (MCP) or inspect via CLI (`agy-harness inspect --task-id <a2aTaskId> --patch --state-file <STATE_FILE>`).
2. Inspect `validationStatus` (`passed` vs `failed`), `validationReport.checksNotRun`, and `changePackage.patch` / `changePackage.files`.
3. Dry-run verify against the pinned `baseCommit` using the **same `--state-file`**:
   ```bash
   agy-harness apply-patch --task-id <a2aTaskId> --target-dir <REPO> --dry-run --state-file <STATE_FILE>
   ```
4. Apply and record acceptance (or reject via `decide --status rejected`):
   ```bash
   agy-harness apply-patch --task-id <a2aTaskId> --target-dir <REPO> --accept --state-file <STATE_FILE>
   ```
   Use `agy-harness tasks --state-file <STATE_FILE>` to audit pending/unknown tasks and `agy-harness prune --dry-run` to clean stale worktrees safely.

## Handling `input-required` & `unknown` States

- **`input-required` (Approval Prompts):** Read the pending `ApprovalQuestion` (`taskId`, `attemptId`, `questionId`, `sequence`, `options`) and call `answer_question` (MCP) or `AnswerQuestion` (A2A) with the exact `(taskId, attemptId, questionId, sequence, optionId)`. Stale or replayed sequences fail with `ErrApprovalReplay`.
- **`unknown` (Transport Loss / Timeout):** `unknown` means the worker may still be running. **NEVER** silently retry on the other route or reuse the same `requestId`/`contextId` (`ErrRouteConflict`).
  1. Confirm the worker process is stopped.
  2. Reconcile explicitly:
     ```bash
     agy-harness reconcile --task-id <a2aTaskId> --status cancelled --note "verified stopped" --state-file <STATE_FILE>
     ```
  3. Inspect any partial `changePackage` if needed, then submit a **new** task with a **new `requestId`**.

For exact MCP tool schemas, A2A 1.0 JSON-RPC payloads, and full `DelegationRequest`/`ResultManifest` fields, read `references/contract-and-tools.md`.
