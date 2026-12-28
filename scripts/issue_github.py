"""GitHub Issues as the only record of the tasks (ISSUE-277).

A task is named by its issue number, written "#53". scripts/issue_map.json names the
repository and translates the ISSUE-NNN ids given to tasks before that to issue numbers.

A task is open or closed, and a label mirrors where it is: "open", "in progress"
or "closed" (the user's own names). Closing as completed is the user's
acceptance (no pull request is involved); closing as not planned cancels it. Every call
names the repository explicitly, so that gh never guesses it from the remotes.
"""
import json
import os
import re
import shlex
import subprocess

TIMEOUT = 30
OPEN, STARTED, CLOSED = "open", "in progress", "closed"
STATE_LABELS = {OPEN, STARTED, CLOSED}
# What a closed issue means: completed is the acceptance, not planned cancels the task.
ACCEPTED, CANCELLED = "accepted", "cancelled"
TYPE_LABELS = {"docs": "documentation"}
TYPES = {"bug", "feature", "enhancement", "documentation", "chore", "spike", "task"}
# The repository is public: text matching any of these never leaves the machine.
LEAKS = [(r"/Users/|/home/[a-z]|~/", "caminho da máquina"),
         (r"backlog/|estudos-locais|\.agents/", "referência a arquivo local"),
         (r"[\w.+-]+@[\w-]+\.[A-Za-z]{2,}", "e-mail"),
         (r"(?<![\w`./])@[A-Za-z]", "menção a usuário (@nome)")]


class GitHubError(Exception):
    """gh failed: offline, no access, Issues disabled or gh missing."""


class Unpublishable(Exception):
    """The text is not fit for a public repository."""


def gh(*args, body=None):
    # Every call is bounded so a dead network never hangs the workflow.
    cmd = shlex.split(os.environ.get("GH_BIN", "gh")) + [str(a) for a in args]
    try:
        result = subprocess.run(cmd, input=body, capture_output=True, text=True, errors="replace", timeout=TIMEOUT)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise GitHubError(str(exc))
    if result.returncode != 0:
        raise GitHubError((result.stderr or result.stdout).strip() or f"gh terminou com {result.returncode}")
    return result.stdout.strip()


def check_publishable(*texts):
    found = [label for pattern, label in LEAKS if any(re.search(pattern, t) for t in texts)]
    if found:
        raise Unpublishable(", ".join(found))


def labels_for(type_, areas=()):
    labels = [TYPE_LABELS.get(type_, type_)] if type_ else []
    return labels + list(areas)


def number_of(ref):
    return int(ref[1:])


class Mirror:
    def __init__(self, root):
        data = json.loads((root / "scripts/issue_map.json").read_text())
        self.repo = data["repo"]
        self.numbers = data["issues"]  # ISSUE-NNN -> issue number
        self._labels = None
        self._milestones = None

    def legacy(self, ref):
        # The ISSUE-NNN id a task had before issue numbers became the id, if any.
        return next((old for old, number in self.numbers.items() if number == number_of(ref)), None)

    # --- GitHub reads ------------------------------------------------------------

    def view(self, ref):
        return json.loads(gh("issue", "view", number_of(ref), "-R", self.repo,
                             "--json", "title,state,stateReason,labels,comments"))

    def record(self, ref):
        """The fields the workflow needs, read from the issue."""
        issue = self.view(ref)
        names = {l["name"] for l in issue["labels"]}
        status = STARTED if STARTED in names else OPEN
        if issue["state"] == "CLOSED":
            status = ACCEPTED if issue["stateReason"] == "COMPLETED" else CANCELLED
        kind = next(iter(sorted(names & TYPES)), "")
        # Titles written before the change still start with "ISSUE-NNN: ".
        return {"title": re.sub(r"^[A-Z]+-\d+:\s*", "", issue["title"]), "status": status,
                "type": "docs" if kind == "documentation" else kind}

    # --- GitHub writes -----------------------------------------------------------

    def ensure_labels(self, names):
        if self._labels is None:
            self._labels = {l["name"] for l in json.loads(gh("label", "list", "-R", self.repo, "--limit", "200", "--json", "name"))}
        for name in names:
            if name not in self._labels:
                gh("label", "create", name, "-R", self.repo, "--color", "ededed", "--force")
                self._labels.add(name)

    def ensure_milestone(self, title):
        if self._milestones is None:
            listed = gh("api", f"repos/{self.repo}/milestones?state=all&per_page=100")
            self._milestones = {m["title"] for m in json.loads(listed)}
        if title not in self._milestones:
            gh("api", f"repos/{self.repo}/milestones", "-f", f"title={title}")
            self._milestones.add(title)

    def create(self, title, description, labels, milestone):
        """Open a new task; returns its issue number."""
        check_publishable(title, description)
        args = ["issue", "create", "-R", self.repo, "--title", title, "--body-file", "-"]
        labels = [*labels, OPEN]
        self.ensure_labels(labels)
        for label in labels:
            args += ["--label", label]
        if milestone:
            self.ensure_milestone(milestone)
            args += ["--milestone", milestone]
        out = gh(*args, body=description.strip() + "\n")
        match = re.search(r"/issues/(\d+)\s*$", out)
        if not match:
            raise GitHubError(f"não foi possível ler o número da issue criada: {out}")
        return int(match[1])

    def comment(self, ref, text):
        check_publishable(text)
        issue = self.view(ref)
        if not any(c["body"].strip() == text.strip() for c in issue["comments"]):
            gh("issue", "comment", number_of(ref), "-R", self.repo, "--body-file", "-", body=text)

    def set_state(self, ref, label):
        # Keep exactly one state label on the issue.
        names = {l["name"] for l in self.view(ref)["labels"]}
        args = [a for name in sorted(names & STATE_LABELS - {label}) for a in ("--remove-label", name)]
        if label not in names:
            self.ensure_labels([label])
            args += ["--add-label", label]
        if args:
            gh("issue", "edit", number_of(ref), "-R", self.repo, *args)

    def accept(self, ref, message):
        # Only ever run on the user's decision: closing as completed is the acceptance.
        self.comment(ref, f"Accepted: {message}")
        gh("issue", "close", number_of(ref), "-R", self.repo, "--reason", "completed")
        self.set_state(ref, CLOSED)

    def release(self, tag, notes):
        """Create the release page of a pushed tag; running it again changes nothing."""
        try:
            gh("release", "create", tag, "-R", self.repo, "--verify-tag", "--title", tag, "--notes-file", "-", body=notes)
        except GitHubError as exc:
            if "already exists" not in str(exc):
                raise
