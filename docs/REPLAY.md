# Apply or undo one commit

Use `cherry-pick` to take one change from an agent branch without bringing in its other commits. Use `revert` to undo a change while preserving history. Both commands accept one revision, including a commit ID, branch, or expression such as `HEAD~2`.

```sh
proposal=$(crease cherry-pick --dry-run --patch --json worker)
printf '%s\n' "$proposal" | jq -r '.patch, .conflicts[]'
# After review, apply only the proposal you inspected.
plan=$(printf '%s\n' "$proposal" | jq -er '.plan | select(length > 0)') &&
  crease cherry-pick --expect-plan "$plan" --json worker
```

The plan binds the operation, destination branch and HEAD, resolved source, selected parent, and resulting tree. If the worker moves, review again. To take exactly the original source even if the worker moves, pass its full `.source` ID in place of `worker`. Both commands also accept `--expect-branch NAME` and `--expect-head ID` (or `unborn`).

```sh
crease revert --dry-run --patch HEAD
crease revert --dry-run --json -m 1 HEAD    # when HEAD is a merge
```

For merges, choose the parent to compare against with `-m 1` or `-m 2` (`--mainline`). For example, reverting relative to parent 1 removes the changes the merge brought to that parent. Root commits compare against the empty tree. A cherry-pick keeps the original author and appends the source ID to the message. A revert uses the current author. Each creates at most one commit on the current branch.

## Reading the result

With `--json`, both preview and apply report `operation`, `branch`, the previous `head`, `source`, `parent`, `tree`, `plan`, sorted `changes` with before/after file IDs and modes, and sorted `conflicts`. Add `--patch` for a unified patch. Only a successful new commit includes `commit`. An empty change list with no conflicts succeeds without moving HEAD.

A conflicting preview succeeds with conflict paths and empty `plan` and `tree` strings. Its changes and patch cover only the nonconflicting paths. An unguarded apply reports the conflicts and exits unsuccessfully without editing files or starting a pending merge. A stale guard, tracked edits, a pending merge, or an untracked checkout obstacle also blocks publication.

The three-way comparison covers the whole tree. A sparse checkout keeps its selection. Preview may fetch missing historical blobs, but keeps newly merged content in memory. Apply uses the normal checkout journal for crash recovery.
