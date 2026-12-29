# Tools

| Tool | What it does |
| --- | --- |
| `status` | Sync, encryption, key backup and index status |
| `list_rooms` | Chats by recent activity. Filter by name, network, kind, unread, `awaiting_reply` (last message not from you) and an activity date range |
| `get_room` | Room details and members |
| `read_messages` | Decrypted history, oldest first. Edits, reactions and deletions are folded in; page back with `next_before` |
| `get_message_context` | Messages around a `message_id`, e.g. a search hit |
| `search_messages` | Full-text search. Filter by sender (`me` works), room, `after`/`before` dates or the last N days |
| `backfill_room` | Index older history of a room |
| `wait_for_messages` | Long-poll for new incoming messages |
| `send_message` | Markdown or plain text, with replies and threads |
| `create_upload` | A link for uploading one file from the client's computer, for `send_file` |
| `send_file`, `send_reaction`, `edit_message`, `delete_message`, `mark_read` | Messaging |
| `set_typing` | Show or hide the typing indicator. It ends after 60 seconds by default, or when `send_message` or `send_file` sends to the room |
| `download_media` | Decrypt and return attachments. Images come inline as a 768 px thumbnail by default (`variant: full` for the original); audio also inline |
| `decrypt_events` | Decrypt raw events you already have, e.g. the originals of deleted messages from the homeserver database; `download_media` also takes such a raw `event` |
| `join_room`, `leave_room`, `invite_user`, `remove_user`, `create_room`, `update_room` | Room management, including tags |
| `bridge_command` | Send a command to a bridge bot (`help`, `list-logins`, `search`, `start-chat`, …) and collect its replies |
| `matrix_api` | Raw client-server or Synapse admin API call |

The server can't read files on the computer of whoever uses it, and it usually can't reach addresses in their network. To send a local file, `create_upload` returns a link and a `curl` command. The link takes one file of up to 50 MB with a `PUT` request and expires after 15 minutes. `send_file` then sends the file by its `upload_id`, also to several rooms. Uploaded files stay in memory, at most 100 MB together, and are gone when the link expires or the server restarts. Anyone who has the link can upload its one file, but can't read anything or send messages.

Rooms can be referenced by ID, alias or a unique part of their name. Read-only tools carry `readOnlyHint`; sending and deleting tools are marked as writes.
