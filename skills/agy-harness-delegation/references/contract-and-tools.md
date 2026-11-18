# Contract, MCP Tools & A2A 1.0 Reference

## MCP Tools (`serve-mcp`, protocolVersion `2024-11-05`)

| Tool | Arguments | Notes |
|---|---|---|
| `delegate_task` | `requestId` (req), `instructions` (req), `route` (`"acp"`\|`"a2a"`), `contextId`, `operation` (`"review"`\|`"implement"`\|`"validate"`), `workspaceId`, `baseCommit`, `policyProfile`, `validationProfile`, `model`, `workerId` | Defaults: `route="acp"`, `operation="review"`, `policyProfile="read-only-review"`, `validationProfile="none"`. Keep `route="acp"` on `serve-mcp`. |
| `get_task` | `taskId` (req) | Returns `TaskRecord` (`status`, `questions`, `manifest`). |
| `cancel_task` | `taskId` (req) | Cancels in-flight execution and verifies worker stop. |
| `answer_question` | `taskId`, `attemptId`, `questionId`, `sequence` (int), `optionId` (all req), `approved` (bool) | Resolves sequence-bound `input-required` prompt. |
| `get_artifact` | `taskId` (req) | Returns `executionStatus`, `validationStatus`, `acceptanceStatus`, `changePackage`, `validationReport`, `summary`. |

## A2A 1.0 HTTP/JSON-RPC 2.0 + SSE (`serve-a2a`)

Headers required on `POST /a2a` and `GET /a2a/stream`:
- `A2A-Version: 1.0`
- `Authorization: Bearer <token>` (when `--token` is configured)

### `SendMessage` Request Payload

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
            "requestId": "req-impl-001",
            "operation": "implement",
            "workspace": {
              "id": "my-repo",
              "baseCommit": "<40-char-or-7+-hex-sha>"
            },
            "instructions": "Implement feature X and add unit tests.",
            "model": "gemini-3.8-flash",
            "policyProfile": "workspace-patch",
            "validationProfile": "git-diff-check",
            "retentionPolicy": "always-clean",
            "deliverables": ["summary", "patch", "validation-report", "result-manifest"]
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

Other A2A 1.0 JSON-RPC methods:
- `GetTask`: `{"id": "<taskId>"}`
- `CancelTask`: `{"id": "<taskId>"}`
- `AnswerQuestion`: `{"taskId": "...", "attemptId": "...", "questionId": "...", "sequence": 1, "optionId": "allow_once", "approved": true}`
- SSE stream: `GET /a2a/stream?taskId=<taskId>` emits `event: task-update` with `TaskEvent` JSON until terminal state.

## Worker Defaults (`pkg/harnesskit`)

- `agy`: default model `"gemini-3.8-flash"`; policy modes: `read-only-review` → `default`, `workspace-patch` → `accept-edits`, `extension-standard` → `auto`.
- `opencode`: default model `"omniroute/auto"`; policy modes: `read-only-review` → `plan`, `workspace-patch` → `build`, `extension-standard` → `build`.

## Three-Axis Status Model (`development.result.v1`)

- `executionStatus`: `pending`, `working`, `input-required`, `completed`, `failed`, `cancelled`, `unknown`
- `validationStatus`: `not-run`, `passed`, `failed`
- `acceptanceStatus`: `pending`, `accepted`, `rejected`
