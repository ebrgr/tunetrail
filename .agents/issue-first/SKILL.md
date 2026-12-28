---
name: issue-first
description: Entry point for any change to TuneTrail. Consult at the START of the work. A functional change — bug fix, feature, behavior/UX change, refactor not proven neutral — requires a GitHub issue (#N) BEFORE the code, a branch with the task number, the user's acceptance (issue closed as completed) and integration into main with `make issue.merge`; the version comes later, with `make release`. Only changes that do not alter runtime behavior (formatting, lint, comments, tests, docs) need no task. When in doubt, treat it as functional.
---

# Issue-first: register before fixing

Every substantial change starts as a GitHub issue. The task is identified by the issue number, `#N` (user decision on 22/12/2026); the `ISSUE-NNN` code remains only in the history up to ISSUE-403. Commit messages are in English, with the prefix `#N: `. Studies, decisions and evidence are also recorded on GitHub (table in `AGENTS.md`); `backlog/` is only a local, read-only archive.
The issue is the durable record of *what was wrong or wanted*, *why* and
*how it was resolved*, independent of the commit message. Since ISSUE-277 the task
is born **on GitHub Issues** (text in English, public repository); local tasks are no
longer created (no `LOCAL=1`) and Backlog.md is no longer used. Push and PR still depend on explicit authorization, except sending `main` after a merge (step 7).

The `make issue.*` commands (in `scripts/issue.py`) automate the mechanical
steps. Use them; they refuse shortcuts that break the cycle.

## The two tracks

One question decides: *can this alter what TuneTrail does at runtime, or
cause a regression?*

**Functional — full track (task → branch → acceptance → integration):**
- Bug fixes (any behavior a user could encounter).
- New features.
- Noticeable changes: a default, a flow, a text, a configuration option,
  deployment.
- Refactors that you cannot safely claim preserve
  behavior.

**Non-functional — no task:**
- Formatting, `gofmt`, `go vet`, lint fixes.
- Comments, typos, documentation.
- Tests that do not change the main code.

On the functional track the pieces go together: **no task ⇒ no branch; task ⇒
branch + integration.** Never a halfway point. If you do not know which track you are on, ask
the user.

## Task cycle

`open → in progress → (awaiting acceptance) → closed as completed → integrated → released`

Awaiting acceptance is optional and has no label of its own: the issue stays `in progress` with the verification comment. The user can accept without it.

| Step | Command | What it does |
| --- | --- | --- |
| Register | `make issue.new T="Title" TYPE=bug L=ui D="..."` | Opens the issue `Title` on GitHub (no local copy); its number is the identifier |
| Start | `make issue.start ISSUE=60` | Creates/opens the branch `<type>/60-<slug>` from `main`, labels the issue `in progress` and comments |
| Submit for acceptance (optional) | `make issue.review ISSUE=60 MSG="Verification: ..."` | Runs `make check`; if green, posts the verification comment. **Notify the user** |
| Acceptance | *user* | Only the user approves. Then record it: `make issue.accept ISSUE=60 MSG="approved by the user on DD/MM/YYYY"` (it comments `Accepted: ...` and closes the issue as *completed*). An issue is open or closed, with label `open`, `in progress` or `closed`, and closing is the user's decision |
| Integrate | `make issue.merge ISSUE=60` (`DRY=1` to simulate) | Takes it to `main`, without a version; then send `main` to GitHub; see below |
| Release | `make release` (`MINOR=1` for 0.M+1.0, `DRY=1` to simulate) | One version with everything that was integrated |
| Send | `make release.push` | `main`, tag, public image and page on GitHub; requires authorization |

`ISSUE` is the GitHub issue number: `60` or `#60`. An issue opened before the change also accepts the old code (`ISSUE-396`).

### 1. Confirm the problem
For a bug, reproduce it or locate the cause in the code before registering. A good
task names the cause, not just the symptom.

### 2. Search before creating
`gh issue list -R ebrgr/tunetrail --search "<terms>"` (add `--state all` to include closed ones).
Prefer commenting on or extending an existing task to duplicating it.

### 3. Register
Use `make issue.new`, with **title, description and comments in English** and without machine paths, `backlog/`, email, `@name` or conversation excerpts (the command refuses most of these). `TYPE` is `bug`, `feature`, `enhancement`, `chore`, `docs` or `spike`;
`L` takes existing labels (`gh label list -R ebrgr/tunetrail`; do not invent new ones) and `M` takes a
milestone title. Acceptance criteria go in the description as checkboxes under `## Acceptance criteria`.

### 4. Start and work on the branch
`make issue.start ISSUE=N`. The branch carries the number: `fix/60-paginacao`,
`feat/61-tags`. Never do functional work directly on `main`.

**Every commit on the branch starts with `#N: `** in the title, for example
`#60: Fix the history pagination`. Use `git commit -m`: in the git editor a line
starting with `#` is a comment (`make issue.start` changes that character to `;`
in this repository). Integration refuses the branch if any
commit lacks the prefix — fix it with `git commit --amend` (last commit) or
`git rebase -i main` (done by the user; agents do not use interactive mode).

Before each commit: review the diff with the `deslop` skill, comment the changed
functions in English (see `AGENTS.md`) and, if the change is visible to the user,
add the line to `CHANGELOG.md` under `## [Unreleased]` in the same commit (skill
`changelog`).

### 5. Submit for acceptance (optional, but always notified)
`make issue.review ISSUE=N MSG="Verification: ..."`. The comment says what was
verified and how. Tick in the issue body only criteria actually
verified. Record evidence as text in a comment on the issue.

The step is not mandatory: the user can accept a task without it.
But **whenever an agent (Claude, Codex or another) leaves a task
awaiting acceptance, it must notify the user in its own reply**, with:

- the task ID and title (`#61 — ...`);
- what was verified (the same content as the comment);
- what is missing to integrate: the user's acceptance.

A task cannot sit awaiting acceptance without the user knowing.

### 6. Acceptance
**Closed as completed only with the user's explicit acceptance**, recorded by `make issue.accept` in an
`Accepted: ...` comment. Integration requires the issue closed as *completed*. Awaiting
acceptance is not acceptance; green tests are not acceptance.

### 7. Integrate
`make issue.merge ISSUE=N` requires a clean tree, an accepted task (issue closed as *completed*) and
exactly one `*/N-*` branch, and runs in the checkout that is on `main`. It rebases the
branch onto the local `main`, runs `make check`, does `merge --ff-only` and deletes the worktree and the
local branch. It creates no version or tag: the CHANGELOG line stays in `[Unreleased]`.

If the rebase conflicts or the check fails, everything returns to the previous state. Resolve it on the
task branch and repeat.

**Then send `main`:** `git push --no-follow-tags origin main`. This is permanently authorized by the user
(28/12/2026) and covers only `main`: it publishes the source code and runs the CI, with no tag, version
or image. Never use force; if the push is refused, stop and tell the user. Tell the user that it was
sent and, when the CI finishes, whether it passed. A CI failure is fixed before the next release.

Do not send, and ask the user, when:
- the commits to be sent include a fix for a security vulnerability: it goes out together with its version;
- there is a local version not yet sent: `make release.push` sends it, with its own authorization.

### 8. Release a version
**The user decides when to release.** `make release` requires a clean `main` and gathers all
the tasks integrated since the last tag:

1. refuses if any of them is not accepted (reopened, for example);
2. runs `make check`;
3. increments the version and turns `[Unreleased]` into the version section;
4. creates the commit `Release version X`, with the list of issues, and the local annotated tag;
5. comments the version on each issue.

- `make release`: fixes, 0.2.0 → 0.2.1. `MINOR=1`: set of new features, 0.1.19 → 0.2.0.
  Ask the user which one, if they do not say.
- Use `DRY=1` first: it shows the tasks and the notes without changing anything.
- Urgent or security fix: integrate and release right away, with the same two commands. The
  version also carries what was already integrated; tell the user what else will ship.

### 9. Send
`make release.push` sends `main` up to the latest version, only its tag, and creates the version page
on GitHub. The page has the introduction and the CHANGELOG entries by type, the list of all the
issues in the version, the Docker image command and the link with all the differences. `DRY=1` shows the
full text without sending. What was integrated after the version is not part of it.
**Only with the user's authorization for that version:** approval of an earlier send does not
count for the next one.

**What it triggers:** the tag triggers `.github/workflows/docker.yml`, which runs the tests and, if
they pass, publishes the image to GHCR with the version tag **and as `latest`**. Tell the
user this when asking for authorization.

## Bug in unpublished work: reopen the task

If the bug exists **only in code not yet published** and there is a directly
related task (the one that introduced the defect or whose behavior it breaks), go back to
that task with a comment (symptom, cause, fix) instead
of creating another. If its issue is already closed, ask the user before reopening it
(`gh issue reopen N -R ebrgr/tunetrail`); `make issue.start ISSUE=N` then labels it `in progress`. A bug in an already published version always gets its own task and an entry
in `CHANGELOG.md`.

## References between commits and tasks

- `#60: ...` in the title — the commit belongs to the task (mandatory on the branch).
- To cite another task in the body, use `Ref #55` or `Part of #33`.
- Closing does not depend on a keyword in the commit: what closes is acceptance
  (`make issue.accept`), what takes it to `main` is `make issue.merge` and what creates the version is `make release`.

## What a good task contains

For a **bug**:
- **Symptom** — what the user observed (with reproduction steps).
- **Cause** — the defect in the code, when known (`file:line`).
- **Fix** — one or two lines about the intended change.
- **Since** — **published** (exists in the last tag, `git describe --tags --abbrev=0`)
  or **unpublished** (only in the work after it). A `git show <tag>:<file>`
  or `git grep <pattern> <tag>` settles it; do not look for *which* version introduced the bug.
  The answer decides whether `CHANGELOG.md` gets an entry (skill `changelog`).

For a **feature/change**: motivation and desired behavior, with verifiable
acceptance criteria.

Write the description in paragraphs without hard line breaks. Link dependencies
by number (`Depends on: #N`).

## Large tasks: sub-issues, not checklists

A parent issue tracks its children through GitHub sub-issues and through milestones,
whose progress GitHub counts by itself.
Do not keep manual `- [ ]` items in the description to track other tasks: they go
stale. Ideas that do not have a task yet go as a simple list, without checkboxes.

## Why it exists

Commit messages get lost; tasks are searchable, linkable and keep
findings, root cause and motivation — the record you will want when a
regression appears months later. Each version lists the accepted
tasks it contains, in the commit, in the tag and in the CHANGELOG.
