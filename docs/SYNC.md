# Pin remote transfers to reviewed commits

An agent can fetch a revision, review it, and fast-forward only if both
ends still match. Save the full IDs from the review step. Recomputing them
just before a write would accept changes made during review.

```sh
set -eu
state=$(crease status --json)
branch=$(printf '%s' "$state" | jq -er .branch)
local_id=$(printf '%s' "$state" | jq -er '.head | select(length > 0)')
fetched=$(crease fetch --json origin "$branch")
remote_id=$(printf '%s' "$fetched" | jq -er '.head | select(length > 0)')
crease diff "$local_id" "$remote_id"
```

After reviewing the diff, use those saved values in the same shell.

```sh
crease pull --json --expect-branch "$branch" --expect-head "$local_id" \
  --expect-remote "$remote_id"
```

Pull still requires a clean checkout and a fast-forward. It checks the local
branch and HEAD before connecting, then checks the freshly fetched tip before
checkout. A remote mismatch leaves HEAD and files untouched. The fetched
objects, cached origin refs and `FETCH_HEAD` remain available for review.

## Publish a reviewed commit

For a new topic branch, save its name and the full reviewed commit ID as
`branch` and `reviewed`. Pass the successful push's `head` to pull request
creation to keep publication and review on the same revision.

```sh
published=$(crease push -u --json --expect-branch "$branch" \
  --expect-head "$reviewed" --expect-remote unborn)
published_id=$(printf '%s' "$published" | jq -er .head)
crease pr create --base main --title "$title" --expect-head "$published_id" --json
```

For an existing branch, use the full reviewed origin ID from `fetch --json`
instead of `unborn`. Push checks it against the cached tip before connecting.
The server checks that same tip before updating the branch, including when the
cache has no tip. A server that already has the requested commit at the tip
accepts the retry without moving the branch. On a mismatch, fetch and review
again. These guards never enable a force push.

## Output contract

`fetch`, `pull` and `push` with `--json` emit one object on success. Check the
exit status before consuming it. Errors leave stdout empty. Omit `-q` when
requesting JSON.

| Field | Meaning |
| --- | --- |
| `command`, `remote` | Operation name and the remote name `origin` |
| `head` | Full fetched or published commit ID, also the resulting local HEAD for pull |
| `branch`, `previous_remote` | Target branch and its previous cached origin tip, omitted for `fetch --commit ID` |
| `previous_head` | Local HEAD before pull, equal to `head` for an up-to-date pull |
| `upstream` | Tracking ref set by `push -u`, omitted otherwise |

An empty tip string means no commit was recorded. Use `unborn` for an empty
local `--expect-head` or an empty cached push target. Pull's `--expect-remote`
requires a full ID. Branch fetch refreshes advertised refs, while
`fetch --commit ID` updates only `FETCH_HEAD` and the object cache.
