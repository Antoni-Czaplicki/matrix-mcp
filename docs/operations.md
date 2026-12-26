# Operations

Put the server behind HTTPS. Keep the `/data` volume: it holds the device keys, the crypto store and the search index.

## Health checks

- `/healthz` returns 200 once the server is ready to answer. Until then it returns 503 with the reason, such as a rate-limited login or an unreachable homeserver.
- `/livez` returns 200 while the process runs. Use it for container health checks that restart the service, as the Docker image does.

**Monitor `/healthz`** from outside, for example with an uptime checker, and alert when it isn't 200 for 10 minutes. A server that can't log in keeps running on purpose, so `docker ps` and Swarm show its container as healthy. The reason is in the response and every failed attempt is logged as an error.

When Matrix login or encryption setup fails, the server keeps running and tries again after 10 seconds, then waits longer each time, up to 5 minutes or the homeserver's `retry_after_ms`. If the homeserver has lost the keys of the server's device, for example because the device was removed, the server publishes the same keys again and verifies the device with `MATRIX_RECOVERY_KEY` if set.

## One instance per data directory

Two servers with the same Matrix device would publish clashing encryption keys, and some messages would then not decrypt. The server therefore locks `DATA_DIR/matrix-mcp.lock` before it opens anything else there. A second instance answers `/livez`, reports on `/healthz` that it is waiting, and takes over within a second after the first one ends. The lock ends with the process, also after a crash, so never delete the file.

Deployments that start the new container before stopping the old one work: the new one passes its health check while it waits. MCP requests that reach it before it has taken over get a 503. When updating from a version without the lock, stop the old container first.

Keep `/data` on a local volume. The lock works between containers on the same host, but don't rely on it, or on SQLite, on network storage shared between hosts.

## Encrypted storage

The Docker image links a pinned SQLCipher release (4.21.0, based on SQLite 3.54.1) with FTS5, and uses it for plaintext and encrypted databases alike. For a fresh encrypted database, set `DATABASE_ENCRYPTION=required` and supply a stable `DATABASE_KEY` generated once with `openssl rand -hex 32`. Store both keys in your secret manager. SQLCipher encrypts `matrix-mcp.db` and its WAL, including device state, decrypted messages, the search index and room previews. Use the same keys after restart. If a first start without `DATABASE_KEY` created a plaintext `matrix-mcp.db` but never logged in to Matrix, stop the service and delete `matrix-mcp.db` with its `-wal` and `-shm` files before setting the key. Migrate a database that has logged in instead. The server opens databases in the SQLCipher 4 format, so a later SQLCipher release with different defaults still reads them. A source build with bundled SQLite supports plaintext storage and rejects encryption settings.

### Migrating an existing plaintext database

Stop matrix-mcp, wait for it to exit cleanly and keep its existing data directory for rollback. A clean shutdown checkpoints the WAL, so no `matrix-mcp.db-wal` file is left behind. If one remains after a crash, start and stop matrix-mcp once more before the backup. Use a protected, empty working directory and SQLite and SQLCipher CLIs with FTS5 enabled. The export puts the encrypted database in a separate directory. Keep `PICKLE_KEY` and the Matrix login settings from the source installation.

In the working directory, with `DATABASE_KEY` loaded from your secret manager, run the following. The parentheses run it in a subshell, so a failed step does not close your shell. `-init /dev/null` skips any `~/.sqliterc` or SQLCipher init file, which could otherwise turn on `.echo` and print the key. The key reaches SQLCipher through the shell's built-in `printf`, not a command-line argument or a here-document, which older shells write to a temporary file. Replace `/path/to/data` with the original data directory.

```sh
(
set -eu
umask 077
case "${DATABASE_KEY:-}" in
  ''|*[!0-9A-Fa-f]*) echo 'DATABASE_KEY must contain 64 hexadecimal characters' >&2; exit 1 ;;
esac
if [ "${#DATABASE_KEY}" -ne 64 ]; then
  echo 'DATABASE_KEY must contain 64 hexadecimal characters' >&2; exit 1
fi

mkdir encrypted
sqlite3 -batch -bail -readonly /path/to/data/matrix-mcp.db '.backup source.db'
user_version=$(sqlite3 -batch -bail source.db 'PRAGMA user_version;')

printf '%s\n' \
  'PRAGMA cipher_default_compatibility = 4;' \
  "ATTACH DATABASE 'encrypted/matrix-mcp.db' AS encrypted KEY \"x'$DATABASE_KEY'\";" \
  "SELECT sqlcipher_export('encrypted');" \
  "PRAGMA encrypted.user_version = $user_version;" \
  'DETACH DATABASE encrypted;' |
  sqlcipher -init /dev/null -batch -bail source.db
)
```

Compare the two sets of results below before switching `DATA_DIR`. The integrity checks should say `ok`, and the database version, saved device ID and row counts should match. SQLCipher may print an additional `ok` when it accepts the key. Use a familiar search term to verify the migrated FTS index.

```sh
checks="PRAGMA integrity_check;
PRAGMA user_version;
SELECT device_id FROM crypto_account;
SELECT count(*) FROM crypto_megolm_inbound_session;
SELECT count(*) FROM mcp_messages;
SELECT count(*) FROM mcp_messages_fts;"

sqlite3 -batch -bail source.db "$checks"
printf '%s\n' \
  "PRAGMA key = \"x'$DATABASE_KEY'\";" \
  'PRAGMA cipher_compatibility = 4;' \
  "$checks" \
  "SELECT count(*) FROM mcp_messages_fts WHERE mcp_messages_fts MATCH 'searchterm';" |
  sqlcipher -init /dev/null -batch -bail encrypted/matrix-mcp.db
```

Point `DATA_DIR` at the encrypted directory and give the service user ownership of it. In the Docker image that is UID 10001, for example `chown -R 10001:10001 encrypted`. Set `DATABASE_KEY` and `DATABASE_ENCRYPTION=required` in the service environment, keep the previous `PICKLE_KEY` and Matrix login settings, and restart. Confirm the device ID and a search result through MCP. For rollback, stop the service and restore the old directory and database settings. The original database, its sidecars, `source.db` and other plaintext backups each retain their existing sensitivity and need their own retention or disposal. SQLite may create WAL sidecars when it reads the original database or opens the working copy. Keep each database and its sidecars together.
