# Evals

`evals/` measures how well an agent answers real questions through the MCP. Each task runs through Claude Code headless (`claude -p`), connected only to this server and limited to read-only tools. Each trial's final `ANSWER:` line is graded against the expected answers. A task passes only if every trial passes (pass^k).

```sh
cp evals/tasks.example.json evals/tasks.local.json   # write questions about your own chats
MATRIX_MCP_URL=https://matrix-mcp.example.com/mcp MATRIX_MCP_TOKEN=... \
  go run ./evals -tasks evals/tasks.local.json -trials 3 -json evals/report.json
```

Files matching `*.local.json` are gitignored, so questions about your own chats stay on your machine. Use failing transcripts (`-v`) to improve tool descriptions.
