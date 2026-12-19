# Local Git bridge

Use an existing Git project with Crease agents, then bring their work back as a Git review branch. Install Git on the machine running these commands. Both repositories stay local. The bridge reads committed objects and leaves working files, staging and checked-out branches alone.

## Round trip

Start beside a complete Git checkout named `project`. The example uses a new Crease repository.

```sh
crease init review
cd review
crease git import ../project --ref main -b upstream --json
crease worktree add -b agent/fix ../worker upstream

# Edit and commit in ../worker, then inspect the result here.
crease worktree collect ../worker --json
crease diff upstream agent/fix
crease git export ../project --ref agent/fix -b review/fix --json
git -C ../project diff main...review/fix
```

Export from the workspace that performed the import. It remembers the matching Git and Crease tips. If the original commit is present in the Git destination, the new review branch shares that exact Git ancestry. A new export path creates a bare Git repository. For an existing repository, provide the checkout root or bare root. Neither command initiates a push.

## Pinning updates

Each command takes `PATH`, an optional source `--ref REF` (default `HEAD`) and a destination branch `-b NAME`. Defaults are `git/import` for import and `crease/export` for export. Use the source's full commit ID as `--ref` to transfer an exact reviewed tip.

The destination branch must be new unless you supply `--expect-previous` with its full current ID. Updates must fast-forward. Never select a checked-out destination branch, including one checked out in a linked Git worktree. Avoid concurrent Git checkout changes during export.

```sh
old=$(crease rev-parse upstream)
crease git import ../project --ref main -b upstream --expect-previous "$old" --json
# After another worker commit has been collected and reviewed
prior=$(git -C ../project rev-parse refs/heads/review/fix)
crease git export ../project --ref agent/fix -b review/fix --expect-previous "$prior" --json
```

The JSON result contains `branch`, the full `git` and `crease` tip IDs, and counts of translated `commits`, `trees` and `blobs`. Counts exclude reused history. The branch publishes after object validation and storage. A rejected transfer may leave cached objects or a newly initialized bare directory.

## Fidelity and limits

- The bridge handles Git SHA-1 and SHA-256 repositories, ordered parents, two-parent merges, UTF-8 messages, author identity, author time, executable bits and binary file data. Timestamps use UTC. Native Crease exports include a `crease-origin` header when needed to preserve subsecond precision or an author without an email address.
- Fresh conversions use the author as committer. Git-only headers, signatures, notes, tags and identities of unrelated refs do not transfer. Git commit IDs can change. Commits differing only in discarded metadata can map to the same Crease object.
- Every reachable revision must satisfy Crease naming and size rules. Unsupported history includes symlinks, submodules, octopus merges, pre-epoch timestamps, empty or non-UTF-8 messages and objects over 8 MiB. The bridge rejects these instead of silently skipping files or parents. Use a complete Git clone and run `crease fetch --full` in a lazy Crease checkout before exporting.
- The local tip mappings live in the importing workspace's database. They are independent of SSH synchronization. Crease and Git retain their own object formats and protocols.
