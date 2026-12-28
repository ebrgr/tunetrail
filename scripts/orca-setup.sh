#!/bin/sh
# Check an Orca worktree for TuneTrail work (ISSUE-129). Runs from the new worktree.
# Everything an agent needs is versioned or on GitHub Issues, so nothing is linked from the
# main checkout; in particular, the private studies kept there stay out of the worktree.
set -eu

here=$(git rev-parse --show-toplevel)

# Report missing tools instead of failing: an agent can still read and plan without them.
for tool in go node python3 gh; do
	command -v "$tool" >/dev/null 2>&1 || echo "warning: $tool not found on PATH" >&2
done
echo "TuneTrail worktree ready: $here"
