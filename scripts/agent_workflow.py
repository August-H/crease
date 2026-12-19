#!/usr/bin/env python3
"""Exercise an entire parallel review cycle in disposable Git and Crease repos."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import time


def run(cwd, *args, rejection=None):
    proc = subprocess.run(args, cwd=cwd, text=True, capture_output=True, timeout=180)
    if rejection:
        if proc.returncode and rejection in proc.stderr:
            return
    elif proc.returncode == 0:
        return proc.stdout.strip()
    raise RuntimeError(f"{args!r} returned {proc.returncode}\n{proc.stdout}\n{proc.stderr}")


def require(result, message):
    if not result:
        raise RuntimeError(message)


def exercise(root, binary, count, source):
    def crease(directory, *args, **kwargs):
        return run(directory, binary, *args, **kwargs)

    def data(directory, *args):
        return json.loads(crease(directory, *args))

    git, repo = root / "project", root / "review"
    if source:
        run(root, "git", "clone", "--bare", "--single-branch", "--no-local", source, git)
    else:
        run(root, "git", "init", "-b", "main", git)
        (git / "README").write_text("Parallel review\n")
        run(git, "git", "add", "README")
        run(git, "git", "-c", "user.name=Fixture", "-c", "user.email=test@example.org",
            "-c", "commit.gpgsign=false", "commit", "-m", "Initial version")
    original = run(git, "git", "rev-parse", "HEAD")
    crease(root, "init", repo)
    imported = data(repo, "git", "import", git, "--ref", original, "-b", "review", "--json")
    crease(repo, "switch", "review")
    names = [f"item-{i:02}" for i in range(count)]
    paths = {name: f"agent-fixture/{name}" for name in names}
    (repo / "agent-fixture").mkdir()
    for path in paths.values():
        (repo / path).write_text("pending\nseparator\noriginal\n")
    crease(repo, "add", "agent-fixture")
    crease(repo, "commit", "-m", "Assign one file to each worker")
    base = crease(repo, "rev-parse", "HEAD")
    for name in names:
        crease(repo, "task", "start", name, "--dir", root / name, "--require", "contents",
               "--expect-head", base, "--", paths[name])

    def work(name):
        directory, path = root / name, paths[name]
        working = f"{name}\nseparator\nprivate\n"
        file = directory / path
        file.write_text(working)
        review = data(directory, "hunks", "--json", "--", path)
        require(len(review["hunks"]) == 2, "edits were not separated")
        selection = ["--hunk", review["hunks"][0]["id"], "--", path]
        preview = data(directory, "commit", "--dry-run", "--patch", "--json", *selection)
        require("private" not in preview["patch"], "unreviewed edit in patch")
        apply = ["commit", "-m", name, "--json", "--expect-plan", preview["plan"], *selection]
        file.write_text(working + "another edit\n")
        crease(directory, *apply, rejection="stale hunk")
        file.write_text(working)
        committed = data(directory, *apply)
        require(file.read_text() == working, "private edit overwritten")
        return committed["id"]

    with ThreadPoolExecutor(max_workers=count) as pool:
        tips = dict(zip(names, pool.map(work, names)))
    for name, tip in tips.items():
        crease(repo, "task", "submit", name, "--expect-head", tip)
    plan = data(repo, "task", "plan", "--json", "--patch", *names)
    candidate = plan["candidate"]
    require(candidate and "private" not in plan["patch"], "invalid proposal")
    crease(repo, "task", "land", candidate, rejection="missing required check")
    check = """
from pathlib import Path
import sys
for name in sys.argv[1:]:
    if (Path('agent-fixture') / name).read_text() != name + '\\nseparator\\noriginal\\n':
        sys.exit('unexpected worker contents for ' + name)
"""
    crease(repo, "task", "check", candidate, "--name", "contents", "--",
           sys.executable, "-I", "-c", check, *names)
    crease(repo, "task", "land", candidate)
    require(crease(repo, "rev-parse", "HEAD") == candidate, "different tree landed")
    for name, path in paths.items():
        blame = data(repo, "blame", "--json", "-L", "1", "--", path)
        require(blame["lines"][0]["commit"] == tips[name], "worker attribution lost")
    crease(repo, "fsck")
    exported = data(repo, "git", "export", git, "--ref", candidate, "-b", "review/batch", "--json")
    tip = exported["git"]
    run(git, "git", "fsck", "--strict")
    require(run(git, "git", "rev-parse", "HEAD") == original, "original branch moved")
    require(run(git, "git", "rev-parse", f"{tip}~{count + 1}") == original, "lost ancestry")
    changed = run(git, "git", "diff", "--name-only", original, tip).splitlines()
    require(sorted(changed) == sorted(paths.values()), "unexpected Git changes")
    for name, path in paths.items():
        text = run(git, "git", "show", f"{tip}:{path}")
        require(text == f"{name}\nseparator\noriginal", "unexpected exported bytes")
    return {"workers": count, "stale_rejections": count, "preserved_private_edits": count,
            "imported_commits": imported["commits"], "exported_commits": exported["commits"],
            "candidate": candidate, "git_tip": tip}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("bin/crease"))
    parser.add_argument("--workers", type=int, default=10)
    parser.add_argument("--source", type=Path, help="Complete local Git repository to copy")
    args = parser.parse_args()
    if not 1 <= args.workers <= 32:
        parser.error("choose 1 to 32 workers")
    start = time.monotonic()
    with TemporaryDirectory(prefix="crease-agents-") as tmp:
        result = exercise(Path(tmp), args.binary.resolve(strict=True), args.workers,
                          args.source.resolve(strict=True) if args.source else None)
    result["elapsed_seconds"] = round(time.monotonic() - start, 2)
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
