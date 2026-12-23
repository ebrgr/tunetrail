#!/usr/bin/env python3
"""Check or increment the TuneTrail 0.M.N version before committing."""
import argparse
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / "internal/version/VERSION"
# Only these places state the current version; "@" marks where it appears. Any other mention of a version,
# such as "since 0.10", is history and is never rewritten (ISSUE-250). Each place sits on a single line.
PLACES = {
    "Dockerfile": ["ARG TUNETRAIL_VERSION=@\n"],
    "deploy/compose.yaml": ["${TUNETRAIL_IMAGE_TAG:-@}"],
    "deploy/.env.example": ["TUNETRAIL_IMAGE_TAG=@\n"],
    "README.md": [
        # The README now recommends `latest` and names the current version only as an example of a fixed tag.
        "Use a version tag such as `@` instead",
        "current source version is **TuneTrail @**",
    ],
    "DEPLOYMENT.md": [
        "**TuneTrail @**, a prerelease",
        "The target image is `ghcr.io/ebrgr/tunetrail:@`",
        "Current source: **TuneTrail @**",
    ],
}
# The minor field names the release line (0.1 since 19/12/2026); the patch field restarts with each line.
PATTERN = r"0\.(0|[1-9]\d*)\.(0|[1-9]\d*)"
# Historical 0.N releases belong to line 0.0: their N is the patch field.
PREVIOUS_PATTERN = r"0\.(?:(0|[1-9]\d*)\.)?(0|[1-9]\d*)"
LEGACY_PATTERN = r"\d+\.\d+\.\d+-SUM-RC[1-9]\d*"


def place_pattern(place):
    # Match a declared place holding any well-formed version, with the text around it kept in two groups.
    before, after = place.split("@")
    return re.compile("(" + re.escape(before) + r")0\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(" + re.escape(after) + ")")


def synchronized(contents, current, replacement):
    # Check that every declared place exists and states the current version, then return the files with
    # the replacement in those places only. Nothing is written here.
    result = {}
    for name, text in contents.items():
        for place in PLACES[name]:
            pattern = place_pattern(place)
            found = [m[0] for m in pattern.finditer(text)]
            expected = place.replace("@", current)
            if not found or any(value != expected for value in found):
                raise SystemExit(f"Version out of sync: {name}: expected {expected.strip()!r}")
            text = pattern.sub(lambda m: m[1] + replacement + m[2], text)
        result[name] = text
    return result


def main():
    # Compare (line, patch) pairs, including the historical 0.N parents.
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bump", nargs="?", const="patch", choices=["patch", "minor"],
                        help="Start the next patch (default) or minor version and synchronize current files")
    parser.add_argument("--check-parent", action="store_true", help="Require a higher version than the parent commit (release commits)")
    # CI checks ordinary commits: since ISSUE-060 the version rises once per release, not per commit.
    parser.add_argument("--check-not-lower", action="store_true", help="Allow the parent's version but reject a lower one (CI)")
    args = parser.parse_args()
    current = SOURCE.read_text().strip()
    match = re.fullmatch(PATTERN, current)
    if not match:
        raise SystemExit("Invalid TuneTrail 0.M.N version: " + current)
    number = (int(match[1]), int(match[2]))
    # A minor bump opens the next release line and restarts its patch count (#84).
    next_version = f"0.{number[0] + 1}.0" if args.bump == "minor" else f"0.{number[0]}.{number[1] + 1}"
    contents = {name: (ROOT / name).read_text() for name in PLACES}
    bumped = synchronized(contents, current, next_version)
    if args.check_parent or args.check_not_lower:
        parent = subprocess.run(["git", "show", "HEAD^:internal/version/VERSION"], cwd=ROOT, capture_output=True, text=True)
        if parent.returncode == 0:
            parent_version = parent.stdout.strip()
            previous = re.fullmatch(PREVIOUS_PATTERN, parent_version)
            older = (int(previous[1] or 0), int(previous[2])) if previous else None
            if previous and args.check_parent and number <= older:
                raise SystemExit("Increment the version before committing: make version.bump")
            if previous and number < older:
                raise SystemExit(f"Version decreased from {parent_version} to {current}")
            # Allow the first TuneTrail commit to advance beyond the initial 0.3.
            if not previous and not (re.fullmatch(LEGACY_PATTERN, parent_version) and number >= (0, 3)):
                raise SystemExit("Unsupported previous version or invalid SUM migration: " + parent_version)
    if args.bump:
        for name, text in bumped.items():
            (ROOT / name).write_text(text)
        # Preserve historical release notes; new releases need their own notes.
        SOURCE.write_text(next_version + "\n")
        print(f"TuneTrail {next_version}: review synchronized files before committing")
    else:
        print(f"TuneTrail {current}: version files synchronized")


if __name__ == "__main__":
    main()
