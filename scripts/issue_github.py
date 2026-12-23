"""GitHub Issues as the record of the tasks that live there (ISSUE-277).

A task is either local (Backlog.md only) or on GitHub (the issue is its only record).
backlog/github.json is the switch: without it, or with ISSUE_GITHUB=0, nothing here is used.
A task on GitHub is named by its issue number, written "#53". The map in that file only
translates the ISSUE-NNN ids given to tasks before the change to their issue number.

A task there is open or closed, and a label mirrors where it is: "open", "in progress"
or "closed" (the user's own names). Closing as completed is the user's
acceptance (no pull request is involved); closing as not planned cancels it. Every call
names the repository explicitly: this one is a fork, and gh could otherwise pick the
original project.
"""
import contextlib
import fcntl
import json
import os
import re
import shlex
import subprocess

TIMEOUT = 30
CRITERIA_HEADING = "## Acceptance criteria"
OPEN_LABEL, STARTED_LABEL, CLOSED_LABEL = "open", "in progress", "closed"
STATE_LABELS = {OPEN_LABEL, STARTED_LABEL, CLOSED_LABEL}
TYPE_LABELS = {"docs": "documentation"}
TYPES = {"bug", "feature", "enhancement", "documentation", "chore", "spike", "task"}
AREA_LABELS = {"ingestao": "ingest", "catalogo": "catalog", "imagens": "images", "banco": "database",
               "validacao": "validation", "processo": "process", "operacao": "operations"}
MILESTONES = {"m-6": "0.x maintenance", "m-8": "TuneTrail 1.0", "m-9": "Phase 0 · Foundation",
              "m-10": "Phase 1 · Responsive UI", "m-11": "Phase 2 · Reliable ingest",
              "m-12": "Phase 3 · Integrations", "m-13": "Phase 4 · Insights",
              "m-14": "Phase 5 · Sharing", "m-15": "Phase 6 · Operations"}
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


def labels_for(type_, areas=(), priority=""):
    labels = [TYPE_LABELS.get(type_, type_)] if type_ else []
    labels += [AREA_LABELS.get(name, name) for name in areas]
    if priority:
        labels.append(f"priority:{priority}")
    return labels


def compose(description, criteria, depends=()):
    # criteria is a list of (checked, text).
    parts = [description.strip()]
    if criteria:
        parts.append(CRITERIA_HEADING + "\n" + "\n".join(f"- [{'x' if done else ' '}] {text}" for done, text in criteria))
    if depends:
        parts.append("Depends on: " + ", ".join(depends))
    return "\n\n".join(p for p in parts if p) + "\n"


def tick_criteria(body, criteria):
    """Tick the criteria that are checked locally; nothing changes if the lists differ in size."""
    start = body.rfind(CRITERIA_HEADING)
    if start < 0:
        return body
    end = body.find("\n## ", start + len(CRITERIA_HEADING))
    end = len(body) if end < 0 else end
    boxes = list(re.finditer(r"^- \[([ xX])\]", body[start:end], re.M))
    if len(boxes) != len(criteria):
        return body
    section = list(body[start:end])
    for box, (done, _) in zip(boxes, criteria):
        if done:
            section[box.start(1)] = "x"
    return body[:start] + "".join(section) + body[end:]


class Mirror:
    def __init__(self, root, prefix="ISSUE"):
        self.root = root
        self.prefix = prefix.upper()
        self.path = root / "backlog/github.json"
        self._labels = None
        self._milestones = None

    def enabled(self):
        return os.environ.get("ISSUE_GITHUB") != "0" and self.path.exists()

    def read(self):
        data = json.loads(self.path.read_text()) if self.path.exists() else {}
        data.setdefault("repo", None)
        data.setdefault("issues", {})
        return data

    def write(self, data):
        tmp = self.path.with_suffix(".json.tmp")
        tmp.write_text(json.dumps(data, indent=2, sort_keys=True, ensure_ascii=False) + "\n")
        os.replace(tmp, self.path)

    @contextlib.contextmanager
    def lock(self):
        # backlog/ is shared by every worktree: serialize agents so none takes the same number.
        with open(self.root / "backlog/.github.lock", "w") as handle:
            fcntl.flock(handle, fcntl.LOCK_EX)
            yield

    def number(self, ref):
        # "#53" is the issue number itself; an older ISSUE-NNN id goes through the map.
        if not self.enabled():
            return None
        if ref.startswith("#"):
            return int(ref[1:])
        entry = self.read()["issues"].get(ref)
        return entry.get("number") if entry else None

    def legacy(self, ref):
        # The ISSUE-NNN id a task had before issue numbers became the id, if any.
        number = self.number(ref)
        found = [old for old, entry in self.read()["issues"].items() if entry.get("number") == number]
        return found[0] if number and found else None

    # --- GitHub reads ------------------------------------------------------------

    def own_issues(self, repo):
        # Only issues opened by this account: anyone may open one on a public repository.
        return json.loads(gh("issue", "list", "-R", repo, "--author", "@me", "--state", "all",
                             "--limit", "1000", "--json", "number,title,body,state"))

    def find(self, repo, ref):
        # Recovers the number when a create succeeded without an answer.
        found = [i["number"] for i in self.own_issues(repo) if re.match(rf"{ref}(?!\d)", i["title"])]
        return min(found) if found else None

    def view(self, ref):
        number = self.number(ref)
        if not number:
            raise GitHubError(f"{ref} não está no mapa")
        return json.loads(gh("issue", "view", number, "-R", self.read()["repo"],
                             "--json", "title,state,stateReason,labels,comments"))

    def record(self, ref):
        """The fields the workflow needs, read from the issue."""
        issue = self.view(ref)
        names = {l["name"] for l in issue["labels"]}
        status = "Em andamento" if STARTED_LABEL in names else "Aberta"
        if issue["state"] == "CLOSED":
            status = "Done" if issue["stateReason"] == "COMPLETED" else "Cancelada"
        kind = next(iter(sorted(names & TYPES)), "")
        # Titles written before the change still start with "ISSUE-NNN: ".
        return {"title": re.sub(r"^[A-Z]+-\d+:\s*", "", issue["title"]), "status": status,
                "type": "docs" if kind == "documentation" else kind, "accepted": status == "Done"}

    # --- GitHub writes -----------------------------------------------------------

    def ensure_labels(self, repo, names):
        if self._labels is None:
            self._labels = {l["name"] for l in json.loads(gh("label", "list", "-R", repo, "--limit", "200", "--json", "name"))}
        for name in names:
            if name not in self._labels:
                gh("label", "create", name, "-R", repo, "--color", "ededed", "--force")
                self._labels.add(name)

    def ensure_milestone(self, repo, title):
        if self._milestones is None:
            listed = gh("api", f"repos/{repo}/milestones?state=all&per_page=100")
            self._milestones = {m["title"] for m in json.loads(listed)}
        if title not in self._milestones:
            gh("api", f"repos/{repo}/milestones", "-f", f"title={title}")
            self._milestones.add(title)

    def create(self, repo, title, body, labels, milestone):
        check_publishable(title, body)
        args = ["issue", "create", "-R", repo, "--title", title, "--body-file", "-"]
        labels = [*labels, OPEN_LABEL]
        self.ensure_labels(repo, labels)
        for label in labels:
            args += ["--label", label]
        if milestone:
            self.ensure_milestone(repo, milestone)
            args += ["--milestone", milestone]
        out = gh(*args, body=body)
        match = re.search(r"/issues/(\d+)\s*$", out)
        if not match:
            raise GitHubError(f"não foi possível ler o número da issue criada: {out}")
        return int(match[1])

    def new_issue(self, title, description, labels, milestone):
        """Open a brand-new task directly on GitHub; the issue number is its id."""
        number = self.create(self.read()["repo"], title, compose(description, []), labels, milestone)
        return f"#{number}", number

    def comment(self, ref, text):
        check_publishable(text)
        issue = self.view(ref)
        if not any(c["body"].strip() == text.strip() for c in issue["comments"]):
            gh("issue", "comment", self.number(ref), "-R", self.read()["repo"], "--body-file", "-", body=text)

    def set_state(self, ref, label):
        # Keep exactly one state label on the issue.
        repo = self.read()["repo"]
        names = {l["name"] for l in self.view(ref)["labels"]}
        args = [a for name in sorted(names & STATE_LABELS - {label}) for a in ("--remove-label", name)]
        if label not in names:
            self.ensure_labels(repo, [label])
            args += ["--add-label", label]
        if args:
            gh("issue", "edit", self.number(ref), "-R", repo, *args)

    def accept(self, ref, message):
        # Only ever run on the user's decision: closing as completed is the acceptance.
        self.comment(ref, f"Accepted: {message}")
        gh("issue", "close", self.number(ref), "-R", self.read()["repo"], "--reason", "completed")
        self.set_state(ref, CLOSED_LABEL)

    def release(self, tag, notes):
        """Create the release page of a pushed tag; running it again changes nothing."""
        try:
            gh("release", "create", tag, "-R", self.read()["repo"], "--verify-tag", "--title", tag, "--notes-file", "-", body=notes)
        except GitHubError as exc:
            if "already exists" not in str(exc):
                raise
