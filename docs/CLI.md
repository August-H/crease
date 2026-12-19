# Git-style CLI

Crease uses familiar Git commands and terminal layouts for the supported operations below. It retains its own storage, SSH protocol, and commit behavior. Standard Git clients cannot use a Crease server.

## Choose a workflow

- Begin a session with [context](CONTEXT.md) or connect through [MCP](MCP.md). Run `crease help COMMAND` for exact arguments.
- [Import an existing Git branch](GIT.md), then [assign isolated tasks](TASKS.md), submit committed changes and check the combined candidate. Use `@NAME` as a revision to inspect a submitted task.
- [Select individual edits](HUNKS.md), [trace source lines](BLAME.md) or [apply and undo commits](REPLAY.md).
- [Pin remote transfers](SYNC.md) and [review published revisions](REVIEW.md) over SSH.

## Commit behavior

`crease add` tracks files. By default, `crease commit` includes every tracked change and deletion at commit time. Use `crease commit -m MESSAGE -- PATH...` to select tracked files or directories. There is no staging area, and editing a file after `add` includes those later edits in the commit. `commit -a` is accepted and has the same behavior as a normal Crease commit.

Long status groups tracked changes under `Changes to be committed` and explains this behavior. Short status shows `A `, `M `, or `D ` for tracked changes and `??` for untracked files. The first column means the change is eligible for the next Crease commit. It does not represent a saved staging snapshot.

## Agent workflow

Run `crease version --json` anywhere to discover the JSON schema version and command usage. Run `crease status --json` before editing. It shows the full HEAD, branch, cached upstream divergence, sparse selection, pending merge, changes and totals. A workspace lock serializes Crease commands. Editors can still change files between commands.

### Review and commit a subset

This example uses `jq` for JSON extraction. From a repository with edits under `src`, review the proposed changes, run tests, then publish the same snapshot.

```sh
proposal=$(crease commit --dry-run --patch --json -- src) || exit 1
printf '%s\n' "$proposal" | jq -r .patch
# After review, using the same proposal
plan=$(printf '%s\n' "$proposal" | jq -er 'select(.committable) | .plan') || exit 1
crease commit --json --expect-plan "$plan" -m "Handle empty input" -- src
```

Paths after `--` are literal and relative to the command directory. Track new files with `add` first. Each commit selector must match a visible tracked path or a deletion. An empty scope, unmatched path, `-a` with paths, or partial merge resolution fails. Unrelated additions, edits, untracks and deletions stay pending. For mixed edits in one file, list IDs with `crease hunks --json -- FILE` and repeat `--hunk ID` on both preview and commit.

A preview returns the exact `tree`, ordered `parents`, `branch`, `head`, `changes`, `committable` and an opaque `plan` ID. The default preview stores no new objects. Optional `--patch` adds the unified diff for that snapshot, may fetch missing historical contents and uses the 4 MiB diff output limit. Omit `--json` for non-UTF-8 patches. `--expect-plan` compares branch, parents and tree with the snapshot about to be published. The author and message can be chosen after review. A mismatch leaves refs and tracking unchanged and may cache unreferenced objects. Review a fresh proposal before retrying. For narrower checks, `--expect-branch NAME`, `--expect-head ID|unborn` and `--expect-tree ID` are independent. Success returns `id`, `tree`, `parents` and `branch`.

### Isolate, collect and merge

```sh
base=$(crease rev-parse HEAD) || exit 1
crease worktree add -b agent/parser ../parser "$base"
crease worktree add -b agent/tests ../tests "$base"
# Workers edit, test and commit independently. Review one worker's reported tip.
tip=$(crease -C ../parser rev-parse HEAD) || exit 1
crease worktree collect ../parser --expect-head "$tip" --json
crease diff "$base" "$tip"
review=$(crease merge --dry-run --json "$tip") || exit 1
printf '%s\n' "$review" | jq .
# After review, accept a clean plan using its original branch and both full IDs
printf '%s\n' "$review" | jq -e '.strategy == "merge" or .strategy == "fast-forward"' >/dev/null || exit 1
crease merge --expect-branch "$(printf '%s\n' "$review" | jq -r .branch)" \
  --expect-head "$(printf '%s\n' "$review" | jq -r .head)" "$tip"
```

- **Add** requires a committed start point, a new branch name and a new directory outside the source. The child has independent locks, objects and metadata. It inherits author settings and sparse paths. It receives cached history reachable from the base and may fetch missing selected contents before creation. Other branches, remote settings, checkpoints and uncommitted files stay behind. Each copy costs disk space. A failed write can leave the new directory for inspection or recovery.
- **Collect** imports committed history on the original worker branch. It leaves the worker directory and both working trees in place. A repeated collection of the same tip is safe. To advance a review branch, pass `--expect-previous OLD_ID` as well as `--expect-head NEW_ID`. Only fast-forwards are allowed. Both operations return `path`, `branch`, `base` and `head` with `--json`. Retain worker directories while they hold any unsaved work.
- **Merge** requires a clean tracked checkout. Preview returns `branch`, `head`, `other`, `base`, `changes`, `conflicts` and a strategy of `up-to-date`, `fast-forward`, `merge` or `conflict`. Conflicts are a successful prediction. Checkout blockers such as an untracked collision fail the preview. Three-way previews may cache missing input blobs. A fast-forward can still require a download when applied.
- **Resolve** a conflicting merge by inspecting `status --json` and reading either side with `show HEAD:PATH` and `show OTHER_ID:PATH`. The real merge returns nonzero, applies clean changes and keeps this branch's contents on conflicts. Edit and use `merge --continue` or a guarded full commit. `merge --abort` discards the resolution. Conflict paths describe the original conflict set even after manual edits.

### Save and recover local work

`crease checkpoint save -m "before refactor" --json` saves tracked bytes, modes, deletions and tracking state without moving HEAD. `checkpoint list --json` lists local snapshots newest first. `checkpoint restore ID` requires the original branch, HEAD and sparse selection, with no pending merge. Use `--force` only to discard current tracked edits. Paths first tracked after the save become untracked and keep their current bytes. Untracked contents are never backed up. Checkpoints are retained locally and do not travel with pushes or worktrees. If interrupted during checkout, use `crease recover`.

To recover a deleted branch tip, inspect `crease reflog --json -n 20 [BRANCH]`, verify an entry with `crease show --json ID`, then run `crease branch recovered ID`. The log contains recorded local movements, including commits, checkouts and collections. Simple branch creation and deletion do not add entries. Renaming a branch renames its existing entries.

### JSON schema 1

Each successful JSON command emits one object on stdout. Check exit status before parsing and keep stderr separate. `diff --json --exit-code` also returns the result with exit 1 when differences exist. Object and plan IDs are full lowercase hex. An empty HEAD is `""`, and its guard value is `unborn`. Paths are repository-relative with forward slashes.

| Query | Result |
| --- | --- |
| `status --json` | `branch`, `head`, `clean`, `sparse`, `changes` with `path` and `code` (`A`, `M`, `D`, `?`), `totals`, nullable `merge` and `upstream`. An untrack can yield both `D` and `?`. Unknown divergence counts and older pending merges' unavailable conflict paths are null. |
| `diff --json [REF [REF]] [-- PATH...]` | `base`, `head` (null for working files) and sorted `changes`. Each change in diffs, show and previews has `path`, `code`, `before` and `after`. Each side is null or an object with `id` and `mode` (`file` or `exec`). No blob download. |
| `log --json -n 10 [REF]` | First-parent `commits` and `next`, the first omitted revision or null. Pass it as REF to continue. Large messages can shorten a page. |
| `log --full-history --json -n 10 [REF]` | Include merged commits once each, children before parents. Pass the opaque `next` value as REF with the same flag to continue. |
| `show --json [REF]` | Full log entry (`id`, `tree`, `parents`, `author`, `time`, `message`) plus changes from the first parent. `show REF:PATH` instead writes raw file bytes and can fetch one deferred blob. |
| `branch --json` | `current`, local `branches` with nullable upstream names, and cached `remote` references named `origin/BRANCH`. |
| `reflog --json` | Newest-first `entries` with `id`, `branch`, `old`, `head` and `time`. Default 20, maximum 10,000. |
| `fsck --json` | Counts of `verified` cached objects and `deferred` blobs reachable from local branches, checkpoints, task bases, submissions and candidates. |
| `checkpoint save/list/restore --json` | `id`, `branch`, `head`, `sparse`, `time` and `message`. List wraps these records in `checkpoints`. |

## Common commands

| Command | Behavior |
| --- | --- |
| `crease init [-b main] [directory]` | Initialize locally; reinitializing an existing repository preserves its history. |
| `crease add main.go` | Track a file. |
| `crease add -A` | Track all nonignored files in the workspace. |
| `crease add -- -filename` | Track a filename beginning with a dash. |
| `crease rm --cached main.go` | Stop tracking a path while preserving its working file. |
| `crease status` | Show the branch, tracked changes, and untracked files. |
| `crease status -sb` | Show the branch and short status. |
| `crease status --porcelain=v1 -z` | Emit stable, NUL-terminated status with raw paths. |
| `crease commit -m "Message"` | Commit all tracked changes and show a summary. |
| `crease commit -am "Message"` | Same behavior, with familiar combined flags. |
| `crease log --oneline -n 10` | Show abbreviated commit IDs and subjects. |
| `crease log --decorate` | Include the current HEAD/branch decoration. |
| `crease show [HEAD]` | Show a commit and its patch against its first parent. |
| `crease diff` | Compare the current commit with tracked working files. |
| `crease diff HEAD~1 HEAD` | Compare two revisions. |
| `crease diff --stat` | Show file and line counts. |
| `crease diff --name-only` | Show changed paths. |
| `crease diff --name-status` | Show change codes and paths. |
| `crease diff --exit-code` | Exit with 1 when differences exist, without a fatal message. |
| `crease branch` / `crease branch -v` | List branches, optionally with commit IDs and subjects. |
| `crease branch feature` | Create a branch without switching. |
| `crease switch -c feature` | Create a branch and switch to it. |
| `crease checkout -b feature` | Alias for creating and switching branches. |
| `crease switch main` / `crease checkout main` | Switch to a local or published branch. |
| `crease branch -m [old] new` | Rename a branch. |
| `crease branch -d feature` | Delete a branch merged into the current branch. |
| `crease branch -D feature` | Delete an unmerged branch explicitly. The current branch cannot be deleted. |
| `crease remote` / `crease remote -v` | List `origin`, optionally with its URLs. |
| `crease remote add origin URL` | Record the address of an existing server repository. |
| `crease remote set-url origin URL` | Change that address. |
| `crease remote get-url origin` | Print the address. |
| `crease remote remove origin` | Remove the address, tracking settings, and cached remote references. |
| `crease push -u origin main` | Push the current branch and record its upstream. |
| `crease fetch origin main` | Fetch metadata and selected files without changing working files. |
| `crease clone URL [directory] --timings` | Clone normally and emit JSON phase timings on stderr. |
| `crease pull --ff-only origin main` | Fetch and fast-forward the current branch. |
| `crease merge origin/feature` | Merge a published branch. |
| `crease config user.name "Your Name"` | Set the repository-local author name. |
| `crease config user.email "you@example.com"` | Set the repository-local author email. |
| `crease config --get user.name` | Read a setting. |
| `crease rev-parse --short HEAD` | Resolve a commit ID. |
| `crease rev-parse --show-toplevel` | Print the workspace root. |
| `crease -C /path/to/project status` | Run a command in another directory. |
| `crease help status` / `crease status --help` | Show command usage. |
| `crease --version` | Print the version. |
| `crease key init` | Create and select an Ed25519 identity once, without overwriting existing keys. |
| `crease key use /path/to/private-key` | Save an existing identity as the default. |
| `crease key share` | Print and copy the public key; print it even when no clipboard is available. |
| `crease key show` | Print only the public key, suitable for piping. |
| `crease key copy` | Copy only the public key to the system clipboard. |
| `crease key fingerprint` | Print the selected public key's SHA-256 fingerprint. |
| `crease access grant --role write` | Paste a teammate's public key and press Enter. |
| `crease access grant --clipboard --role write` | Grant access using a public key already copied to the clipboard. |
| `crease access grant - --role write` | Read one public key from stdin. |

The same public-key input forms work with `access revoke`. `access list` shows granted roles and key fingerprints. When no role is supplied, grants default to `read`. Explicit `--key`, then `CREASE_KEY`, take precedence over the identity saved by `key use` or `key init`. Encrypted private keys use the matching identity loaded in `ssh-agent`. `key init` generates an unencrypted private key protected by filesystem permissions; use `ssh-keygen` and `key use` when you want to generate a passphrase-protected key.

`create URL .` is a Crease extension for creating a server repository and connecting the current initialized workspace. Creating a remote does not upload commits; use `push` afterward.

Fresh clones negotiate `clone-stream-v1` when both peers support it. One application request retrieves a pinned branch's metadata and selected current contents. Up to eight workers prepare files while contents arrive, with a 64 MiB budget for queued and active checkout payloads. Completed files are synced in a batch before publication, and affected directories are synced once each. The repository's existing durable journal protects interrupted publication. Older peers use the existing fetch protocol and the same batched fresh-workspace checkout. `--full` includes historical blobs; `--paths` selects current working files.

`--timings` is opt-in and works with `--quiet`. It prints a `clone timings: ` prefix followed by one JSON object on stderr, leaving stdout unchanged. Fields include authentication, workspace initialization, metadata reception, preparation, file reception, checkout wait, file synchronization, publication, staging cleanup and total wall time, plus the negotiated mode, application request count, encoded record bytes, worker count and peak checkout payload bytes. File reception overlaps checkout work, so these durations are not additive. Payload accounting excludes object-store buffers and graph metadata. Authentication includes capability discovery; the request counter covers the clone itself.

## Output examples

```text
$ crease status
On branch main

Changes to be committed:
  (Crease commits all tracked changes; add tracks new files.)

        modified:   main.go

$ crease commit -m "Update game loop"
[main a1b2c3d] Update game loop
 1 file changed, 2 insertions(+), 1 deletion(-)

$ crease push origin main
To ssh://localhost:2222/snakegame
   123abcd..a1b2c3d  main -> main

$ crease push
Everything up-to-date
```

Commit summaries use actual changed-file and line counts, with create/delete/mode records. If older blob contents are deferred in a sparse or lazy clone, the summary can omit line counts; completing an offline commit never requires downloading old contents just for presentation. Diff output uses `diff --git`, standard file modes, `/dev/null` for added/deleted files, context hunks, and C-style path quoting. These are patch-format conventions; object IDs still refer to Crease objects.

Short status paths are always relative to the repository root. Normal output quotes whitespace and unusual bytes. `-z` emits raw paths. `--porcelain=v2` is not supported. Upstream status compares the local head with the last fetched or pushed remote reference, without contacting the server.

## Supported subset and legacy commands

There is one remote, named `origin`. Push and pull operate on the checked-out branch; switch branches before requesting another one. Pull always requires a fast-forward. Force-push, rebase, stash, tags, path-specific checkout/restore, and staged/index commands are not implemented. Unsupported flags fail rather than changing those semantics. Log follows first-parent history by default. Use `crease log --full-history --oneline` to see all merged work, including task commits. Full history scans reachable commit metadata at a merge, without reading snapshots or fetching blobs. Both modes default to 20 entries and `-n` accepts up to 10,000. Full commit IDs, unambiguous reachable cached abbreviations of at least four hex digits, `HEAD~N`, `HEAD^N`, `origin/BRANCH`, and `FETCH_HEAD` are supported.

The existing `branch create NAME [REF]` command still creates **and switches**, while Git-style `branch NAME [REF]` only creates. `remote set URL`, `fetch BRANCH`, `config author NAME`, `untrack PATH`, and `remote/BRANCH` references remain supported. `restore [REF] --force` retains Crease's existing whole-workspace restore behavior. The PR, access-control, monitor, backup, and recovery commands remain available through `crease help`.
