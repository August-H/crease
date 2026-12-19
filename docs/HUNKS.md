# Commit reviewed edits from a shared file

When a person and an agent have edited different lines of one file, use
`crease hunks` to review them separately. Each ID selects one contiguous
edit. Even one unchanged line separates two edits.

```sh
crease hunks -- src/app.go
```

The output pairs each `--hunk ID` with the patch that selecting it alone
would apply to HEAD. Copy one or more of those flags into a commit preview.
For example, with the first and third edits reviewed and approved, use
`jq` to take their IDs from a single listing.

```sh
review=$(crease hunks --json -- src/app.go)
printf '%s\n' "$review" | jq -r '.hunks[] | .id, .patch'
first=$(printf '%s\n' "$review" | jq -er '.hunks[0].id')
third=$(printf '%s\n' "$review" | jq -er '.hunks[2].id')

proposal=$(crease commit --dry-run --patch --json \
  --hunk "$first" --hunk "$third" -- src/app.go)
printf '%s\n' "$proposal" | jq -r .patch
# After reviewing the combined patch
plan=$(printf '%s\n' "$proposal" | jq -er 'select(.committable) | .plan')
crease commit -m "Handle missing configuration" --expect-plan "$plan" \
  --hunk "$first" --hunk "$third" -- src/app.go
crease diff -- src/app.go
```

The commit leaves the working file untouched. The remaining diff includes
the edits you left out and any executable-bit change. A later plain
`crease commit` still includes all tracked changes.

## Review contract

- JSON contains `branch`, `head`, repository-relative `path`, `before` and
  `after` file descriptors (`id`, `mode`), and `hunks` in file order. Each
  hunk has a full `id` and a `patch` starting with a unified diff range.
  An unchanged or mode-only file has an empty list.
- IDs pin the branch, HEAD, path, working content, mode and specific edit.
  Changes elsewhere in the checkout are harmless. If the file changes,
  even outside the selected lines, list it again and review the new edits.
  Duplicate, abbreviated and unknown IDs fail. Selection order is immaterial.
- Select from one tracked UTF-8 text file present in HEAD and in the
  checkout. For additions, deletions, binary files, mode changes or edits
  too large for the bounded diff, review the whole file with
  `crease commit --dry-run --patch -- FILE`. Finish pending merges first.
- Contiguous changes form a single edit. If two authors changed adjacent
  lines, inspect the whole edit before choosing it. The command makes no
  assumptions about authorship.
