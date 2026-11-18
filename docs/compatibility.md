# AGY Compatibility & Milestone 0 Qualification Matrix

Recorded: 18 November 2026  
Host OS: `windows/amd64` (Windows 11)  
Go Toolchain: `go1.26.1 windows/amd64`  
Target Worker Binary: `C:\Users\Fate_Conqueror\AppData\Local\agy\bin\agy.EXE` (`1.5.10`)

## Verified Protocol & Runtime Matrix

| Capability | Route | Result | Verified Evidence / Notes |
|---|---|---|---|
| `initialize` handshake | `agy acp --stdio` | **PASS** | `protocolVersion: 1`, `agentInfo: {"name":"Antigravity ACP Server","version":"1.5.10"}` |
| Advertised capabilities | `agy acp --stdio` | **PASS** | `loadSession: true`, `promptCapabilities: {image: true, audio: false, embeddedContext: true}`, `sessionCapabilities: {resume, close, load, list, additionalDirectories}` |
| Auth methods & tier | `agy acp --stdio` | **PASS** | Advertises `oauth-personal`, `oauth-business`, `gemini-api-key`, `agent-platform`; verified active tier `g1-ultra-tier` (`Google AI Ultra`) |
| `session/new` (`--include-default-customizations=false`) | `agy acp --stdio` | **PASS** | Returned `sessionId`, `18` models, `4` modes (`default`, `accept-edits`, `auto`, `plan`), `3` config options (`model`, `thought_level`, `mode`) |
| `session/new` (default `.agents/` scan enabled) | `agy acp --stdio` | **SLOW / TIMEOUT RISK** | Scanning 150+ ECC files under `.agents/` delayed `session/new` beyond 6s; worker profile sets `--include-default-customizations=false` |
| `session/set_config_option` (`model`) | `agy acp --stdio` | **PASS** | Switched `model` to `gemini-3.8-flash`; confirmed via response and `config_option_update` |
| `session/prompt` streaming | `agy acp --stdio` | **PASS** | Received `available_commands_update`, `session_info_update`, `agent_message_chunk` (`PONG`), `usage_update`, `stopReason: end_turn` |
| End-to-end Direct ACP delegation (`delegate --route acp`) | `agy acp --stdio` | **PASS** | Detached worktree on `0fc17dc`; `agySessionId: 36e2f832-01fb-4587-bf32-d109ba3cba38`, `model: gemini-3.8-flash`, `executionStatus: completed`, summary `ACP_LIVE_OK` |
| End-to-end AGY-backed A2A 1.0 delegation (`serve-a2a` + `--route a2a`) | `A2A 1.0 -> ACP -> agy` | **PASS** | `/.well-known/agent-card.json` (`1.0`) + Bearer auth + `SendMessage`; `agySessionId: 9928ffd4-100f-4a17-a87a-b25fa9798f3c`, `executionStatus: completed`, summary `A2A_LIVE_OK` |
| Milestone 2 Direct ACP controlled edit (`implement` + `workspace-patch` + `git-diff-check`) | `agy acp --stdio` | **PASS** | Detached worktree on `625f74f`; `a2aTaskId: task-315d62ace35f4886`, `agySessionId: 1bf06e8f-e76d-4252-a775-d3b09564578d`; created `MILESTONE2_NOTE.md` (`sha256: 92fab68528104a75c7575a0173336f022e876251c34d122d5cf85c1a7fb8cdca`), `git diff --check` passed (42ms), `apply-patch --dry-run` verified clean against `625f74f`, main checkout untouched |
| Milestone 3 A2A 1.0 controlled edit (`serve-a2a` + `delegate --route a2a` + `implement`) | `A2A 1.0 -> ACP -> agy` | **PASS** | Detached worktree on `625f74f`; `a2aTaskId: task-fcc53c4a0de6abb4`, `agySessionId: e632b11d-2d56-45d7-acc9-3388a846da71`; created `MILESTONE3_NOTE.md` (`sha256: 20516fddc786ca8737c6f0f7c778e7b0af0244ffbbe221645b8f076c00a97994`), `git diff --check` passed (32ms), `apply-patch --dry-run` verified clean against `625f74f`, main checkout untouched |
| Milestone 4 second ACP worker qualification (`qualify --worker opencode`) | `opencode acp --pure` | **PASS** | `OpenCode` `1.19.5` (`protocolVersion: 1`, `authMethods: ["opencode-login"]`, `sessionId: ses_e1312ea22ffeqh2GXG8vSTsVY6`); wrapped `.cmd` via `cmd.exe /c` in `harnesskit.ResolveOSCommand` |
| Milestone 4 live OpenCode ACP delegation (`delegate --worker opencode --route acp`) | `opencode acp --pure` | **PASS** | Detached worktree on `352179d`; `agySessionId: ses_e131276c1ffeR8IkyZk06JKjJ0`, `model: omniroute/auto`, `executionStatus: completed`, `durationMs: 16607`, summary `OPENCODE_LIVE_OK` |
| Milestone 4 MCP stdio façade (`integrations/mcp`) | MCP JSON-RPC 2.0 | **PASS** | Tested `initialize`, `tools/list`, and all 5 tools (`delegate_task`, `get_task`, `cancel_task`, `answer_question`, `get_artifact`) at 84.3% statement coverage |
| Milestone 4 outbound guardrails & state snapshots | `coordinator` / `store` | **PASS** | Enforces `MaxDelegationDepth`, `AllowedDestinations`, `CorrelationRecord`, and atomic `CreateSnapshot` / `RestoreSnapshot` |
| Large NDJSON line parsing (>130KB) | `agy acp --stdio` | **MITIGATED** | `available_commands_update` exceeds 64KB default scanner limit; `internal/acp` uses `bufio.Reader` up to 16 MB |
| Native Windows `a2a-serve` binary | A2A external | **UNSUPPORTED / NOT PRESENT** | `a2a` / `a2a-serve` not installed; upstream does not support native Windows serving; harness implements A2A 1.0 natively in `internal/a2a` |
| Windows child process cleanup | OS / Process Tree | **MITIGATED** | Uses `taskkill /T /F /PID <pid>` on Windows during `Close()`/`Cancel()` teardown |

## Reproducing Live Qualification

```powershell
go run ./cmd/agy-harness qualify --worker agy --cwd ./docs
go run ./cmd/agy-harness qualify --worker opencode --cwd ./docs
```
