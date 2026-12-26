# Configuration

The server reads its settings from environment variables. Provide either a password or an access token for a dedicated Matrix device. If you can, run the server on the same network as the homeserver.

| Variable | Required | Notes |
| --- | --- | --- |
| `MATRIX_HOMESERVER` | | Homeserver URL. Default `http://matrix-synapse:8008` |
| `MATRIX_USER_ID` | yes | e.g. `@me:example.com` |
| `MATRIX_PASSWORD` | one of these | Logs into the Matrix account. Later starts reuse the saved session, or log in to the same device if the homeserver no longer accepts it |
| `MATRIX_ACCESS_TOKEN` | one of these | Access token for a dedicated Matrix device, for example a [MAS compatibility token](https://element-hq.github.io/matrix-authentication-service/reference/cli/manage.html#manage-issue-compatibility-token) |
| `MATRIX_RECOVERY_KEY` | | Recovery (SSSS) key. Verifies the device and imports the key backup so old messages decrypt |
| `PICKLE_KEY` | yes | Protects Matrix crypto objects and the saved Matrix session. Keep the same value to preserve the device |
| `DATABASE_ENCRYPTION` | | Set to `required` to make startup fail when `DATABASE_KEY` is missing |
| `DATABASE_KEY` | for encrypted storage | Independent 32-byte random key encoded as 64 hex characters. Setting it enables SQLCipher |
| `MCP_BEARER_TOKEN` | yes | Static client token, at least 32 characters |
| `PUBLIC_URL` | for OAuth | Public base URL, e.g. `https://matrix-mcp.example.com`. Enables OAuth for custom connectors in password mode |
| `TZ` | | Time zone for date filters without an explicit offset, e.g. `Europe/Warsaw` |
| `BACKFILL_PER_ROOM` | | Messages indexed per room on first start. Default 200 |
| `ENABLED_TOOLS` | | Comma-separated tool names to offer, e.g. `send_message,read_messages`. Empty offers every tool |
| `EXCLUDED_ROOM_IDS` | | Comma-separated, case-sensitive Matrix room IDs starting with `!`. Empty leaves all rooms available |
| `BRIDGE_BOT_USER_IDS` | | Additional comma-separated bot Matrix user IDs to recognize when room exclusions are configured. Invalid IDs are rejected at startup |
| `BRIDGE_COMMAND_PREFIXES` | | Additional comma-separated, case-insensitive command prefixes to block when room exclusions are configured, such as a custom prefix that doesn't start with `!` |
| `DATA_DIR`, `LISTEN_ADDR`, `DEVICE_NAME` | | Defaults `/data`, `:8080`, `Matrix MCP` |

## Homeservers with password login disabled

Set `MATRIX_ACCESS_TOKEN` instead of `MATRIX_PASSWORD`. The server checks that the token belongs to `MATRIX_USER_ID` and reads its device ID from Matrix. Use a new device dedicated to this MCP instance with no published keys, or a token for the same device already stored in `DATA_DIR/matrix-mcp.db`. Keep the data directory for later starts, and use a fresh data directory for a different account or device. A replacement token must belong to the same account and device. `DEVICE_NAME` only applies when the server logs in with a password.

Use a long-lived token or replace it before expiry and restart the MCP server. Leave `PUBLIC_URL` unset and use the separate `MCP_BEARER_TOKEN` to connect clients. The built-in OAuth consent screen uses Matrix password login.

## Limiting tools

Set `ENABLED_TOOLS=send_message,read_messages,wait_for_messages` and restart to offer only those tools. Clients can't list or call the others. Startup fails if a name doesn't exist or belongs to a tool that room exclusions turn off. The list applies to every client of the server. It doesn't limit which rooms the enabled tools can use.

It also doesn't limit everything an enabled tool can do. Without `EXCLUDED_ROOM_IDS`, `send_message` and `send_file` (through its caption or file name) can still send commands to bridge bots if the account has access to them. `matrix_api` can do almost everything the other tools do. `get_room` and `join_room` return a preview of the room's latest message. Use `EXCLUDED_ROOM_IDS` for room and bridge restrictions.

## Room exclusions

Set `EXCLUDED_ROOM_IDS='!private:example.org,!other:example.org'` and restart to apply the policy. Use each room's actual Matrix ID, including serverless IDs in newer room versions. Excluded rooms are omitted from MCP listings, invites, searches and waits, and the server skips indexing their history and live messages. On startup it deletes their saved messages, FTS entries, activity previews and backfill markers in one transaction. This is a logical purge of the MCP index. The Matrix state and crypto stores can retain room state, member profiles (including display names and avatars) and inbound Megolm sessions in `matrix-mcp.db`. Old database pages and backups may still hold data.

With exclusions configured, `matrix_api`, `bridge_command`, `decrypt_events` and the raw-event argument to `download_media` are unavailable. Downloads from events fetched by ID in a permitted room still work. Sends, edits and file messages are blocked in rooms that contain a known bridge bot without matching bot-authored portal state. Ordinary messages are still available in bridged chat portals. Command-like bodies starting with `!` or a configured additional prefix are blocked in every room, including after a reply quote, because bridges also accept commands from rooms that only contain their ghosts. `invite_user` and `create_room` reject known bridge bots and recognized bridge ghosts such as `@whatsapp_…`, `@meta_…` or `@_discord_…`, so the MCP can't open new management rooms or ask a bridge to create new portals. Aliases in those bridge namespaces, such as `#telegram_…`, `#irc_…` or `#_discord_…`, are rejected before lookup because resolving or joining one can make a bridge create a portal. A joined room’s bridge alias works when the cached claim is unique and your homeserver lists the alias for that room. For other cases, including bridge aliases hosted on a different homeserver, use the room ID. Custom bots, ghosts and aliases with other patterns aren't recognized. List custom bot accounts in `BRIDGE_BOT_USER_IDS` and non-`!` command prefixes in `BRIDGE_COMMAND_PREFIXES` before relying on this policy. You can also add a management room ID directly to the exclusions.

This is an MCP-level boundary. The Matrix device still belongs to your account and can receive room keys. A recreated bridge portal or an upgraded room gets a different room ID, so add that new ID to the list. The server logs a warning when it loads a room whose predecessor is excluded, but it doesn't exclude that room automatically.
