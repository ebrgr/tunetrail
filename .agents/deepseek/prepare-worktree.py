#!/usr/bin/env python3
"""Prepare an Orca worktree for dsh-tui: copy the .env of the main checkout.

Usage: prepare-worktree.py <worktree>, after `make issue.worktree ISSUE=N`.
"""
import shutil
import sys
from pathlib import Path

MAIN = Path(__file__).resolve().parents[2]


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    work = Path(sys.argv[1]).resolve()
    if work == MAIN or not (work / ".git").is_file():
        sys.exit(f"{work} is not a linked worktree")
    # Copied, never linked: the agent must not change the main .env.
    if (MAIN / ".env").is_file() and not (work / ".env").exists():
        shutil.copy(MAIN / ".env", work / ".env")
    print(f"ready: {work}")
    print(f"launch: dsh-tui --patch {MAIN}/.agents/deepseek/sandbox.patch.yml")


if __name__ == "__main__":
    main()
