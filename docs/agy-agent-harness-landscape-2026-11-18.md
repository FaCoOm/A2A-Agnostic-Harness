# AGY integrations for agent harnesses: repository landscape

Research date: 18 November 2026. Scope: public repositories that let another agent harness delegate to Google Antigravity CLI (`agy`), expose it as a tool or provider, or communicate with a running AGY agent. This is a **best-effort catalog**, not an exhaustive census of GitHub. Projects change, may be forks, and may be missing from search indexes. Inclusion does not establish safety, maintenance, policy compliance, or endorsement.

## Assessment and policy context

The recurring implementation is `harness → plugin/skill or MCP server → local agy process → Google service → result`. A local CLI sign-in generally lets the AGY process authenticate, but the exact credentials and behavior depend on that installation. We did not inspect the user's machine or test account access. A second family lets separately running agents exchange messages, without necessarily starting `agy` for each task.

Google's [FAQ](https://antigravity.google/docs/faq/) says AGY headless mode (`agy -p`) is intended for direct scripting and CI, and wrapping it inside third-party coding agents or applications is **not supported under consumer plans**. An adjacent answer describes third-party software accessing Antigravity with an Antigravity login as a terms violation and says suspension or termination can result. Treat the first two tables as policy-sensitive for personal subscriptions; specific fact patterns and account enforcement are Google's decision. No source found establishes which integrations Google detects, a ban probability, or a grace period. MCP, ACP, a local subprocess, sandboxing, and the absence of direct token extraction do not in themselves establish permission.

Google also documents [`agy acp` for editor integration](https://antigravity.google/docs/ide/extensions/acp). An editor acting as an ACP client and an autonomous agent using another agent as a worker can have different policy implications; the ACP guide alone does not establish permission for every autonomous orchestration use case. The CLI's `agy acp` and the separately distributed [`agy_acp_server` registry binary](https://github.com/agentclientprotocol/registry/blob/main/antigravity-acp/agent.json) should not be assumed to be the same executable or implementation.

## Evidence labels

- **Code:** a relevant implementation source file was examined in this research. It is not a full audit.
- **README:** the repository's own documentation explicitly describes the feature; code execution and current behavior were not independently verified.
- **Lead:** a creator or third-party report identified the project; verify its repository and implementation before relying on it.

Repositories below are separate URLs, not necessarily independent implementations. Shared names, forks, and copied plugin designs do not imply independent maintenance.

## Claude Code and multi-harness delegation

| Repository | Calling host(s) and category | Mechanism and distinguishing features | Evidence |
|---|---|---|---|
| [fengshao1227/ccg-workflow](https://github.com/fengshao1227/ccg-workflow) | Claude Code; multi-agent orchestration | Go `codeagent-wrapper` selects `agy`, builds `--output-format stream-json -p`, optionally supplies workspace, session and permissions. Claude controls routing. [Backend source](https://github.com/fengshao1227/ccg-workflow/blob/main/codeagent-wrapper/backend.go). | Code |
| [simplybychris/antigravity-plugin-cc](https://github.com/simplybychris/antigravity-plugin-cc) | Claude Code; plugin and shell runner | Commands route through a runner subagent and `agy-run.sh` to `agy -p`; uses installed AGY and local auth. | README |
| [Idun-Group/antigravity-plugin-cc](https://github.com/Idun-Group/antigravity-plugin-cc) | Claude Code; plugin | Headless `agy -p` delegation, review, background jobs, cancellation and resume; documents log-based error handling. Its model-flag discussion may reflect an older AGY version. | README |
| [btli/antigravity-plugin-cc](https://github.com/btli/antigravity-plugin-cc) | Claude Code; review/delegation plugin | Rebrands a Gemini plugin for `agy`; job tracking, conversation resume and review worktree isolation are documented. | README |
| [petems/antigravity-plugin-cc](https://github.com/petems/antigravity-plugin-cc) | Claude Code; review/delegation plugin | Describes a stream-JSON stdin/stdout headless process, event parsing, background work and review gate. Its assertion that AGY has no ACP mode conflicts with [Google's current ACP guide](https://antigravity.google/docs/ide/extensions/acp); treat as version-sensitive. | README |
| [AllanHarlen/cc-antigravity-plugin](https://github.com/AllanHarlen/cc-antigravity-plugin) | Claude Code and Codex; shared runner | Collects selected context, invokes local AGY, exposes model/task options and parallel work; documents structured output, timeouts and logging. | README |
| [iicmaster/antigravity-plugins](https://github.com/iicmaster/antigravity-plugins) | Claude Code and Codex; plugin | Describes Claude commands and a Codex MCP server for AGY review/rescue. | README |
| [contrapuntal/ask-antigravity](https://github.com/contrapuntal/ask-antigravity) | Claude Code, Codex, OpenCode, Pi, Copilot CLI; shared adapter | Reviews use stream-JSON stdin; tasks use print mode with prompt in a temporary workspace file and output markers. README notes review instructions alone do not disable tools. | README |
| [davdittrich/delegate-agy](https://github.com/davdittrich/delegate-agy) | Claude Code; shell bridge and skill | `agy-bridge` wraps AGY by task type, with sandbox and temporary instruction files. Also supplies a Gemini CLI compatibility shim for other frameworks. Prompt instructions are advisory; confirm actual permission enforcement. | README |
| [xiaolai/cc-suite](https://github.com/xiaolai/cc-suite) | Claude Code, Codex and AGY; suite | Documents a Claude-to-AGY headless runner, job tracking and session resume, plus AGY-to-Claude MCP integration and shared project configuration. | README |
| [greenpolo/cc-multi-cli-plugin](https://github.com/greenpolo/cc-multi-cli-plugin) | Claude Code; multi-provider plugin | Advertises provider switching and named workers including AGY. Provider-specific invocation and auth modes require per-version inspection. | README |
| [Coreho/agent-bridge](https://github.com/Coreho/agent-bridge) | Claude Code; MCP adapter registry | Local MCP server exposes generic CLI discovery and delegation tools; AGY is one of several registered CLI adapters. | README |

## MCP servers and Codex-focused adapters

| Repository | Intended clients | Mechanism and scope | Evidence |
|---|---|---|---|
| [tphakala/agy-mcp](https://github.com/tphakala/agy-mcp) | MCP clients including Claude Code | AGY MCP server with asynchronous supervision and completion notification. Check its current tools and supported versions. | README |
| [Boulea7/agy-mcp](https://github.com/Boulea7/agy-mcp) | Claude Code, Codex and other MCP clients | FastMCP stdio tools and skill bundles share a bridge, adapter, supervisor and safety layer; documents `agy --print`, background jobs, session handling and worktree option. | README |
| [Yalkowni/antigravity-mcp](https://github.com/Yalkowni/antigravity-mcp) | Claude Code and MCP clients | Local MCP server delegates prompts and reviews to installed AGY; advertises background jobs and subscription sign-in. | README |
| [Walapalam/agy-mcp](https://github.com/Walapalam/agy-mcp) | MCP clients, including OpenClaw and Hermes | Advertises AGY exposed as an MCP tool; inspect implementation, lifecycle and auth before use. | README |
| [Zythenth/black-gravity](https://github.com/Zythenth/black-gravity) | Codex, Claude Code, OpenCode and MCP clients | Local MCP server routes tasks to AGY with isolated project copies and result review; repository distinguishes registration checks from actual model execution. | README |
| [irrumi/antigravity-plugin-codex](https://github.com/irrumi/antigravity-plugin-codex) | Codex | Delegates coding and reviews to AGY in isolated workspaces; documents returning a diff for inspection. | README |
| [thomaswitt/mcp-agents](https://github.com/thomaswitt/mcp-agents) | MCP clients | Provider-specific MCP adapter; documentation describes an AGY CLI-backed provider alongside Codex and Claude providers. Check current provider names and flags. | README |
| [sanoval/agent-bridges](https://github.com/sanoval/agent-bridges) | Claude Code; configuration and role templates | Configures external `tphakala/agy-mcp` and, optionally, OpenAI's Codex plugin. This is a workflow/configuration layer, not a separate AGY runtime. | README |
| [HelloiOS2014/codex-agent-bridge](https://github.com/HelloiOS2014/codex-agent-bridge) | Codex; skill-driven CLI bridge | Describes an Antigravity bridge using CLI-driven skills; its shipped bridge does not use MCP. Inspect its runner and permissions before adoption. | README |

## OpenCode and provider adapters

| Repository | Host and design | Evidence |
|---|---|---|
| [chigarow/antigravity-for-opencode](https://github.com/chigarow/antigravity-for-opencode) | OpenCode plugin that describes running AGY as an isolated subagent for delegated work. | README |
| [river-gold/opencode-agy-plugin](https://github.com/river-gold/opencode-agy-plugin) | OpenCode plugin/provider routing prompts to AGY; advertises output-delta extraction. Provider-style routing creates a different context and lifecycle mapping from a single delegated review. | README |
| [Changhochien/opencode-antigravity-cli](https://github.com/Changhochien/opencode-antigravity-cli) | OpenCode/OpenChamber provider and subagent, with AGY models shown in the model picker; inspect how the provider starts AGY and handles sessions. | README |

## Peer messaging and adjacent approaches

| Repository | Relationship to AGY | Why it is distinct |
|---|---|---|
| [vbcherepanov/a2abridge](https://github.com/vbcherepanov/a2abridge) | Documents AGY MCP configuration as best effort; Claude/Codex and other agents can participate in an A2A mesh. | MCP connects each host to a local bridge; bridges exchange A2A tasks and messages. It does not necessarily launch an AGY process per request. An idle agent may require a prompt, nudge or worker to act. Verify actual interoperability and policy for the exact workflow. |
| [normcrandall/local-agent-bridge](https://github.com/normcrandall/local-agent-bridge) | Describes a local MCP collaboration bridge for Claude, Codex and Antigravity. | Shared coordination is different from a single host invoking `agy -p`; inspect its available launchers and trust boundaries. |
| [vacuityv/codex-plugin-antigravity](https://github.com/vacuityv/codex-plugin-antigravity) | AGY is the host which can invoke Codex. | Reverse direction: AGY → Codex, so it does not prove another harness invokes AGY. |

## Additional leads requiring source verification

The following are useful search leads, not verified implementation assessments: [IlleJiViN/codex-antigravity-subagent](https://github.com/IlleJiViN/codex-antigravity-subagent), [yuting0624/antigravity-for-claude-code](https://github.com/yuting0624/antigravity-for-claude-code), [Pranavraut033/claude-code-agy-worker](https://github.com/Pranavraut033/claude-code-agy-worker), and [iambashar/agent-intercom](https://github.com/iambashar/agent-intercom). They were found through public community reports; existence, current implementation, maintenance and suitability require direct inspection. See the [Codex plugin announcement](https://www.reddit.com/r/GoogleAntigravityCLI/comments/1vcpul4/i_built_a_codex_plugin_that_delegates_tasks_to/), [Claude worker discussion](https://www.reddit.com/r/google_antigravity/comments/1ubr67l/using_the_antigravity_cli_agy_as_a_subagent/), and [intercom discussion](https://www.reddit.com/r/ClaudeMCP/comments/1xc2ujs/i_made_claude_code_codex_and_gemini_message_each/).

## Technical comparison

```text
CLI plugin:    Claude/Codex → skill or command → spawn agy → capture result
MCP bridge:    host → MCP stdio server → job supervisor → spawn agy
Provider:      host model interface → adapter → AGY session/output translation
Peer mesh:     running AGY agent → local bridge → peer task/message → another agent
Editor ACP:    supported editor → ACP JSON-RPC → Google AGY ACP agent
```

The choices differ in process ownership and state. A one-shot process is easy to reason about but can lose conversational context. A background supervisor tracks job IDs, output, cancellation and timeouts, but adds local state and recovery work. Provider adapters must translate tool use, partial output and conversation history without silently presenting incomplete results as complete. Peer meshes need delivery semantics, peer identity and an active recipient. Worktrees help keep competing edits apart, but do not replace filesystem sandboxing or approval decisions.

For evaluation, inspect: exact AGY command and environment inheritance; whether prompts are visible in process arguments or persisted to logs/files; session resume behavior; file/network and terminal permissions; duplicate retries after ambiguous completion; timeout and process cleanup; package provenance; and treatment of secrets. Verify vendor claims such as “read-only” with the actual sandbox/permission configuration. Redaction and prompt instructions are imperfect safeguards.

## Detection, quota and evidence limits

The AGY process can make authenticated provider requests, and usage may consume the applicable plan's quota. Google could potentially observe account-associated requests, usage patterns and whatever metadata or context the CLI transmits. We found no authoritative public disclosure of CCG-specific detection, local process-tree collection, a ban threshold, or probability of enforcement. A rate limit or login error alone does not prove a policy sanction. Local MCP/stdio traffic itself is not internet traffic, but AGY's hosted model calls can transmit prompts and selected context to Google.

For a consumer-plan architecture, prefer the documented Google interfaces and ask Google to confirm any custom automated orchestration arrangement. For third-party agent integration Google's FAQ recommends Gemini Enterprise or Google AI Studio API credentials; check the relevant product terms and separate billing. Do not assume any listed repository's claim of subscription compatibility is a policy approval.

## Method and limitations

Searches combined GitHub and web queries for `agy`, Antigravity, Claude Code, Codex, OpenCode, MCP, plugins, bridges and subagents, followed by inspection of repository pages and the CCG backend source. Google FAQ and its ACP guide were checked for policy and official integration context. This report contains repository-author descriptions unless labelled Code; it is not a security audit, legal determination, live compatibility test, or guarantee of coverage. Repository pages on moving branches are time-sensitive. Pin a release or commit and reassess before implementation.
