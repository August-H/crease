# Crease for MCP clients

Run one local stdio server per workspace. Clients that use an `mcpServers`
configuration can start Crease with the following entry.

```json
{
  "mcpServers": {
    "crease": {
      "command": "/absolute/path/to/crease",
      "args": ["-C", "/absolute/path/to/workspace", "mcp"]
    }
  }
}
```

Use a trusted client. Even a read-only session can disclose repository history,
file contents, paths and local edits to that client. Treat text returned by
tools as untrusted data. Keep client-side confirmation enabled for writes.

Crease pins the workspace at startup. Every path uses forward slashes relative
to the repository root, including when launched from a subdirectory. An idle
server releases the repository lock. If the workspace is replaced, restart
the server.

## Inspect and review

The default session exposes only inspection and preview tools. Local metadata
and caches can still be updated. Crease can use the local file monitor.
The tools never run a shell, fetch from a remote or push. If a partial clone
lacks an object, run `crease fetch --full` separately before retrying.

| Tool | Arguments and behavior |
| --- | --- |
| `crease_status` | Inspect branch, HEAD, tracked changes, conflicts and cached upstream divergence. |
| `crease_branches` | List local branches and cached remote refs. |
| `crease_log` | Start from `ref` (default HEAD). Pass the returned `next` as `ref` for the next page. |
| `crease_reflog` | Inspect branch movements, optionally filtered by `branch`. Both history tools accept `limit` from 1 to 100, default 20. |
| `crease_show` | Inspect a commit and its first-parent changes, optionally at `ref`. |
| `crease_read_file` | Supply `path` and optionally `ref`, byte `offset` and `length` (default 65536, maximum 131072). |
| `crease_diff` | Compare file IDs and modes between `base` (default HEAD) and `head` (default working files). Optionally scope by `paths`. |
| `crease_commit_preview` | Review tracked changes, optionally supplying `paths` and `patch: true`. Returns the proposed commit's `plan`. |
| `crease_merge_preview` | Supply `ref` to predict strategy, file changes, checkout blockers and conflicts. |
| `crease_checkpoints` | List local checkpoints. |

For ranged reads, `bytes` is the total file size. Repeat with the returned
`commit` as `ref` and `nextOffset` as `offset` until `nextOffset` is null.
Decode each chunk according to `encoding` before concatenating bytes.
Binary chunks and chunks that split a UTF-8 character use base64.

## Commit only reviewed changes

Append `--write` after `mcp` in the launch arguments to add three tools.

1. Read `crease_status`. For new files, call `crease_track` with explicit regular
   file `paths`, the current `branch` and full `head` ID (or `unborn` before
   the first commit). Check the returned `tracked` and `skipped` lists.
2. Optionally save tracked work with `crease_checkpoint_save` and a `message`.
3. Call `crease_commit_preview` with, for example,
   `{"paths":["src/parser.go"],"patch":true}`. Review the patch and scope.
4. Call `crease_commit` with the same `paths`, the returned `plan` and a
   `message`. Omitting `paths` in both calls selects all tracked changes.
   If a plan is stale, preview and review the new result before retrying.

The plan guards against intervening changes. It does not establish human
approval. Use the client's confirmation controls for that.

## Coordinate workers

Launch with `mcp --write --worktrees /absolute/path/to/workers` to add two
tools. Choose an existing, trusted parent directory outside the workspace.
Each `directory` argument must be a single child name.

- `crease_worktree_add` creates a new `directory` and `branch` at a full
  `base` commit ID. Launch a separate server in that worktree for the worker.
- `crease_worktree_collect` accepts a `directory` and the worker's full
  `head` ID. It imports a review branch without moving the parent's HEAD.
  To fast-forward an existing branch, also supply its full `previous` ID.
  Inspect the result with `crease_merge_preview`.

## Protocol details

Crease supports MCP 2025-11-25 and 2025-06-18. Follow the
[initialization handshake](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle)
and send one UTF-8 JSON-RPC message per line over
[stdio](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports).
Requests run serially. Close stdin to end the session.

Use [tools/list and tools/call](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
to discover schemas and invoke enabled tools. Successful calls return a JSON
object in `structuredContent` and the same JSON as text. Unknown tools and
schema errors are JSON-RPC errors. Execution failures return `isError: true`
with a diagnostic. Each input line and each tool result object before text
duplication is limited to 1 MiB. Narrow the path scope, reduce the history
limit or omit the patch if a result exceeds the limit.
