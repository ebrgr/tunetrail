---
name: changelog
description: Keep CHANGELOG.md current. When a change is user-visible — a new feature, a changed or removed behavior, a bug fix a user could have hit, or a UI/config/deployment change — add a one-line entry under the [Unreleased] section of CHANGELOG.md, in the same commit, ending with the task/issue ID. Skip purely internal changes (refactors with no behavior change, tests, CI/tooling, dependency bumps, internal docs and agent instructions). Also covers how [Unreleased] becomes a dated version section when the work is published.
---

# Changelog maintenance

`CHANGELOG.md` is the user-facing record of what changed between versions — what a
user reads when deciding whether and what to upgrade. Keep it current *as you
work*, not retroactively at release time.

The file follows [Keep a Changelog](https://keepachangelog.com/): a
`## [Unreleased]` section on top, then one `## [X.Y] - YYYY-MM-DD` section per
published version, newest first.

## When to add an entry

Add a one-liner under `## [Unreleased]` when the change is **user-visible**:

- A new feature or capability.
- A change to existing behavior a user would notice (a default, a flow, wording,
  a state name).
- A bug fix a user could have hit **on the latest published version** — see below.
- A UI/UX change, a new or changed config option, or a change to how the project
  is installed, run or deployed.
- Anything security-relevant.

**Don't** add an entry for internal-only work: refactors with no behavior change,
test-only changes, CI/tooling, formatting, dependency bumps that don't change
behavior, internal docs (design notes, studies, task records, agent instructions).
The test: *"would a user reading the release notes care?"* If no, skip it. If
genuinely unsure, ask.

### A bug that never shipped gets no entry

**A fix for a bug that only ever existed in unpublished code is internal work**,
however real the defect was. The broken version was never anybody's: an entry for
it describes a repair to something no user has seen. The feature's own
`### Added` / `### Changed` entry is the whole story, and it is already true.

This is common. Building or reworking a feature turns up defects in the new code;
each correctly gets tracked and fixed, and none belongs in the notes. Release
notes that list every fix made during development mostly describe the project's
internal history, not anything a user lived with.

The task says which: its **Since** line records whether the defect is reachable
on the latest published version (`git describe --tags --abbrev=0`) or only in work
since it (see the `issue-first` skill). When it is both — new code repeating an
old limitation on a new path — **the entry covers only the published half**,
which is usually narrower than the task title.

Decide it when you write the entry, not at release time: you know then.

## How to write it

- **One line, in plain user-facing language** — describe the *effect*, not the
  code. Good: "Options popover no longer closes when you move the cursor onto
  it." Bad: "add transparent hover bridge to #options-control".
- **One sentence, ending with the task ID**, always the GitHub issue number, `(#65)`.
  Entries written before 22/12/2026 keep their `(ISSUE-NNN)` id. The entry answers *what changed for me?*; the
  task answers *why, and how*.

  ```
  ✓  Activity entries now link to their album (#65).
  ✗  Activity entries about a particular album now lead with that album's name,
     and the name is a link — click it and the album's detail opens over your
     library. It's a normal URL, so you can bookmark or share it and it still
     works after a reload. The name is recorded with the entry, so older
     entries stay readable even after the album is renamed…
  ```

  The second is accurate, and nobody will read it. **Rationale, mechanism and
  edge cases belong in the task and the commit** — putting them here turns a
  scannable list into an essay.
- **Two lines is the ceiling**, and only when one genuinely won't carry the
  meaning. A caveat is a signal the task should carry it.
- Match the language and voice of the existing entries; keep it terse.
- Put it in the **same commit** as the change, at the top of `## [Unreleased]`.
- Group entries under `### Added`, `### Changed`, `### Fixed`, `### Removed` or
  `### Security`. A single stray entry doesn't need a group.

## On release

A merged task keeps its entry under `## [Unreleased]`. `make release` later turns
everything there into `## [X.Y.Z] - YYYY-MM-DD`, leaves a fresh `[Unreleased]`
above it and writes `- No user-visible changes (#65).` when there was nothing, all
in the commit the tag points at. That section **is** the release notes, also on the
GitHub release page. Don't edit the headings by hand.

Several tasks share `[Unreleased]`: add your line under the group that already exists
(`### Fixed`, for example). `make release` joins repeated groups and orders them.

For a set of features (`MINOR=1`), first write a short introduction right below
`## [Unreleased]`, above the groups, in its own commit: one to three sentences on what
matters most, then anything the operator must do or know before updating (migration,
changed default, removed option). It opens the release page. Show the user the text
from `make release DRY=1` and `make release.push DRY=1` before asking to send it.

**Never invent entries at release time** — they should already be there from
the work. The one exception is an entry that was *owed* and never written: before
releasing, skim `git log <last-tag>..HEAD` for user-visible changes with no entry.
Adding a missing one then is a repair, not a retrofit, and goes in the task's
branch, or in its own commit on `main`, before `make release`.

Read the section in `make release DRY=1`, as the user will: a wall of prose is the
moment to tighten it, because after the tag the notes are part of history.

## Language

Write every CHANGELOG.md entry in English, even when the task, the conversation or the UI strings are in Portuguese. User decision, 2026-11-20.
