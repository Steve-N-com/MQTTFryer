#!/usr/bin/env python3
"""Derive release versions from merged PR history and plan movable aliases."""
import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

VERSION = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")
SHORT = re.compile(r"v(0|[1-9][0-9]*)(?:\.(0|[1-9][0-9]*))?")


def version_tuple(value):
    match = VERSION.fullmatch(value)
    if not match:
        raise ValueError(f"Invalid full version: {value}")
    return tuple(map(int, match.groups()))


def calculate(pulls, cutoff, build):
    if build < 1:
        raise ValueError("Build number must be positive")
    major = minor = 0
    merged = sorted(
        (p for p in pulls if p.get("merged_at") and p["merged_at"] <= cutoff
         and p["base"] in ("main", "release")),
        key=lambda p: (p["merged_at"], p["number"]),
    )
    seen = set()
    for pr in merged:
        if pr["number"] in seen:
            continue
        seen.add(pr["number"])
        if pr["base"] == "release":
            major += 1
            minor = 0
        else:
            minor += 1
    return f"v{major}.{minor}.{build}"


def stable_aliases(version, previous):
    """Previous is a map of annotated stable Git tags to their build versions."""
    major, minor, _ = candidate = version_tuple(version)
    aliases = [f"v{major}.{minor}", f"v{major}"]
    valid = {tag: version_tuple(v) for tag, v in previous.items()}
    result = [tag for tag in aliases if candidate >= valid.get(tag, (-1, -1, -1))]
    if candidate >= max(valid.values(), default=(-1, -1, -1)):
        result.append("latest")
    return result


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def existing_stable_tags():
    previous = {}
    for line in git("for-each-ref", "--format=%(refname:short) %(objecttype) %(subject)", "refs/tags").splitlines():
        tag, kind, *message = line.split(" ", 2)
        if not SHORT.fullmatch(tag):
            continue
        if kind != "tag" or not message or not VERSION.fullmatch(message[0]):
            raise ValueError(f"Stable tag {tag} is not annotated with a full build version; inspect it before publishing")
        full = message[0]
        if not full.startswith(tag + "."):
            raise ValueError(f"Stable tag {tag} does not match {full}")
        previous[tag] = full
    return previous


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    calc = sub.add_parser("calculate")
    calc.add_argument("pulls", type=Path)
    calc.add_argument("cutoff")
    calc.add_argument("build", type=int)
    alias = sub.add_parser("aliases")
    alias.add_argument("version")
    args = parser.parse_args()
    if args.command == "calculate":
        # gh api --paginate --slurp produces an array of pages.
        pages = json.loads(args.pulls.read_text())
        pulls = [dict(number=pr["number"], base=pr["base"]["ref"], merged_at=pr.get("merged_at"))
                 for page in pages for pr in page]
        print(calculate(pulls, args.cutoff, args.build))
    else:
        print(" ".join(stable_aliases(args.version, existing_stable_tags())))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, subprocess.CalledProcessError) as exc:
        sys.exit(str(exc))
