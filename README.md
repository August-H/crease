# Crease

Crease is a self-hosted version control system for people and coding agents. Give workers isolated checkouts, review exactly what each one wants to commit, then test and land their combined changes in one operation.

One Go binary includes the CLI, an [MCP server](docs/MCP.md) for local agents, and an optional SSH server with access controls, pull requests, protected branches and a merge queue. You can [bring work in from Git and export a review branch](docs/GIT.md) without switching your Git checkout.

## Build

Use Go 1.26 or later. Crease embeds SQLite and needs no C toolchain.

```sh
make build
./bin/crease help
make agent-test
```

`make agent-test` runs a [disposable ten-worker exercise](docs/PERFORMANCE.md#parallel-review-exercise) with Git and Python 3. It checks stale reviews, private edits, candidate checks, line attribution and Git ancestry. Put `bin/crease` on your `PATH` for the examples below.

## Work with agents

Start with a committed Crease workspace. For an existing local Git project, run these commands beside its checkout.

```sh
crease init review
cd review
crease git import ../project -b upstream
crease switch upstream
crease context --json
```

Assign one directory to each worker. Crease checks for overlapping assignments and keeps the coordinator's uncommitted edits out of the workers.

```sh
crease task start parser --dir ../parser --require unit -- src/parser
crease task start tests --dir ../tests --require unit -- tests
```

The workers edit and commit in their own directories. In Crease, `add` tracks files. A plain `commit` includes all tracked changes. Workers can [preview and pin a path or hunk selection](docs/HUNKS.md) to leave unrelated edits in place.

Back in the coordinator, set `parser_tip` and `tests_tip` to the full commit IDs reported by the workers. The following example uses `jq`.

```sh
crease task submit parser --expect-head "$parser_tip" || exit 1
crease task submit tests --expect-head "$tests_tip" || exit 1
proposal=$(crease task plan parser tests --patch --json) || exit 1
printf '%s\n' "$proposal" | jq '.conflicts, .changes'
printf '%s\n' "$proposal" | jq -r '.patch // empty'
```

After review, use the same proposal. Choose a trusted test command for your project. Checks run in a temporary checkout with your account's privileges.

```sh
candidate=$(printf '%s\n' "$proposal" | jq -er '.candidate | select(length > 0)') || exit 1
crease task check "$candidate" --name unit -- go test ./... &&
  crease task land "$candidate" &&
  crease git export ../project --ref "$candidate" -b review/parser
```

Landing verifies the target, submissions and check results again. Git export creates a local branch for review. No push is implicit.

| When you need to… | Start with |
| --- | --- |
| Resume work in an unfamiliar checkout | [`crease context --json -- src`](docs/CONTEXT.md) |
| Connect an agent over stdio | [`crease mcp`](docs/MCP.md) |
| Split a shared file into reviewable edits | [`crease hunks -- FILE`](docs/HUNKS.md) |
| Coordinate tasks, dependencies and checks | [`crease task`](docs/TASKS.md) |
| Find who changed a line or trace its earlier versions | [`crease blame -L 20,30 -- FILE`](docs/BLAME.md) |
| Take or undo one change | [`crease cherry-pick` and `crease revert`](docs/REPLAY.md) |
| Save local work before an experiment | [`crease checkpoint save`](docs/CLI.md#save-and-recover-local-work) |
| Pin a push, pull or review to a commit | [Remote transfers](docs/SYNC.md) and [pull requests](docs/REVIEW.md) |

## Host a Crease server

Crease uses its own object format and SSH protocol. Use the Crease CLI to connect to a server and the local Git bridge to exchange history with Git.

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

Admins can restrict direct pushes with `crease policy protect set main` and require CI checks with `crease policy checks set tests lint`. [Report check results](docs/REVIEW.md#enforce-review-and-ci) against the exact candidate commit.

## Backups and limits

Stop the server before backing up (`crease backup --data DIR --output OUT` and `crease restore-server --input OUT --data DIR`). Backups include the SQLite DB, objects, access rules, and SSH host private key; data at rest is not encrypted. Run `crease fsck` to verify cached objects.

Current limits:

- 8 MiB max file/object size, 50,000 branches per repo, single server process (64 concurrent SSH connections, one merge worker).
- Linux/macOS regular files and executable bits only (no symlinks or submodules).
- No web UI, history rewriting, signed commits, garbage collection or high availability. The [Git bridge](docs/GIT.md#fidelity-and-limits) supports a subset of Git history.
- `pull` only fast-forwards; `merge` resolves conflicts manually without writing conflict markers.
- Experimental v1 format; back up before upgrading.

## Development and docs

```sh
make test    # race tests
make check   # go vet, gofmt, race tests
make stress  # Crease vs Git stress suite
make release # Linux and macOS binaries in bin/releases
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
