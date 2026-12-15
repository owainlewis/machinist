"""Scan tracked Machinist sources or compare Semgrep counts across Git history."""

import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

RULES = Path(__file__).resolve().parent / "testdata" / "semgrep"
SEMGREP = ["uvx", "semgrep@1.189.0", "scan", "--metrics=off", "--disable-version-check"]
TARGETS = ("cmd", "internal", ".github/site")
PACKS = {
    "go": ("quality", "reliability", "lifecycle", "boundaries"),
    "test": ("testing",),
    "web": ("web",),
}


def group(path):
    if path.endswith(".go"):
        return "test" if path.endswith("_test.go") else "go"
    if path.startswith(("internal/controlplane/web/src/", ".github/site/")):
        if path.endswith((".js", ".jsx")) and ".test." not in path and "/dist/" not in path:
            return "web"
    return None


def git(*args):
    return subprocess.check_output(["git", *args])


def scan(group_name, paths, cwd=None):
    # Explicit paths include tests that Semgrep's built-in ignore list skips.
    cmd = SEMGREP + [
        "--no-rewrite-rule-ids", "--strict", "--jobs", "3",
        "--timeout", "20", "--json", "--quiet",
    ]
    for pack in PACKS[group_name]:
        cmd.extend(["--config", str(RULES / (pack + ".yaml"))])
    for index in range(0, len(paths), 500):
        batch = paths[index:index + 500]
        result = subprocess.run(cmd + batch, cwd=cwd, stdout=subprocess.PIPE)
        if not result.stdout:
            raise SystemExit(f"Semgrep produced no report, exit {result.returncode}")
        report = json.loads(result.stdout)
        if result.returncode:
            raise SystemExit(str(report.get("errors"))[:1200])
        missing = set(batch) - set(report["paths"]["scanned"])
        if missing or report["errors"]:
            raise SystemExit(f"Missing files {sorted(missing)[:5]}, errors {report['errors'][:2]}")
        yield from report["results"]


def current():
    paths = defaultdict(list)
    for path in git("ls-files", "-z", "--", *TARGETS).decode().split("\0"):
        name = group(path)
        if not name:
            continue
        if Path(path).is_symlink() or not Path(path).is_file():
            raise SystemExit(f"Expected regular tracked source: {path}")
        paths[name].append(path)
    findings = []
    for name in PACKS:
        findings.extend(scan(name, paths[name]))
    return {"files": {k: len(v) for k, v in paths.items()}, "results": findings}


def comparisons(ref):
    # Compare only modified files in non-merge commits. Added and deleted
    # files have no before/after pair and are outside this comparison.
    raw = git("log", "--no-merges", "--no-abbrev", "--raw", "-z", "--format=@%H",
              "--diff-filter=M", "--no-renames", ref, "--", *TARGETS)
    changes = []
    blobs = defaultdict(dict)
    records = iter(raw.decode().split("\0"))
    for line in records:
        line = line.lstrip("\n")
        if line.startswith("@"):
            commit = line[1:]
        elif line.startswith(":"):
            path = next(records)
            name = group(path)
            if not name:
                continue
            _, _, before, after, _ = line.split()
            for oid in (before, after):
                blobs[name][oid] = oid + Path(path).suffix
            changes.append((commit, path, name, before, after))

    counts = defaultdict(Counter)
    for name in sorted(blobs, reverse=True):
        files = blobs[name]
        # Read source as data. Never run historical code or its configuration.
        with TemporaryDirectory() as temp:
            with subprocess.Popen(["git", "cat-file", "--batch"], stdin=subprocess.PIPE,
                                  stdout=subprocess.PIPE) as proc:
                for oid, filename in files.items():
                    proc.stdin.write((oid + "\n").encode())
                    proc.stdin.flush()
                    _, kind, size = proc.stdout.readline().split()
                    data = proc.stdout.read(int(size))
                    if kind != b"blob" or len(data) != int(size) or proc.stdout.read(1) != b"\n":
                        raise ValueError(f"Invalid Git object {oid}")
                    (Path(temp) / filename).write_bytes(data)
                proc.stdin.close()
            if proc.returncode:
                raise SystemExit("Could not read Git blobs")
            for result in scan(name, list(files.values()), temp):
                counts[name, Path(result["path"]).stem][result["check_id"]] += 1

    reductions = []
    for commit, path, name, old, new in changes:
        before, after = counts[name, old], counts[name, new]
        for rule in sorted(before - after):
            reductions.append(dict(commit=commit, path=path, rule=rule,
                                   before=before[rule], after=after[rule]))
    return {"commits": len({c[0] for c in changes}), "modified_files": len(changes),
            "versions": sum(map(len, blobs.values())), "reductions": reductions}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--test", action="store_true", help="check annotated examples")
    mode.add_argument("--history", action="store_true", help="compare revisions through HEAD")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()
    if args.test:
        raise SystemExit(subprocess.call(SEMGREP + ["--test", str(RULES)]))
    report = comparisons("HEAD") if args.history else current()
    if args.json:
        print(json.dumps(report))
    elif args.history:
        print(f"{report['commits']} commits, {report['versions']} source versions")
        for r in report["reductions"]:
            print(r["commit"][:8], r["path"], r["rule"], r["before"], "->", r["after"])
    else:
        print(report["files"], len(report["results"]), "findings")
        for r in report["results"]:
            print(f"{r['path']}:{r['start']['line']} {r['check_id']}  {r['extra']['message']}")
