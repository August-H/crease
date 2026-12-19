# Trace committed lines

Use `crease blame` to identify the commits responsible for a failing line or the
code around it. Start with a small range and inspect individual commits as needed.

```sh
crease blame -L 20,30 -- src/parser.go
crease blame --json -L 24 HEAD~2 -- src/parser.go
id=$(crease blame --json -L 24 -- src/parser.go | jq -er '.lines[0].commit')
crease show --json "$id"
```

The default revision is HEAD. Any revision accepted by `rev-parse` works.
Paths are relative to the repository root, even from a subdirectory. Local edits
are ignored. A sparse clone can fetch missing versions of the file into its
cache without checking them out.

`-L N` selects one line. `-L START,END` selects both endpoints and everything
between them, counting from 1. Omitting the range selects the entire file.
JSON contains the resolved `revision`, `path`, `total` file line count, and
`lines` in file order. Each line has its current `line`, `text` without the
trailing LF, full `commit` ID, and `original` line number in that commit.
Look up the ID in `commits` for the author, timestamp (`time`) and first line of
the message (`subject`). Empty files return an empty array and commit map.

At merges each unchanged line follows the first parent that matches it,
including the second parent when the first has no match. New resolution lines
belong to the merge. Equal lines are aligned by Crease's bounded diff. Repeated
lines can have multiple plausible alignments. Changing the final newline counts
as an edit. Tracing stops at file creation and does not follow renames or copies.

## Find earlier versions of a region

```sh
crease blame --history -L 20,30 -- src/parser.go
crease blame --history --json -n 5 -L 20,30 -- src/parser.go
```

History shows when a region changed on the first-parent chain, including
when a merge brought in a change. It skips edits outside the region and adjusts
line numbers for insertions and deletions above it. When a replacement overlaps
the selection, the predecessor includes the entire replaced block. Deletions
strictly inside the region count. A selection consisting solely of new lines
ends the search.

JSON `history` entries are newest first. Each gives the revision, inclusive
`start` and `end`, author, time, subject and a `before` region in the first
parent, or null at creation. The default page has up to 20 changes. Use
`-n 1` through `-n 1000` to set a page size. If `next` is non-null, pass its
`revision` and `-L start,end` with the same path to continue.

Both modes accept UTF-8 text without NUL bytes and at most 250,000 LF bytes
per version. Each region is limited to 10,000 lines. Traversal stops with an
error if it exceeds 100,000 commit path lookups, 8 MiB of returned commit
metadata, or the diff work budget. These errors produce no partial JSON.
