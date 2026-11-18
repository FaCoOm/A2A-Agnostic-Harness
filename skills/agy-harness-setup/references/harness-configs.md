# Harness Client Configuration Templates

Replace `<BIN_PATH>`, `<WORKSPACE_ID>`, `<TARGET_REPO>`, and `<STATE_FILE>` with absolute paths. On Windows JSON/TOML, use forward slashes (`C:/...`) or escaped backslashes (`C:\\...`).

## OpenCode (`opencode.json` or `~/.config/opencode/opencode.json`)

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "agy-harness": {
      "type": "local",
      "command": [
        "<BIN_PATH>",
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ],
      "enabled": true
    }
  }
}
```

## Claude Code (`.mcp.json` or `claude mcp add`)

```json
{
  "mcpServers": {
    "agy-harness": {
      "command": "<BIN_PATH>",
      "args": [
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ]
    }
  }
}
```

CLI registration:

```bash
claude mcp add --transport stdio agy-harness -- \
  <BIN_PATH> serve-mcp --worker agy --workspace-id <WORKSPACE_ID> --repo <TARGET_REPO> --state-file <STATE_FILE>
```

## OpenAI Codex CLI (`~/.codex/config.toml`)

```toml
[mcp_servers.agy-harness]
command = "<BIN_PATH>"
args = [
  "serve-mcp",
  "--worker", "agy",
  "--workspace-id", "<WORKSPACE_ID>",
  "--repo", "<TARGET_REPO>",
  "--state-file", "<STATE_FILE>"
]
```

## Cursor / Windsurf / Antigravity (`.cursor/mcp.json` / `mcp_config.json`)

```json
{
  "mcpServers": {
    "agy-harness": {
      "command": "<BIN_PATH>",
      "args": [
        "serve-mcp",
        "--worker", "agy",
        "--workspace-id", "<WORKSPACE_ID>",
        "--repo", "<TARGET_REPO>",
        "--state-file", "<STATE_FILE>"
      ]
    }
  }
}
```

## A2A 1.0 Shared Daemon (`serve-a2a`)

Start daemon:

```bash
<BIN_PATH> serve-a2a \
  --worker agy \
  --addr 127.0.0.1:8080 \
  --workspace-id <WORKSPACE_ID> \
  --repo <TARGET_REPO> \
  --token "<BEARER_SECRET>" \
  --state-file <STATE_FILE>
```

Required HTTP headers for `/a2a` and `/a2a/stream`:
- `A2A-Version: 1.0`
- `Authorization: Bearer <BEARER_SECRET>` (when `--token` is set)
- Agent Card discovery: `GET /.well-known/agent-card.json`
