<p align="center">
  <a href="https://antoni-czaplicki.github.io/matrix-mcp/">
    <img src="./docs/readme/logo.svg" width="96" alt="">
  </a>
</p>

<h1 align="center">Matrix MCP server</h1>

<p align="center">Read, search and send Matrix chats from Claude, ChatGPT and Codex, including encrypted rooms and bridged WhatsApp, Messenger, Instagram and Discord.</p>

<p align="center">
  <a href="https://antoni-czaplicki.github.io/matrix-mcp/">Website and setup guides</a> ·
  <a href="./docs/configuration.md">Configuration</a> ·
  <a href="https://github.com/Antoni-Czaplicki/matrix-mcp/issues/new">Report a problem</a>
</p>

This is a remote [Model Context Protocol](https://modelcontextprotocol.io) (MCP) server for [Matrix](https://matrix.org). You run it yourself. It logs in as its own Matrix device and gives an AI agent access to one Matrix account.

- **End-to-end encryption.** Built on [mautrix-go](https://github.com/mautrix/go). With your recovery key it verifies its device and imports the server-side key backup, so older history decrypts too.
- **Bridged chats.** Works with [mautrix](https://github.com/mautrix) bridges for WhatsApp, Messenger, Instagram, Discord, iMessage and other networks. It knows which network a chat belongs to and can run bridge bot commands.
- **Full-text search.** A local index that survives restarts and ignores diacritics, so `zolc` finds `żółć`.
- **Remote access.** Streamable HTTP with a bearer token for Claude Code, Codex and scripts, or OAuth 2.1 for Claude and ChatGPT connectors.

## <img src="./docs/readme/terminal.svg" alt=""> Quick start

You need **Docker** and a **Matrix account**. The published image is for `linux/amd64`. Create a settings file:

```bash
cat > matrix-mcp.env <<EOF
MATRIX_HOMESERVER=https://matrix.example.com
MATRIX_USER_ID=@me:example.com
MATRIX_PASSWORD=your-password
MATRIX_RECOVERY_KEY=your-recovery-key
PICKLE_KEY=$(openssl rand -hex 32)
MCP_BEARER_TOKEN=$(openssl rand -hex 32)
EOF
chmod 600 matrix-mcp.env
```

Open the file and replace the first four values. The recovery key lets the server read older encrypted messages; remove that line if you don't have one. Keep the file, because the server needs the same `PICKLE_KEY` after every restart. Then start the server:

```bash
docker run -d --name matrix-mcp --restart unless-stopped \
  --env-file matrix-mcp.env -p 127.0.0.1:8080:8080 -v matrix-mcp-data:/data \
  ghcr.io/antoni-czaplicki/matrix-mcp:latest
curl http://localhost:8080/healthz
```

The last command prints `ok` once the server is ready. Until then it prints the reason, such as an unreachable homeserver.

To use the server from another computer, put it behind HTTPS. For Claude and ChatGPT connectors, also add its public address to the settings file, for example `PUBLIC_URL=https://matrix-mcp.example.com`, and create the container again.

## <img src="./docs/readme/plug.svg" alt=""> Connecting clients

**[Claude](https://antoni-czaplicki.github.io/matrix-mcp/claude/).** Add a custom connector with the address `https://matrix-mcp.example.com/mcp`, then sign in with your Matrix username and password.

**[ChatGPT](https://antoni-czaplicki.github.io/matrix-mcp/chatgpt/).** In [Plugins](https://chatgpt.com/plugins), select the plus button, then **Add custom MCP server**. Enter the same address and choose OAuth.

**Claude Code**

```bash
claude mcp add --transport http -s user matrix https://matrix-mcp.example.com/mcp \
  --header "Authorization: Bearer $MATRIX_MCP_TOKEN"
```

**Codex** (`~/.codex/config.toml`)

```toml
[mcp_servers.matrix]
url = "https://matrix-mcp.example.com/mcp"
bearer_token_env_var = "MATRIX_MCP_TOKEN"
```

`MATRIX_MCP_TOKEN` is the value of `MCP_BEARER_TOKEN` from the settings file.

<details>
<summary>How OAuth sign-in works</summary>

OAuth needs `PUBLIC_URL` and a server that logs in with `MATRIX_PASSWORD`. The client registers itself and opens the server's consent page. Only the account the server runs as can sign in. The password is checked by logging in to the homeserver and immediately logging out again, so the homeserver's own rate limits apply. OAuth access tokens last an hour and refresh tokens 60 days (they rotate on use). Tokens are stored hashed.

</details>

## <img src="./docs/readme/wrench.svg" alt=""> Tools

| Task | Tools |
| --- | --- |
| Find and read | `list_rooms`, `get_room`, `read_messages`, `search_messages`, `get_message_context`, `backfill_room`, `wait_for_messages` |
| Write | `send_message`, `send_reaction`, `edit_message`, `delete_message`, `mark_read`, `set_typing` |
| Photos and files | `create_upload`, `send_file`, `download_media` |
| Manage rooms | `join_room`, `leave_room`, `invite_user`, `remove_user`, `create_room`, `update_room` |
| Status, bridges and raw access | `status`, `bridge_command`, `decrypt_events`, `matrix_api` |

[The tool reference](./docs/tools.md) describes each one. Messages sent to a bridged chat reach real people on WhatsApp, Messenger and the other networks.

## <img src="./docs/readme/sliders-horizontal.svg" alt=""> Limiting access

By default, a connected agent can use the whole Matrix account, and what it reads goes to the AI service you connect. These settings narrow that down:

- `ENABLED_TOOLS` offers only the tools you list, for example only the ones that read.
- `EXCLUDED_ROOM_IDS` hides chosen rooms from the tools and removes their messages from the search index.
- `DATABASE_KEY` encrypts the stored messages, search index and device keys.

Read [what each setting does and doesn't cover](./docs/configuration.md#limiting-tools) before you rely on it.

## <img src="./docs/readme/book-open.svg" alt=""> Documentation

- [Configuration](./docs/configuration.md): environment variables, access token login, tool limits and room exclusions
- [Operations](./docs/operations.md): health checks, updates, encrypted storage and migration
- [Tools](./docs/tools.md): what every tool does and how file uploads work
- [Evals](./docs/evals.md): measuring how well an agent answers questions through the server

## <img src="./docs/readme/git-pull-request.svg" alt=""> Contributing

1. [Report a bug or suggest an idea](https://github.com/Antoni-Czaplicki/matrix-mcp/issues/new).
2. Fork the repository and make the change in a branch.
3. Format the code with `gofmt` and run the checks below.
4. In the pull request, describe what changed and how you checked it.

```bash
CGO_ENABLED=1 go build -tags "goolm sqlite_fts5" .
CGO_ENABLED=1 go test -tags "goolm sqlite_fts5" ./...
# Vet and test encrypted FTS5 against the SQLCipher library linked into the image.
docker build --target test .
```

The `goolm` tag selects the pure-Go Olm implementation; `sqlite_fts5` enables full-text search.

---

<p align="center">
  <a href="./LICENSE">MIT License</a> · Not affiliated with the Matrix.org Foundation
</p>
