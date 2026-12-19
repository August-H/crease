# Crease

Self-hosted version control for people and coding agents. One Go binary includes the CLI, SSH server, key-based access, pull requests, and a merge queue. No web UI, accounts, or external database.

Crease uses its own SHA-256 objects and SSH protocol. Git clients cannot connect. The [CLI](docs/CLI.md) uses familiar Git syntax with no staging area. `add` tracks files. A plain `commit` snapshots all tracked changes, or use `commit -m MESSAGE -- PATH...` to limit the scope.

## Build

Requires Go 1.26+ on Linux or macOS (embedded pure-Go SQLite, no C toolchain needed):

```sh
go build -o bin/crease ./cmd/crease
./bin/crease help
```

Put `bin/crease` on your `PATH`. Run `make release` to cross-compile Linux/macOS binaries into `bin/releases/`.

## Working with agents

Give each agent a new directory and branch. Your current edits stay in your checkout. This example uses `jq` and starts from a commit that tracks `README.md`.

```sh
crease worktree add -b agent/docs ../docs-worker
# After the agent edits README.md in ../docs-worker
proposal=$(crease -C ../docs-worker commit --dry-run --patch --json -- README.md)
printf '%s\n' "$proposal" | jq -r .patch
# After review
plan=$(printf '%s\n' "$proposal" | jq -er 'select(.committable) | .plan')
crease -C ../docs-worker commit --expect-plan "$plan" -m "Clarify setup" -- README.md
tip=$(crease -C ../docs-worker rev-parse HEAD)
crease worktree collect ../docs-worker --expect-head "$tip" --json
crease merge --dry-run --json "$tip"
```

The plan pins the branch, parents and exact file tree. A stale plan fails before publication. Collection brings back commits for review without switching branches or changing your files. Preview and apply the merge once tracked edits are clean. See [the agent workflow](docs/CLI.md#agent-workflow) for pinned merges, local checkpoints and the JSON contract.

## Quick start

Generate a key, copy the `.pub` file and binary to your server, and start it (see also [deploy/DOCKER.md](deploy/DOCKER.md) and [deploy/crease.service](deploy/crease.service)):

```sh
ssh-keygen -t ed25519 -f ~/.ssh/crease

# On the server:
crease serve --data /var/lib/crease --listen :2222 --owner-key ./crease.pub
```

Create a repo and push from your machine:

```sh
crease key use ~/.ssh/crease
crease create ssh://your-server:2222/my-project
cd my-project
crease config user.name "Your Name"
crease config user.email "you@example.com"
crease add .
crease commit -m "Initial version"
crease push
```

Clone on another authorized machine:

```sh
crease clone ssh://your-server:2222/my-project
```

Use `crease init` for a local-only repo, and `crease create URL .` inside an existing local repo to attach it to a new server repo. Pass `--paths dir1,dir2` to `clone` for sparse checkouts, `crease fetch --full` for offline history, and `crease monitor start` for optional kqueue/inotify status caching.

## Collaborators, PRs, and CI

Teammates create a key once and share the public key; the owner or an admin grants `read` (default), `write`, or `admin` access:

```sh
# Teammate:
crease key init && crease key share

# Owner or admin (also accepts --clipboard, file path, or stdin):
crease access grant --role write
```

Pull requests require at least one approval on the current head and merge through a persistent server queue:

```sh
crease switch -c feature/login
crease commit -m "Add login"
crease push
crease pr create --base main --title "Add login"
crease pr approve 1
crease pr merge 1 --wait
```

Admins can require CI checks before queued merges (`crease policy checks set tests lint`) and report results against the job's candidate commit (`crease check JOB --name tests --head "$CANDIDATE" --status success`).

## Backups and limits

Stop the server before backing up (`crease backup --data DIR --output OUT` and `crease restore-server --input OUT --data DIR`). Backups include the SQLite DB, objects, access rules, and SSH host private key; data at rest is not encrypted. Run `crease fsck` to verify cached objects.

Current limits:

- 8 MiB max file/object size, 50,000 branches per repo, single server process (64 concurrent SSH connections, one merge worker).
- Linux/macOS regular files and executable bits only (no symlinks or submodules).
- No web UI, Git import/export, history rewriting, signed commits, branch protection, garbage collection, or HA.
- `pull` only fast-forwards; `merge` resolves conflicts manually without writing conflict markers.
- Experimental v1 format; back up before upgrading.

## Development and docs

```sh
make test    # race tests
make check   # go vet, gofmt, race tests
make stress  # Crease vs Git stress suite
```

### CI and local reproduction

[.github/workflows/ci.yml](.github/workflows/ci.yml) runs on pull requests and pushes to `main` with read-only permissions and disposable local fixtures: macOS (`macos-latest`), Debian (`debian:bookworm`), and Windows (`windows-latest`) jobs run Go checks, the filesystem monitor test (`kqueue` on macOS, `inotify` on Debian Linux, polling watcher on Windows), and the Python script test suite; Linux also runs a small stress smoke test and uploads its JSON and Markdown reports.

Reproduce the CI checks locally:

```sh
make check
go test -race -count=1 -v -run '^TestMonitorTracksEditsRenamesUntrackedFilesAndRestarts$' ./internal/workspace
python3 -B -m unittest discover -s scripts
make build
python3 scripts/stress.py --files 20 --commits 21 --prs 8 --workers 4 --runs 2 --seed 417 --output "${TMPDIR:-/tmp}/crease-smoke.json"
go run github.com/rhysd/actionlint/cmd/actionlint@latest .github/workflows/ci.yml
```

- [docs/CLI.md](docs/CLI.md): command reference and Git differences
- [docs/FORMAT.md](docs/FORMAT.md): object format, pack storage, protocol, and monitor
- [docs/PERFORMANCE.md](docs/PERFORMANCE.md): benchmarks and stress suite
- [deploy/DOCKER.md](deploy/DOCKER.md): Docker setup
- [PLAN.md](PLAN.md): architecture and design plan
