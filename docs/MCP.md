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
| `crease_context` | Start with a bounded handoff. Optionally supply up to 32 `paths`, a `since` boundary and a `limit` of 1 to 50 rows per section. |
| `crease_blame` | Send `path`, `start` and optionally `end` and `ref`. Lines are one-based and inclusive. Set `history: true` to follow replacements with an optional `limit`. |
| `crease_hunks` | List selectable edit IDs and patches for one tracked `path`. |
| `crease_replay_preview` | Supply `operation` (cherry-pick or revert) and a `ref`. Optionally request a `patch` and choose the `mainline` parent for merges. Apply reviewed plans with the CLI. |
| `crease_status` | Inspect branch, HEAD, tracked changes, conflicts and cached upstream divergence. |
| `crease_branches` | List local branches and cached remote refs. |
| `crease_log` | Start from `ref` (default HEAD). Set `full_history` to true to include merged commits. Pass the returned `next` as `ref` with the same history mode for the next page. |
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

Append `--write` after `mcp` in the launch arguments to enable guarded commits and task planning.

1. Read `crease_status`. For new files, call `crease_track` with explicit regular
   file `paths`, the current `branch` and full `head` ID (or `unborn` before
   the first commit). Check the returned `tracked` and `skipped` lists.
2. Optionally save tracked work with `crease_checkpoint_save` and a `message`.
3. Call `crease_commit_preview` with, for example,
   `{"paths":["src/parser.go"],"patch":true}`. Review the patch and scope.
4. Call `crease_commit` with the same `paths`, the returned `plan` and a
   `message`. Omitting `paths` in both calls selects all tracked changes.
   If a plan is stale, preview and review the new result before retrying.

For mixed edits in a file, inspect `crease_hunks` first. Pass exactly one file
in `paths` and the same selected IDs in `hunks` to both `crease_commit_preview`
and `crease_commit`. Any edit to the working file invalidates its IDs.

The plan guards against intervening changes. It does not establish human
approval. Use the client's confirmation controls for that.

## Coordinate workers

Launch with `mcp --write --worktrees /absolute/path/to/workers` to manage
isolated workers. Choose an existing, trusted parent directory outside the workspace.
Each `directory` argument must be a single child name.

- `crease_worktree_add` creates a new `directory` and `branch` at a full
  `base` commit ID. Launch a separate server in that worktree for the worker.
- `crease_worktree_collect` accepts a `directory` and the worker's full
  `head` ID. It imports a review branch without moving the parent's HEAD.
  To fast-forward an existing branch, also supply its full `previous` ID.
  Inspect the result with `crease_merge_preview`.

## Manage a task batch

The [task guide](TASKS.md) describes scope claims, submissions, checks and
recovery. Use these capabilities independently for each client.

| Launch options | Additional tools |
| --- | --- |
| Default | `crease_task_list`, `crease_task_show`, `crease_task_events`, `crease_task_checks` |
| `--write` | `crease_task_plan` |
| `--write --worktrees DIRECTORY` | `crease_task_start`, `crease_task_submit` |
| `--write --land` | `crease_task_land` |

1. Call `crease_task_start` with a unique `name`, the coordinator's current
   `branch`, full `head` and explicit `paths`. Optional `owner`, `title` and
   `require` (check names) describe the assignment. The worktree is created
   directly under the configured parent with the task name.
2. After the worker commits, call `crease_task_submit` with the task `name`,
   the worker's full `head` and an optional `summary`. Use `crease_task_show`
   with `name` and `patch: true` to review the result.
3. Call `crease_task_plan` with ordered `tasks` and optional `patch: true`.
   Review the combined result. Resolve conflicts and repeat if the returned
   `candidate` is empty.
4. Run trusted checks separately through the CLI. Use `crease_task_checks`
   with the full `candidate` ID to read recorded results. MCP never executes
   check programs.
5. Enable `--land` only for a coordinator authorized to update the checkout.
   Pass the reviewed `candidate` to `crease_task_land`. The operation verifies
   the branch, target commit, submissions and checks again.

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
