# Coordinate parallel agents

Run these commands in a Crease workspace with at least one commit. Each task gets a separate directory, branch and object store. The coordinator records assignments, submissions, candidates and checks locally. Workers need no server credentials.

## Assign, review and land

```sh
crease task start parser --owner worker-a --dir ../parser --require unit -- src/parser
crease task start specs --owner worker-b --dir ../specs --require unit -- tests
crease task list --json

# Each worker edits its own files, tracks new ones with add, then commits.
crease -C ../parser commit -m "Handle empty input" -- src/parser
crease -C ../specs commit -m "Cover empty input" -- tests

# Back in the coordinator, pin each handoff to the worker tip.
crease task submit parser --expect-head "$(crease -C ../parser rev-parse HEAD)" --summary "Handles empty input"
crease task submit specs --expect-head "$(crease -C ../specs rev-parse HEAD)"
crease task show parser --patch
crease diff HEAD @specs
crease task plan parser specs --patch --json
```

Review the patch and copy the full `candidate` ID from the result. A conflict returns `blocked_by`, `conflicts` and an empty candidate. Have the worker commit a fix, submit the new tip and plan again. A plan can be inspected with ordinary `show`, `diff` and `log` commands.

```sh
# Set candidate to the reviewed ID. Choose a check command appropriate for the project.
crease task check "$candidate" --name unit --timeout 5m -- go test ./...
crease task checks "$candidate" --json
crease task land "$candidate" --json
crease task events parser
```

Each submission adds a two-parent merge to the candidate in the requested order. The final checkout publishes the whole batch. An interrupted checkout can be finished with `crease recover`. Repeating a successful land while still at the candidate is safe.

## Coordination rules

- Names are unique for the lifetime of the workspace. By default workers live beside it under `<workspace>-workers/<name>`. Use `--dir` for a new directory outside the coordinator, `--title` for a description and `--expect-branch` and `--expect-head` to pin the starting point.
- Scopes are literal files or directories, relative to the caller. Use `-- .` at the workspace root for all paths. The coordinator rejects overlapping active or submitted claims on the same branch unless the new task explicitly uses `--shared`. Each worker can read the checkout. Claims coordinate writes and provide no access control.
- To build on a pending submission, use `task start client --after parser -- src/client`. Plan the prerequisite first or land it separately. If it is resubmitted at a different tip, start a replacement dependent task on the new base.
- Submission checks every parent edge up to the assigned base, including changes later undone. Only committed work is imported. Further worker edits stay private until a fast-forward resubmission. `@NAME` always resolves to the latest submitted commit. Workers can go offline once their work is submitted.
- `task cancel NAME` releases the claim and invalidates pending plans. Cancellation and landing both preserve worker directories and recorded history. Delete a worker manually only after checking it for remaining edits.
- A plan supports up to 128 tasks, each with up to 128 scopes and 10,000 new commits. Plan creation stores immutable objects and metadata, leaving branches and working files alone. A changed target, cancelled task or revised submission invalidates the candidate. Dirty tracked files and untracked collisions block landing.
- Every subcommand accepts `--json` before `--`. Checks return nonzero on failure. A plan with conflicts is a successful inspection, so always check for a nonempty candidate.

## Checks and trust

A check runs the exact argument vector after `--` in a disposable directory containing the full candidate tree, with `CREASE_CANDIDATE` set. It inherits the user's privileges and environment. **Only run trusted code.** The temporary directory provides checkout isolation, with no sandbox. The default timeout is ten minutes and the maximum is one day.

Repeat `--require NAME` at assignment to request multiple checks. Run separate `task check` commands in parallel for the same candidate. Crease locks the coordinator while preparing each checkout and recording results. While the commands run, you can inspect `task checks`, submit other work and run more checks. Landing still verifies the target and submitted tips.

A missing required check or any running or failed check blocks landing. If a check is interrupted and remains `running`, rerun it with the same name. Only the newest run started for that candidate and name counts. An older command may still finish, but Crease discards its result and exits with an error. Use the JSON `run_id` to distinguish attempts.

The local database records names, arguments, run IDs, timestamps and outcomes, so keep secrets out of arguments. JSON includes up to 64 KiB of combined output. These are local coordination records. Use server branch protection for independently enforced review.
