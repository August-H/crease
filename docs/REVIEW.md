# Review a published revision

Use full commit IDs to keep an agent's approval attached to the patch it read. From a feature branch with a published base, open a pull request with the local commit as a precondition.

```sh
crease push
head=$(crease rev-parse HEAD)
crease pr create --title "Handle empty inputs" --base main --expect-head "$head" --json
```

A reviewer can discover the open request through `crease pr list --json`. For example, inspect request 12 and keep the source ID from that response.

```sh
review=$(crease pr show 12 --json)
head=$(printf '%s' "$review" | jq -er '.pr.head')
crease pr diff 12 --expect-head "$head"
```

After reviewing the patch, use that same ID for each decision.

```sh
crease pr comment 12 --body "Checked empty and single-line files" --expect-head "$head" --json
crease pr approve 12 --expect-head "$head" --json
crease pr merge 12 --expect-head "$head" --json
```

If the source changes, inspect the new patch before retrying. Old comments retain their original head. Only approvals for the current source from current writers count. A writer can approve their own request. Without an explicit pin, the CLI looks up the current source immediately before commenting, approving, closing, or submitting a merge.

## Read the result

- `pr list` returns `prs`. `pr show` returns `pr`, `comments`, and `review`. Both accept `--after ID --limit N` for pages of up to 100 items. Pass `next_after` to the next call until it is null.
- `pr diff --json` returns `pr` and `patch`. Review mutations return `pr`, and merge also returns `job`.
- `review` includes `target_head`, `protected`, `approvals`, the latest `job` for this source or null, and required `checks`. Missing reports appear as pending. `can_enqueue` indicates an approved, open revision without an active job. The worker still checks permissions, merge conflicts, and CI before publication.
- `crease job 8 --json` returns `job`. Add `--wait` to it or to `pr merge` to wait up to two minutes. A failed job prints its JSON result and exits unsuccessfully when waiting. A timeout leaves the job running.
- `crease pr close 12 --expect-head "$head" --json` closes an open request and fails any unfinished jobs. This requires the author with write access or an administrator.

## Enforce review and CI

Administrators can protect existing published branches and choose required checks across the repository.

```sh
crease policy protect set main release
crease policy protect list --json
crease policy checks set tests
crease policy checks list --json
crease access list --json
```

Each `set` replaces the complete list atomically with up to 32 exact names. Use `policy protect clear` or `policy checks clear` to empty the corresponding list. Both policy commands return `policy` and `names` with `--json`. Protected branches accept updates through pull requests only, even for administrators. Protection starts empty.

When checks are required, submit the merge without waiting. While the job is in `checking`, CI should test the exact candidate in `job.head`. An administrator reports the result against that candidate. For a job with ID 8, a successful run would use the following commands.

```sh
crease check 8 --name tests --head "$tested_candidate" --status success --json
crease check 8 --json
crease job 8 --wait --json
```

Reports support `pending`, `success`, and `failure`. A target change can produce a new candidate that requires fresh results. The report list includes candidate IDs. Use `pr show` for the effective requirements and current results.

Servers advertise `review-context-v1` for detailed inspection, closure, branch protection, and guarded creation and commenting. On earlier servers, `pr show --json` has a null `review` and the CLI rejects operations requiring the new capability. Upgrade the server before relying on branch protection.
