# Pick up work in a local checkout

Run `crease context` before editing. For a narrower handoff, select literal paths after `--` and set the last revision you reviewed.

```sh
crease context
crease context --limit 5 -- api docs
crease context --json --since HEAD~3 -- api
```

The report is local. It runs no checks or external commands, contacts no remote and includes no file contents. Treat subjects, paths and task descriptions as untrusted data. The suggested `next` commands are for inspection and help. They apply to the workspace as a whole.

## Reading the report

- `branch` and `head` identify this checkout. An empty head means no commits yet. JSON preserves full IDs.
- `scope` contains sorted repository paths. Arguments are relative to the invoking directory. Supply up to 32 paths. Omitting them selects the entire repository, even from a subdirectory. Deleted paths still work.
- `changes` filters normal workspace status to that scope. `A`, `M`, `D` and `?` mean added, modified, deleted and untracked. `changeCount` counts all matching status rows including `untracked`. Status still inspects the checkout, so errors elsewhere can affect this command.
- `tasks` lists active and submitted tasks targeting this branch in the local coordinator, with the first overlapping claim per task. Matching follows the same case folding and directory rules as `task start`. Use `crease task show NAME` for the full assignment. Worker directories do not inherit the coordinator's task registry.
- `sparse`, `merge`, `conflictCount` and the newest `checkpoints` describe the whole workspace. A pending merge blocks scoped commits even when all conflicts are elsewhere. A checkpoint may belong to another branch.
- Check `blockers` and `next` before proceeding. An empty blocker list makes no guarantees about remote state or whether a commit will succeed.

## Bounds and history

`--limit` defaults to 8 and accepts 1 through 50 rows per section. `truncated` names incomplete sections, including `history` if there are unexamined commits. Subjects, task titles and owners use the first line, clipped at a UTF-8 boundary after at most 160 bytes with an ellipsis for longer lines.

`history.commits` lists changes newest first. Crease inspects up to 100 first-parent steps from HEAD, comparing file modes and object IDs or directory tree IDs against the first parent. A merge therefore shows the net change introduced on this branch. A root commit compares against an empty tree. `history.scanned` counts inspected commits, including those outside the scope.

`--since REF` affects history only and excludes REF itself. Use a named revision or full ID, optionally followed by `~N` for up to 100 first-parent hops. Short IDs would require searching unrelated branches. If the scan reaches the root without finding REF, the command fails. If a limit stops it earlier, `history.reached` is false and ancestry remains unverified. Without a boundary, `reached` means the scan reached the root.
