# AGY delegation: architecture and development plan

Status: **Milestones 0–4 implemented & live-qualified** (18 November 2026) across `agy 1.5.10` and `opencode 1.19.5`. See [compatibility.md](compatibility.md) and [pkg/harnesskit](../pkg/harnesskit/kit.go). This plan supersedes the A2A-first recommendations in the [historical brief](../.agents/project-brief.md); the [repository landscape](agy-agent-harness-landscape-2026-11-18.md) remains background research.

## Goal and boundaries

Enable a primary harness to delegate bounded work to an AGY worker through either direct ACP or an AGY-backed A2A endpoint. The primary harness retains responsibility for task selection, supervision, review, and acceptance. The two routes are alternatives at the caller boundary, not required sequential layers.

```text
Primary harness -- ACP client -- stdio --> agy acp --> AGY
       |
       +-- A2A client --> AGY-backed A2A endpoint --> AGY
                              (may use ACP internally)
```

Google documents [`agy acp`](https://antigravity.google/docs/cli/acp/) as an ACP interface. The sources reviewed do not establish a native AGY A2A endpoint; an endpoint backed by AGY must be discovered or built and qualified. The CLI headless interface is a different integration, not the default transport for this plan.

The initial primary harness, client capabilities, target deployment, account permissions, language, and required timing of A2A support are **open decisions**. Direct ACP is the recommended first qualification for a local caller, not a permanent mandatory default. A2A is a planned target route, but its implementation order must follow the actual caller requirement. No adapter is needed if the chosen harness already provides the required client behavior.

## CCG-inspired workflow

Borrow CCG's lead/worker separation, task routing, focused specialist instructions, supervision, session tracking, and result review. The lead supplies a specific objective, relevant context, workspace and allowed actions; the worker returns a result for independent acceptance. CCG's inspected [AGY backend](https://github.com/fengshao1227/ccg-workflow/blob/2f12cc5f7862437e46ff498ad844ca62c65e77aa/codeagent-wrapper/backend.go) uses headless `agy -p` and streaming JSON, so it is a workflow reference rather than evidence that CCG implements either route here.

## Common execution contract

Define the smallest application-level contract the selected caller needs; reuse the protocol's existing wire types. Both routes should convey equivalent user-visible semantics where their tested capabilities permit, while reporting unsupported features rather than claiming parity.

| Concern | Initial requirement |
| --- | --- |
| Assignment | Objective, relevant context, authorized workspace, requested output and limits. |
| Identity | Separate request, execution attempt, selected route, workspace and runtime session IDs; retain protocol-specific IDs separately. |
| Progress | Surface streamed progress and permission or clarification requests when supported. |
| Result | Record execution outcome separately from validation outcome and the lead's acceptance; include observed artifacts and checks. Transport loss yields an unknown outcome until reconciled, not success. |
| Continuation | Preserve a session and its workspace only when continuation is actually supported; disclose a reset or restoration failure. |
| Ownership | One execution owner per workspace context; independent concurrent edits use separate workspaces. A worktree is not a security sandbox. |
| Cancellation | Stop the defined execution scope and report whether stopping was verified. Cancellation does not roll back side effects. |

Select a route before dispatch. A timeout, disconnect, or uncertain cancellation does **not** authorize a silent retry on the other route: treat the original attempt as potentially running, reconcile the process or remote task and workspace, then explicitly create a linked new attempt if appropriate. Never assume protocol, AGY, and conversation session IDs are interchangeable. Prevent late results or background activity from changing an accepted result.

Apply least-privilege workspace, process, network, credential and approval controls appropriate to the deployment. Prompt instructions alone are not enforcement. Check the applicable account terms before autonomous third-party orchestration; [Google's FAQ](https://antigravity.google/docs/faq/) distinguishes supported uses and warns of restrictions on consumer accounts.

## Development milestones

Each milestone is proposed work, not a claim of existing implementation. Record exact versions, operating system, configuration, evidence and failures in a compatibility report. Use real AGY for qualification; mocks supplement but cannot replace it.

### 0. Decide the first integration and qualify access

1. Identify the primary harness, local versus remote execution, its existing ACP/A2A client capabilities, target OS, and whether both routes are required in the first release.
2. Confirm permitted account and authentication arrangements for the intended use. Do not treat the protocol as authorization.
3. Pin the AGY version, chosen route and client. For direct ACP, verify `agy acp` initialization, advertised capabilities, credentials, workspace, model availability, a read-only prompt and streamed updates. If A2A is selected first, qualify the endpoint and its AGY integration instead; test ACP internally only if that endpoint uses it.
4. Test actual approval and denial, continuation/restoration where advertised, and cancellation, including child processes and background work. On Windows, qualify executable resolution, quoting, Unicode and long prompts, protocol/diagnostic stream separation, and process-tree ownership rather than assuming parent termination is enough. Verify actual read-only enforcement; workspace separation alone does not enforce it.

**Exit:** a recorded capability matrix and reproducible real-runtime results; unsupported or untestable behavior and its impact are explicit. If account access or a primary harness is unavailable, record the blocker and do not claim this gate passed.

### 1. Deliver the first selected route

For a local ACP-first implementation, use the primary harness's existing client when adequate; otherwise implement the smallest client integration using a suitable official SDK. Provide bounded task submission, progress, supported permission handling, cancellation, distinct attempts and reviewable results. Define the minimum local task record and workspace ownership needed by that harness. Do not create an A2A service merely to use direct ACP.

If A2A is required first, qualify an AGY-backed endpoint instead. Assess existing endpoint or bridge choices against the common contract before writing a custom service. Where a bridge uses ACP internally, that dependency is private to that route. Authenticate and authorize the endpoint as appropriate to its exposure. The reviewed [`a2a-serve`](https://github.com/a2aproject/a2a-serve) documentation does not establish native Windows server support; qualify its deployment platform separately.

**Exit:** the chosen real caller submits a bounded repository-review task to real AGY, observes progress, exercises supported approval and cancellation, and receives a result whose execution status and evidence can be inspected independently. Missing optional protocol capabilities are reported, not simulated.

### 2. Add controlled edits and reliability

1. Pin the base revision and allocate an isolated writable workspace per independent execution context; establish a clear retention and cleanup policy.
2. Return a change package including new, modified, deleted and binary files, plus observed validation results and explicit checks not run. The primary harness reviews and applies it.
3. Exercise lost connections, duplicate submissions, crashes, stale completions, permission replay, session restoration failure, output limits and cancellation of descendants. Reconcile uncertain execution rather than rerun it automatically.
4. Establish task persistence and duplicate-admission behavior where the selected deployment requires them; describe the actual guarantee rather than promising exactly-once side effects.

**Exit:** a patch applies to its recorded base, validation evidence matches observed results, independent edits do not share a mutable workspace, and failure cases produce accurate outcomes without unintended duplicate execution. Runtime isolation is tested separately from worktree separation.

### 3. Qualify the other route

Implement or configure the second route when its caller is in scope. Test with an independent compatible client, pin the advertised protocol version, verify progress, supported approval mapping, task retrieval, cancellation, authorization and result semantics, and record differences from the first route. For an A2A service run applicable protocol conformance tests in addition to real AGY tests; protocol conformance alone does not prove worker compatibility.

**Exit:** both requested caller-facing routes can independently delegate a real bounded AGY task and report equivalent verified outcomes where supported. No cross-route session migration or automatic failover is claimed without specific tests.

### 4. Extract shared infrastructure only when proven

Keep one repository and narrow interfaces initially. Extract a reusable harness kit or second repository only after a second independently working worker demonstrates genuinely shared task, workspace, result and failure-handling requirements. Reverse delegation from AGY to other workers is separate future scope.

**Exit:** a second working worker demonstrates concrete shared boundaries and the extracted components retain their existing integration tests.

## Estimates and dependencies

Earlier planning suggested **76–144 active engineering hours** for local qualification, an ACP MVP, and reliability work, plus **32–72 hours** for an A2A interface. These are rough, unvalidated estimates, not commitments; scope, the primary harness, operating system, existing clients, policy approval, and actual runtime results can change them substantially. Do not add them to the older **300–530-hour** estimate: that was a different, supported A2A-service scope including authentication, persistence, isolation, approvals, recovery, artifacts and release testing.

The practical next step is milestone 0: establish the actual caller, authorization, and real AGY capabilities before choosing implementation language or committing to a route-specific adapter.
