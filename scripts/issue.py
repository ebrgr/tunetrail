#!/usr/bin/env python3
"""Drive the Backlog.md issue cycle: create, start, send for review, accept, merge and release.

A task is either local (Backlog.md) or on GitHub Issues (ISSUE-277): once it is on GitHub
its local copy is archived and scripts/issue_github.py reads and writes the issue instead.
A task on GitHub is named by its issue number: "#53" in commits, "fix/53-slug" as branch.

Merging an accepted task (status Done with an "Aceite" comment) rebases its branch onto
main, runs the checks and fast-forwards main, with no version. A release turns everything
merged since the last tag into one version: checks, bump, CHANGELOG section and tag (#84).
Only the push command sends anything.
"""
import argparse
from datetime import date
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import unicodedata

sys.path.insert(0, str(Path(__file__).resolve().parent))
import issue_github  # noqa: E402  (sibling module, also when loaded by the tests)

ROOT = Path(__file__).resolve().parent.parent
TASKS = ROOT / "backlog/tasks"
VERSION_FILE = ROOT / "internal/version/VERSION"
CHANGELOG = ROOT / "CHANGELOG.md"
# Overridable so tests can run in a disposable repository without real tools.
BACKLOG = shlex.split(os.environ.get("BACKLOG_BIN", "backlog"))
CHECK_CMD = os.environ.get("CHECK_CMD", "make check")
MAIN = os.environ.get("MAIN_BRANCH", "main")
REMOTE = os.environ.get("PUSH_REMOTE", "origin")


def read_prefix():
    # Task IDs follow Backlog.md's task_prefix (e.g. "issue" -> ISSUE-060).
    config = ROOT / "backlog/config.yml"
    match = re.search(r'^task_prefix:\s*["\']?([A-Za-z]+)', config.read_text(), re.M) if config.exists() else None
    # backlog/ is local-only (ISSUE-276), so a fresh worktree may lack config.yml;
    # fall back to the project's own prefix instead of Backlog.md's generic "task".
    return (match[1] if match else "issue").lower()


PREFIX = read_prefix()
BRANCH_PREFIX = {"bug": "fix", "feature": "feat", "enhancement": "feat", "docs": "docs", "spike": "spike"}


class Fail(Exception):
    pass


def run(*cmd, capture=True, check=True, cwd=None):
    # External commands run from the repository root unless told otherwise (an Orca
    # worktree, ISSUE-129); failures stop the flow.
    # Output is only shown or compared; undecodable bytes (e.g. a merge summary with
    # binary evidence names) must not abort a merge halfway (seen in ISSUE-107).
    result = subprocess.run(cmd, cwd=cwd or ROOT, capture_output=capture, text=True, errors="replace")
    if check and result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip() if capture else ""
        raise Fail(f"falhou: {' '.join(cmd)}" + (f"\n{detail}" if detail else ""))
    return result.stdout.strip() if capture else ""


def git(*args, **kw):
    return run("git", *args, **kw)


def backlog(*args, cwd=None):
    return run(*BACKLOG, *args, "--plain", cwd=cwd)


def orca_bin():
    # The Orca CLI ships inside the app bundle and is not always on PATH (ISSUE-129).
    found = os.environ.get("ORCA_BIN") or shutil.which("orca")
    bundled = "/Applications/Orca.app/Contents/Resources/bin/orca"
    if not found and os.path.exists(bundled):
        found = bundled
    if not found:
        raise Fail("CLI do Orca não encontrada; defina ORCA_BIN")
    return found


def worktree_of(branch):
    # Path of a linked worktree that has this branch checked out, if any.
    path = None
    for line in git("worktree", "list", "--porcelain").splitlines():
        if line.startswith("worktree "):
            path = line[len("worktree "):]
        elif line == f"branch refs/heads/{branch}" and path and Path(path).resolve() != ROOT.resolve():
            return path
    return None


def task_number(value):
    # Accept 60, 060, ISSUE-060 or issue-60 and normalize to the zero-padded number.
    match = re.fullmatch(rf"(?i)(?:{PREFIX}-)?0*(\d+)", value.strip())
    if not match:
        raise Fail(f"tarefa inválida: {value}")
    return f"{int(match[1]):03d}"


def task_id(num):
    return f"{PREFIX.upper()}-{num}"


def resolve(value):
    """The task named on the command line, as "#53" (GitHub) or "ISSUE-060" (local).

    While tasks live on GitHub a bare number is the issue number. An ISSUE-NNN id written in
    full is a task from before that: it becomes its issue number when the map has it.
    """
    text = value.strip()
    github = mirror()
    old = re.fullmatch(rf"(?i){PREFIX}-0*(\d+)", text)
    if old or not github.enabled():
        ref = task_id(task_number(text))
        number = github.number(ref)
        return f"#{number}" if number else ref
    match = re.fullmatch(r"#?0*(\d+)", text)
    if not match:
        raise Fail(f"tarefa inválida: {value}")
    return f"#{int(match[1])}"


def on_github(ref):
    return ref.startswith("#")


def branch_key(ref):
    # The part of the branch name that carries the task: "53" or "issue-060".
    return ref[1:] if on_github(ref) else ref.lower()


def issue_arg(ref):
    # What to type after ISSUE= to name this task again.
    return ref[1:] if on_github(ref) else str(int(ref.split("-")[1]))


def task_file(num):
    matches = sorted(TASKS.glob(f"{PREFIX}-{num} - *.md"))
    if len(matches) != 1:
        raise Fail(f"{task_id(num)}: esperado um arquivo em backlog/tasks, encontrados {len(matches)}")
    return matches[0]


def front_field(front, key):
    # Backlog.md folds long titles into YAML block scalars (">-"); join their indented lines.
    match = re.search(rf"^{key}:[ \t]*(.*)$", front, re.M)
    if not match:
        return ""
    value = match[1].strip()
    if value in (">", ">-", "|", "|-"):
        lines = []
        for line in front[match.end():].split("\n")[1:]:
            if not line.startswith((" ", "\t")):
                break
            lines.append(line.strip())
        return (" " if value.startswith(">") else "\n").join(lines)
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
        value = value[1:-1].replace("''", "'")
    return value


def parse_task(text, path):
    # Parse only the fields the workflow needs from the Backlog.md frontmatter.
    front = text.split("---", 2)[1] if text.startswith("---") else ""
    fields = {key: front_field(front, key) for key in ("title", "status", "type")}
    comments = text.split("<!-- COMMENTS:BEGIN -->", 1)[-1] if "<!-- COMMENTS:BEGIN -->" in text else ""
    fields["accepted"] = bool(re.search(r"^Aceite\b", comments, re.M | re.I))
    fields["path"] = path
    return fields


def read_task(ref):
    # ISSUE-276: backlog/ is untracked and lives only in the main checkout (worktrees link to it),
    # so there is a single copy of each task record and no per-branch version to look up.
    # ISSUE-277: a task on GitHub has the issue as its only record.
    if on_github(ref):
        try:
            return {**mirror().record(ref), "path": None, "github": True}
        except issue_github.GitHubError as exc:
            raise Fail(f"{ref} só existe no GitHub e ele não respondeu: {exc}")
    path = task_file(task_number(ref))
    return parse_task(path.read_text(), path)


def move_task(ref, task, status, note, public_note, assign=True):
    # Status change plus the reason, in whichever record holds the task. On GitHub the reason is
    # a public comment (English) and the only label change is to "in progress".
    if task.get("github"):
        github = mirror()
        github.comment(ref, public_note)
        if status == "Em andamento":
            github.set_state(ref, issue_github.STARTED_LABEL)
        return
    args = ["task", "edit", ref, "-s", status]
    if assign:
        args += ["-a", f"@{author()}"]
    backlog(*args, "--comment", note, "--comment-author", author(), cwd=ROOT)


def require_open(ref, task):
    if task["status"] in ("Done", "Cancelada"):
        raise Fail(f"{ref} está {task['status']}; reabra-a antes de retomar o trabalho")


def front_list(front, key):
    # Block lists such as "labels:\n  - api"; an inline "[]" is an empty list.
    match = re.search(rf"^{key}:[ \t]*\n((?:[ \t]+- .*\n?)*)", front, re.M)
    return [line.strip()[2:].strip("'\"") for line in match[1].splitlines()] if match else []


def section(text, name):
    match = re.search(rf"<!-- {name}:BEGIN -->\n?(.*?)<!-- {name}:END -->", text, re.S)
    return match[1].strip() if match else ""


def criteria_of(text):
    # Acceptance criteria as (checked, text); wrapped lines belong to the previous item.
    items = []
    for line in section(text, "AC").splitlines():
        match = re.match(r"- \[([ xX])\] (?:#\d+ )?(.*)", line)
        if match:
            items.append((match[1] != " ", match[2].strip()))
        elif items and line.strip():
            items[-1] = (items[-1][0], f"{items[-1][1]} {line.strip()}")
    return items


def record(ref):
    """Everything the GitHub mirror reads from a local task; None when the file is gone."""
    try:
        text = task_file(task_number(ref)).read_text()
    except Fail:
        return None
    front = text.split("---", 2)[1] if text.startswith("---") else ""
    task = parse_task(text, None)
    versions = re.findall(r"^Publicação: versão (\d+(?:\.\d+)+)", text, re.M)
    return {"title": plain_title(task["title"]), "status": task["status"], "type": task["type"],
            "accepted": task["accepted"], "priority": front_field(front, "priority"),
            "labels": front_list(front, "labels"), "milestone": front_field(front, "milestone"),
            "description": section(text, "SECTION:DESCRIPTION"), "criteria": criteria_of(text),
            "version": versions[-1] if versions else ""}


def mirror():
    return issue_github.Mirror(ROOT, PREFIX)


def plain_title(title):
    # Drop the "NNN — " prefix used by task titles.
    return re.sub(r"^\d+\s*[—-]\s*", "", title)


def slugify(text, words=5):
    ascii_text = unicodedata.normalize("NFKD", text).encode("ascii", "ignore").decode()
    parts = re.findall(r"[a-z0-9]+", ascii_text.lower())
    return "-".join(parts[:words]) or "tarefa"


def branch_name(ref, task):
    prefix = BRANCH_PREFIX.get(task["type"].lower(), "chore")
    return f"{prefix}/{branch_key(ref)}-{slugify(plain_title(task['title']))}"


def prefixes(ref):
    # Commit prefixes of the task: its id and, for a task renamed to its issue number, the
    # ISSUE-NNN id that its existing branch and commits may still carry.
    old = mirror().legacy(ref) if on_github(ref) else None
    return [ref, old] if old else [ref]


def find_branch(ref):
    branches = git("for-each-ref", "refs/heads", "--format=%(refname:short)").splitlines()
    keys = "|".join(re.escape(branch_key(name)) for name in prefixes(ref))
    found = [b for b in branches if re.fullmatch(rf"[^/]+/(?:{keys})(-.*)?", b)]
    if len(found) > 1:
        raise Fail(f"{ref}: mais de uma branch: {', '.join(found)}")
    return found[0] if found else None


def keep_hash_lines():
    # A commit title such as "#53: Fix" is a comment line for git's editor and would be dropped
    # on amend or reword; use another comment character in this repository.
    git("config", "core.commentChar", ";")


def dirty_paths():
    # Tracked changes only: backlog/ is untracked (ISSUE-276), so the task record never shows up here.
    return git("-c", "core.quotepath=false", "diff", "--name-only", "HEAD").splitlines()


def require_clean():
    dirty = dirty_paths()
    if dirty:
        raise Fail("árvore com mudanças não commitadas:\n  " + "\n  ".join(dirty))


def author():
    return os.environ.get("ISSUE_AUTHOR") or git("config", "user.name") or "agente"


def cmd_new(args):
    # IDs come from Backlog.md (archived tasks included); the "NNN — " title prefix must match them.
    ids = [int(m[1]) for p in (ROOT / "backlog").rglob(f"{PREFIX}-*.md") if (m := re.match(rf"{PREFIX}-(\d+)", p.name))]
    github = mirror()
    if github.enabled() and not args.local:
        # ISSUE-277: a new task is opened on GitHub only, in English; --local keeps it private.
        labels = issue_github.labels_for(args.type, [l for l in args.labels.split(",") if l])
        milestone = issue_github.MILESTONES.get(args.milestone, args.milestone)
        ref, number = github.new_issue(args.title, args.description, labels, milestone)
        print(f"{ref} criada no GitHub: {args.title}")
        print(f"Próximo passo: make issue.start ISSUE={number}")
        return
    guess = f"{max(ids, default=0) + 1:03d}"
    cmd = ["task", "create", f"{guess} — {args.title}", "-s", "Aberta", "--type", args.type]
    if args.labels:
        cmd += ["-l", args.labels]
    if args.description:
        cmd += ["-d", args.description]
    if args.milestone:
        cmd += ["-m", args.milestone]
    out = backlog(*cmd)
    match = re.search(rf"Task {PREFIX}-(\d+)", out, re.I)
    if not match:
        raise Fail("não foi possível ler o ID criado:\n" + out)
    num = f"{int(match[1]):03d}"
    if num != guess:
        backlog("task", "edit", task_id(num), "-t", f"{num} — {args.title}")
    print(f"{task_id(num)} criada: {num} — {args.title}")
    print(f"Próximo passo: make issue.start ISSUE={int(num)}")


def cmd_start(args):
    ref = resolve(args.iss)
    task = read_task(ref)
    require_open(ref, task)
    require_clean()
    branch = find_branch(ref)
    if branch:
        git("checkout", branch)
        note = f"Retomada na branch `{branch}`."
    else:
        branch = branch_name(ref, task)
        git("checkout", "-b", branch, MAIN)
        note = f"Início: branch `{branch}` criada a partir de `{MAIN}`."
    if task["status"] != "Em andamento":
        move_task(ref, task, "Em andamento", note, f"Work started on branch `{branch}`.")
    if on_github(ref):
        keep_hash_lines()
    print(f"{ref} em andamento na branch {branch}")
    print(f"Commits devem começar com '{ref}: '")


def cmd_worktree(args):
    # Start a task in its own Orca worktree instead of switching the main checkout (ISSUE-129).
    ref = resolve(args.iss)
    task = read_task(ref)
    require_open(ref, task)
    branch = find_branch(ref)
    if branch and worktree_of(branch):
        print(f"{ref} já tem worktree em {worktree_of(branch)}")
        return
    if branch:
        raise Fail(f"a branch {branch} já existe fora de uma worktree; continue com make issue.start ou remova-a")
    branch = branch_name(ref, task)
    cmd = [orca_bin(), "worktree", "create", "--repo", f"path:{ROOT}", "--name", f"{PREFIX}-{issue_arg(ref)}" if on_github(ref) else ref.lower(),
           "--branch", branch, "--base-branch", MAIN, "--setup", "run",
           "--comment", f"{ref} — {plain_title(task['title'])}", "--json"]
    if args.agent:
        cmd += ["--agent", args.agent]
    run(*cmd)
    path = worktree_of(branch)
    if not path:
        raise Fail(f"o Orca não criou a worktree da branch {branch}")
    # backlog/ is local-only since ISSUE-276 and the worktree only links to it once Orca's
    # setup finishes, which can be after this point: edit the single copy from ROOT instead.
    move_task(ref, task, "Em andamento", f"Início: worktree Orca `{path}` na branch `{branch}` criada a partir de `{MAIN}`.",
              f"Work started on branch `{branch}`.")
    if on_github(ref):
        keep_hash_lines()
    print(f"{ref} em andamento na worktree {path} (branch {branch})")
    print(f"Commits devem começar com '{ref}: '")


def release_worktree(branch):
    # A branch checked out in another worktree cannot be checked out here: remove the
    # worktree first, only when it has nothing uncommitted (its commits stay on the branch).
    path = worktree_of(branch)
    if not path:
        return
    if git("status", "--porcelain", cwd=path):
        raise Fail(f"a worktree {path} tem mudanças não commitadas; commite ou descarte antes de removê-la")
    try:
        run(orca_bin(), "worktree", "rm", "--worktree", f"path:{path}", "--json")
    except Fail:
        git("worktree", "remove", path)
    print(f"  worktree {path} removida (branch {branch} preservada)")


def cmd_review(args):
    ref = resolve(args.iss)
    task = read_task(ref)
    branch = find_branch(ref)
    current = git("rev-parse", "--abbrev-ref", "HEAD")
    if branch != current:
        raise Fail(f"rode na branch da tarefa ({branch or 'inexistente'}); atual: {current}")
    # On GitHub any open issue can be sent for review.
    if task["status"] not in (("Aberta", "Em andamento") if task.get("github") else ("Em andamento", "Planejada")):
        raise Fail(f"{ref} está '{task['status']}'; esperado Em andamento")
    print(f"$ {CHECK_CMD}")
    run(*shlex.split(CHECK_CMD), capture=False)
    # On GitHub the verification note is public: write it in English, without local paths.
    move_task(ref, task, "Aguardando aceite", args.message, args.message, assign=False)
    # Agents must relay this notice: the acceptance step is optional but never silent.
    print(f"{ref} aguardando aceite do usuário")
    print(f"AVISO ao usuário: {ref} — {plain_title(task['title'])} está em Aguardando aceite.")
    print(f"  Verificação: {args.message}")
    if task.get("github"):
        print("  No GitHub a issue segue aberta: fechá-la é decisão do usuário.")
    print(f"  Depois do aceite (Done): make issue.merge ISSUE={issue_arg(ref)}")


def cmd_accept(args):
    # Records the user's explicit acceptance; agents run it only after the user says so.
    ref = resolve(args.iss)
    task = read_task(ref)
    if task["status"] == "Done" and task["accepted"]:
        print(f"{ref} já está Done com aceite")
        return
    if task["status"] == "Cancelada":
        raise Fail(f"{ref} foi cancelada; reabra-a antes")
    if task.get("github"):
        mirror().accept(ref, args.message)
    else:
        backlog("task", "edit", ref, "-s", "Done",
                "--comment", f"Aceite: {args.message}", "--comment-author", author())
    print(f"{ref} aceita pelo usuário (Done)")


def group_entries(body):
    # Several tasks write under [Unreleased], so a group may appear more than once: join equal
    # groups and list them in a fixed order. Text above the first group is the introduction.
    intro, *parts = re.split(r"^### (.+)\n", body, flags=re.M)
    groups = {}
    for name, entries in zip(parts[::2], parts[1::2]):
        groups.setdefault(name.strip(), []).append(entries.strip())
    order = ["Security", "Added", "Changed", "Deprecated", "Fixed", "Removed"]
    names = sorted(groups, key=lambda name: order.index(name) if name in order else len(order))
    blocks = [intro.strip()] + [f"### {name}\n\n" + "\n".join(e for e in groups[name] if e) for name in names]
    return "\n" + "\n\n".join(b for b in blocks if b) + "\n\n"


def roll_changelog(text, version, today, ref):
    # Keep a fresh [Unreleased] and turn its current entries into the release section.
    match = re.search(r"^## \[Unreleased\][^\n]*\n?", text, re.M)
    if not match:
        raise Fail("CHANGELOG.md sem a seção '## [Unreleased]'")
    head, rest = text[:match.start()], text[match.end():]
    nxt = re.search(r"^## \[", rest, re.M)
    body, tail = (rest[:nxt.start()], rest[nxt.start():]) if nxt else (rest, "")
    body = group_entries(body) if body.strip() else f"\n- No user-visible changes ({ref}).\n\n"
    return f"{head}## [Unreleased]\n\n## [{version}] - {today}\n{body}{tail}".rstrip("\n") + "\n"


def next_version(minor=False):
    # Keep release tags and changelog sections on the same SemVer sequence as scripts/version.py.
    current = VERSION_FILE.read_text().strip()
    match = re.fullmatch(r"0\.(0|[1-9]\d*)\.(0|[1-9]\d*)", current)
    if not match:
        raise Fail(f"versão inválida: {current}")
    line, patch = int(match[1]), int(match[2])
    return current, f"0.{line + 1}.0" if minor else f"0.{line}.{patch + 1}"


def changelog_section(text, version):
    # The body of one released section; it doubles as the notes of the GitHub release page.
    match = re.search(rf"^## \[{re.escape(version)}\][^\n]*\n(.*?)(?=^## \[|\Z)", text, re.M | re.S)
    return match[1].strip() if match else ""


def require_accepted(ref, task):
    if task["status"] != "Done":
        raise Fail(f"{ref} está '{task['status']}'; só integra ou lança tarefa Done (aceita pelo usuário)")
    if not task["accepted"]:
        raise Fail(f"{ref} está Done sem comentário 'Aceite: ...' do usuário")


def undo_merge(branch, old, where, start):
    # Put the task branch and the main checkout back where they were before a failed integration.
    git("rebase", "--abort", check=False, cwd=where)
    if git("rev-parse", "--abbrev-ref", "HEAD", cwd=where) == branch:
        git("reset", "--hard", old, cwd=where)
    else:
        git("branch", "-f", branch, old)
    if git("rev-parse", "--abbrev-ref", "HEAD") != start:
        git("checkout", start)


def cmd_merge(args):
    """Bring an accepted task into main, without a version or a tag (#84)."""
    ref = resolve(args.iss)
    branch = find_branch(ref)
    task = read_task(ref)
    # Validate everything before touching the repository.
    require_accepted(ref, task)
    require_clean()
    if not branch:
        raise Fail(f"{ref}: nenhuma branch local '*/{branch_key(ref)}-*'")
    if worktree_of(MAIN):
        raise Fail(f"rode no checkout que está com a {MAIN}: {worktree_of(MAIN)}")
    commits = git("log", "--format=%h %s", f"{MAIN}..{branch}").splitlines()
    if not commits:
        raise Fail(f"{branch} não tem commits além de {MAIN}")
    bad = [c for c in commits if not c.split(" ", 1)[1].startswith(tuple(f"{name}: " for name in prefixes(ref)))]
    if bad:
        raise Fail(f"commits sem o prefixo '{ref}: ':\n  " + "\n  ".join(bad))
    path = worktree_of(branch)
    if path and git("status", "--porcelain", cwd=path):
        raise Fail(f"a worktree {path} tem mudanças não commitadas; commite ou descarte antes de integrar")

    print(f"{ref} — {plain_title(task['title'])}")
    print(f"  branch {branch}: {len(commits)} commit(s) sobre {MAIN}")
    for c in commits:
        print(f"    {c}")
    print(f"  {CHECK_CMD} · merge --ff-only em {MAIN} · sem versão, sem tag, sem push")
    if path:
        print(f"  a worktree {path} será removida depois da integração")
    if args.dry_run:
        print("DRY: nada foi alterado")
        return

    # Rebase and check where the branch lives, so a failure leaves its worktree in place.
    where = path or ROOT
    start = git("rev-parse", "--abbrev-ref", "HEAD")
    start = git("rev-parse", "HEAD") if start == "HEAD" else start
    old = git("rev-parse", branch)
    try:
        if not path:
            git("checkout", branch)
        git("rebase", MAIN, cwd=where)
        print(f"$ {CHECK_CMD}")
        run(*shlex.split(CHECK_CMD), capture=False, cwd=where)
        if git("status", "--porcelain", "--untracked-files=no", cwd=where):
            raise Fail(f"{CHECK_CMD} alterou arquivos versionados")
        git("checkout", MAIN)
        git("merge", "--ff-only", branch)
    except BaseException as exc:  # Ctrl-C during the checks must be undone too.
        undo_merge(branch, old, where, start)
        if isinstance(exc, Fail):
            raise Fail(f"{ref} não foi integrada e tudo voltou ao estado anterior\n{exc}")
        raise
    print(f"{ref} integrada: {MAIN} em {git('rev-parse', '--short', 'HEAD')}; sai na próxima versão")
    try:
        release_worktree(branch)
        git("branch", "-d", branch)
    except Fail as exc:
        print(f"AVISO: a integração está feita, mas a limpeza da branch {branch} falhou: {exc}")


def last_tag():
    return git("describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", MAIN, check=False)


def unreleased():
    # Tasks named by the commits since the last tag, in order, and the commits that name none.
    tag = last_tag()
    refs, loose = [], []
    for subject in git("log", "--reverse", "--format=%s", f"{tag}..{MAIN}" if tag else MAIN).splitlines():
        match = re.match(rf"(#\d+|{PREFIX.upper()}-\d+): ", subject)
        if not match:
            loose.append(subject)
        elif (ref := resolve(match[1])) not in refs:
            refs.append(ref)
    return refs, loose


def cmd_release(args):
    """Turn everything integrated since the last tag into one version; nothing is pushed (#84)."""
    require_clean()
    if git("rev-parse", "--abbrev-ref", "HEAD") != MAIN:
        raise Fail(f"rode no checkout que está com a {MAIN}")
    refs, loose = unreleased()
    if not refs:
        raise Fail(f"nenhuma tarefa integrada desde {last_tag() or 'o início'}")
    tasks = {ref: read_task(ref) for ref in refs}
    for ref, task in tasks.items():
        require_accepted(ref, task)
    current, version = next_version(args.minor)
    tag = f"v{version}"
    if git("tag", "--list", tag):
        raise Fail(f"a tag {tag} já existe")
    changelog = roll_changelog(CHANGELOG.read_text(), version, date.today().isoformat(), ", ".join(refs))

    titles = [f"{ref}: {plain_title(task['title'])}" for ref, task in tasks.items()]
    print(f"Versão {current} → {version} · tag {tag} · {len(refs)} tarefa(s)")
    for title in titles:
        print(f"  {title}")
    if loose:
        print(f"  e {len(loose)} commit(s) sem tarefa")
    print(f"\nCHANGELOG [{version}]\n{changelog_section(changelog, version)}\n")
    if args.dry_run:
        print("DRY: nada foi alterado")
        return

    start = git("rev-parse", "HEAD")
    try:
        print(f"$ {CHECK_CMD}")
        run(*shlex.split(CHECK_CMD), capture=False)
        require_clean()
        run(sys.executable, "scripts/version.py", "--bump", "minor" if args.minor else "patch")
        CHANGELOG.write_text(changelog)
        git("add", "-u")
        # Commit messages are English (ISSUE-276).
        git("commit", "-m", f"Release version {version}\n\n" + "\n".join(titles))
        run(sys.executable, "scripts/version.py", "--check-parent")
        # Without --cleanup=whitespace git drops a tag message line that starts with "#".
        git("tag", "-a", tag, "--cleanup=whitespace", "-m", f"TuneTrail {version}\n\n" + "\n".join(titles))
    except BaseException as exc:  # Ctrl-C during the checks must be undone too.
        git("reset", "--hard", start)
        if isinstance(exc, Fail):
            raise Fail(f"a versão {version} não foi criada e tudo voltou ao estado anterior\n{exc}")
        raise
    print(f"Versão {version} criada localmente: {MAIN} em {git('rev-parse', '--short', 'HEAD')}, tag {tag}")
    for ref, task in tasks.items():
        try:
            if task.get("github"):
                mirror().comment(ref, f"Included in version {version}.")
            else:
                backlog("task", "edit", ref, "--comment", f"Publicação: versão {version} (tag `{tag}`).",
                        "--comment-author", author())
        except (Fail, issue_github.GitHubError) as exc:
            # The version exists by now: a missing comment is reported, never a reason to undo it.
            print(f"AVISO: {ref} ficou sem o comentário da versão: {exc}")
    print("Para enviar (com autorização do usuário): make release.push")


def previous_sent_tag(tag):
    # The closest earlier release that is on the remote; versions that stayed local are skipped.
    listed = git("ls-remote", "--tags", REMOTE, check=False)
    sent = set(re.findall(r"refs/tags/(\S+?)(?:\^\{\})?$", listed, re.M))
    while tag and sent:
        tag = git("describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", f"{tag}^", check=False)
        if tag in sent:
            return tag
    return ""


def release_notes(tag, repo):
    """The GitHub release page: CHANGELOG section, every issue, how to update and the full diff."""
    version = tag[1:]
    parts = [changelog_section(git("show", f"{tag}:CHANGELOG.md"), version)]
    # The tag message holds one "#81: Title" line per task, internal ones included.
    titles = re.findall(r"^((?:#|[A-Z]+-)\d+): (.+)$", git("tag", "-l", "--format=%(contents:body)", tag), re.M)
    if titles:
        parts.append("## All issues in this version\n\n" + "\n".join(f"- {title} ({ref})" for ref, title in titles))
    parts.append(f"## Docker image\n\n```sh\ndocker pull ghcr.io/{repo.lower()}:{version}\n```")
    if before := previous_sent_tag(tag):
        parts.append(f"**Full Changelog**: https://github.com/{repo}/compare/{before}...{tag}")
    return "\n\n".join(p for p in parts if p) + "\n"


def cmd_push(args):
    """Send the last release: main up to its tag, the tag and the GitHub release page (#84)."""
    tag = last_tag()
    if not tag:
        raise Fail("nenhuma versão criada")
    github = mirror()
    notes = release_notes(tag, github.read()["repo"]) if github.enabled() else ""
    print(f"Envio de {tag} para {REMOTE}: {MAIN} até a versão, a tag e a página de versão no GitHub")
    # A pushed v* tag triggers the Docker workflow, which publishes a public image.
    print(f"  ATENÇÃO: a tag {tag} dispara .github/workflows/docker.yml e publica a imagem no GHCR (inclusive como latest)")
    if notes:
        print(f"\nPágina da versão no GitHub:\n\n{notes}")
    if args.dry_run:
        print("DRY: nada foi enviado")
        return
    # Work integrated after the release stays local; only the newest tag is sent.
    refs = [f"{tag}^{{commit}}:refs/heads/{MAIN}", f"refs/tags/{tag}"]
    remote_main = git("rev-parse", "--verify", "-q", f"refs/remotes/{REMOTE}/{MAIN}", check=False)
    if remote_main and git("merge-base", tag, remote_main, check=False) == git("rev-parse", f"{tag}^{{commit}}"):
        refs = refs[1:]  # The remote branch already holds this release: moving it back would be refused.
    git("push", "--atomic", "--no-follow-tags", REMOTE, *refs, capture=False)
    if notes:
        github.release(tag, notes)
    print(f"{tag} enviada para {REMOTE}")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("new", help="criar tarefa NNN — Título")
    p.add_argument("title")
    p.add_argument("--type", default="bug", choices=["bug", "feature", "enhancement", "task", "chore", "docs", "spike"])
    p.add_argument("--labels", default="")
    p.add_argument("--description", default="")
    p.add_argument("--milestone", default="")
    p.add_argument("--local", action="store_true", help="não abrir issue no GitHub (tarefa sensível)")
    p.set_defaults(func=cmd_new)
    p = sub.add_parser("start", help="criar/abrir a branch e marcar Em andamento")
    p.add_argument("iss")
    p.set_defaults(func=cmd_start)
    p = sub.add_parser("worktree", help="criar a worktree Orca da tarefa e marcar Em andamento")
    p.add_argument("iss")
    p.add_argument("--agent", default="", help="agente Orca a iniciar na worktree (ex.: codex, claude)")
    p.set_defaults(func=cmd_worktree)
    p = sub.add_parser("review", help="rodar checks e marcar Aguardando aceite")
    p.add_argument("iss")
    p.add_argument("-m", "--message", required=True, help="comentário de verificação")
    p.set_defaults(func=cmd_review)
    p = sub.add_parser("accept", help="registrar o aceite do usuário (Done)")
    p.add_argument("iss")
    p.add_argument("-m", "--message", required=True, help="o que o usuário aprovou")
    p.set_defaults(func=cmd_accept)
    p = sub.add_parser("merge", help="integrar tarefa Done na main, sem versão")
    p.add_argument("iss")
    p.add_argument("--dry-run", action="store_true")
    p.set_defaults(func=cmd_merge)
    p = sub.add_parser("release", help="criar uma versão com o que foi integrado desde a última tag")
    p.add_argument("--minor", action="store_true", help="0.M.N → 0.M+1.0 (conjunto de novidades)")
    p.add_argument("--dry-run", action="store_true")
    p.set_defaults(func=cmd_release)
    p = sub.add_parser("push", help="enviar a última versão (requer autorização do usuário)")
    p.add_argument("--dry-run", action="store_true")
    p.set_defaults(func=cmd_push)
    args = parser.parse_args()
    try:
        args.func(args)
    except Fail as exc:
        sys.exit(f"issue: {exc}")
    except (issue_github.GitHubError, issue_github.Unpublishable) as exc:
        sys.exit(f"issue: GitHub: {exc}")


if __name__ == "__main__":
    main()
