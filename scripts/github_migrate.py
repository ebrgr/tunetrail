#!/usr/bin/env python3
"""Move open tasks to GitHub Issues from reviewed English files (ISSUE-277).

Dry run by default: nothing is read from or written to GitHub. With --apply it opens one
issue per file (or adopts one already titled ISSUE-NNN), records ISSUE-NNN -> number in
backlog/github.json, carries over the checked criteria, and DELETES the local task: from
then on the issue is the only record. Tasks in execution are skipped. It can be repeated.

File format (one per task):

    ---
    id: ISSUE-089
    title: Jellyfin and Plex webhooks
    labels: feature, ingest, api, priority:low
    milestone: Phase 3 · Integrations
    depends_on: ISSUE-081
    publish: yes            (no = never goes to GitHub)
    ---
    Description in Markdown.

    ## Acceptance criteria
    - [ ] First criterion
"""
import argparse
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import issue  # noqa: E402
import issue_github  # noqa: E402

IN_PROGRESS = ("Em andamento", "Aguardando aceite")
DEFAULT_DIR = issue.ROOT / "backlog/evidencias/issue-277/issues"


def parse(path):
    match = re.match(r"---\n(.*?)\n---\n(.*)", path.read_text(), re.S)
    if not match:
        raise issue.Fail(f"{path.name}: falta o cabeçalho entre ---")
    meta = dict(line.split(":", 1) for line in match[1].splitlines() if ":" in line)
    meta = {key.strip(): value.strip() for key, value in meta.items()}
    split = lambda value: [v.strip() for v in value.split(",") if v.strip()]
    ref, title = meta.get("id", ""), meta.get("title", "")
    if not re.fullmatch(rf"{issue.PREFIX.upper()}-\d+", ref) or not title:
        raise issue.Fail(f"{path.name}: id ou title inválido")
    if meta.get("publish", "yes") not in ("yes", "no"):
        raise issue.Fail(f"{path.name}: publish deve ser yes ou no")
    description, _, rest = match[2].partition(issue_github.CRITERIA_HEADING)
    criteria = [(done != " ", text.strip()) for done, text in re.findall(r"^- \[([ x])\] (.*)$", rest, re.M)]
    return {"ref": ref, "title": title, "labels": split(meta.get("labels", "")),
            "milestone": meta.get("milestone", ""), "depends": split(meta.get("depends_on", "")),
            "publish": meta.get("publish", "yes") == "yes", "description": description.strip(),
            "criteria": criteria}


def load_all(directory):
    items = [parse(p) for p in sorted(directory.glob("*.md"))]
    if not items:
        raise issue.Fail(f"nenhum arquivo .md em {directory}")
    refs = [i["ref"] for i in items]
    if len(set(refs)) != len(refs):
        raise issue.Fail("há mais de um arquivo para a mesma tarefa")
    # Validate every public text before the first write.
    bad = []
    for item in items:
        if item["publish"]:
            try:
                issue_github.check_publishable(item["title"], item["description"],
                                               *(text for _, text in item["criteria"]))
            except issue_github.Unpublishable as exc:
                bad.append(f"{item['ref']}: {exc}")
    if bad:
        raise issue.Fail("texto não publicável:\n  " + "\n  ".join(bad))
    return items


def depends_line(item):
    # A dependency already Done is never migrated: say so instead of leaving a dead reference.
    out = []
    for ref in item["depends"]:
        task = issue.record(ref)
        out.append(f"{ref} (completed before GitHub tracking)" if task and task["status"] == "Done" else ref)
    return out


def slug_of(remote):
    url = issue.git("remote", "get-url", remote, check=False)
    match = re.search(r"github\.com[:/]([^/]+/[^/]+?)(?:\.git)?/?$", url)
    return match[1] if match else None


def target_repo(value):
    # A fork has its parent as another remote: never fall back to whatever gh would guess.
    repo = value or slug_of("origin")
    if not repo:
        raise issue.Fail("não sei o repositório; use --repo dono/nome")
    # An "upstream" pointing at our own repository is not the original project.
    original = {(slug_of(r) or "").lower() for r in ("upstream", "koito")} - {(slug_of("origin") or "").lower()}
    if repo.lower() in original or repo.lower().startswith("gabehf/"):
        raise issue.Fail(f"{repo} é o projeto original; recusado")
    return repo


def plan(items, data):
    # One line per file, computed only from local data.
    for item in items:
        entry = data["issues"].get(item["ref"], {})
        task = issue.record(item["ref"])
        if not item["publish"]:
            action = "só local"
        elif entry.get("number"):
            action = f"já é #{entry['number']}" + ("; apagar a cópia local" if task else "")
        elif not task:
            # Archived or cancelled since the file was written: never open an issue for it.
            action = "sem tarefa local: pular"
        elif task["status"] == "Done":
            action = "Done: pular"
        elif task["status"] in IN_PROGRESS:
            action = "em execução: pular"
        else:
            action = "criar"
        yield item, action


def apply(items, repo, github):
    info = json.loads(issue_github.gh("repo", "view", repo, "--json", "hasIssuesEnabled,visibility"))
    if not info["hasIssuesEnabled"]:
        raise issue.Fail(f"{repo} está com Issues desativadas; ative em Settings → General → Features")
    with github.lock():
        data = github.read()
        if data["repo"] not in (None, repo):
            raise issue.Fail(f"o mapa pertence a {data['repo']}, não a {repo}")
        data["repo"] = repo
        github.write(data)
        for item, action in plan(items, data):
            ref = item["ref"]
            if action == "criar":
                number = github.find(repo, ref)
                verb = "já existia como" if number else "criada"
                if not number:
                    body = issue_github.compose(item["description"], item["criteria"], depends_line(item))
                    number = github.create(repo, f"{ref}: {item['title']}", body, item["labels"], item["milestone"])
                data["issues"][ref] = {"number": number}
                print(f"{ref}: {verb} #{number}")
            elif action.startswith("já é"):
                data["issues"][ref] = {"number": data["issues"][ref]["number"]}
            github.write(data)
        link_dependencies(items, data, repo)
        for item in items:
            if item["publish"] and data["issues"].get(item["ref"], {}).get("number"):
                retire_local(item["ref"], github, repo)


def retire_local(ref, github, repo):
    # The issue takes over: carry the checked criteria across, then delete the local task.
    task = issue.record(ref)
    if not task:
        return
    number = github.number(ref)
    if task["status"] == "Done" or task["status"] in IN_PROGRESS:
        print(f"{ref}: cópia local mantida (está {task['status']})")
        return
    body = json.loads(issue_github.gh("issue", "view", number, "-R", repo, "--json", "body"))["body"].replace("\r\n", "\n")
    ticked = issue_github.tick_criteria(body, task["criteria"])
    if ticked != body:
        issue_github.gh("issue", "edit", number, "-R", repo, "--body-file", "-", body=ticked)
    issue.task_file(issue.task_number(ref)).unlink()
    print(f"{ref}: cópia local apagada")


def link_dependencies(items, data, repo):
    # Second pass: every number is known now; already linked references are left alone.
    for item in items:
        number = data["issues"].get(item["ref"], {}).get("number")
        if not number or not item["depends"]:
            continue
        body = json.loads(issue_github.gh("issue", "view", number, "-R", repo, "--json", "body"))["body"]
        body = body.replace("\r\n", "\n")
        line = re.search(r"^Depends on: .*$", body, re.M)
        if not line:
            continue
        text = line[0]
        for ref in item["depends"]:
            other = data["issues"].get(ref, {}).get("number")
            if other:
                text = re.sub(rf"{ref}(?!\d)(?! \(#)", f"{ref} (#{other})", text)
        linked = body[:line.start()] + text + body[line.end():]
        if linked != body:
            issue_github.gh("issue", "edit", number, "-R", repo, "--body-file", "-", body=linked)


def open_local():
    refs = set()
    for path in issue.TASKS.glob(f"{issue.PREFIX}-*.md"):
        # Subtasks (ISSUE-001.1) are outside the make issue.* cycle.
        match = re.match(rf"{issue.PREFIX}-(\d+) ", path.name)
        if match and issue.parse_task(path.read_text(), path)["status"] != "Done":
            refs.add(issue.task_id(f"{int(match[1]):03d}"))
    return refs


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--dir", type=Path, default=DEFAULT_DIR)
    parser.add_argument("--repo", help="dono/nome; padrão: o remoto origin")
    parser.add_argument("--apply", action="store_true", help="escrever no GitHub (exige autorização do usuário)")
    args = parser.parse_args()
    try:
        items = load_all(args.dir)
        repo = target_repo(args.repo)
        github = issue.mirror()
        missing = sorted(open_local() - {i["ref"] for i in items})
        if args.apply:
            apply(items, repo, github)
        else:
            print(f"DRY: nada foi alterado. Destino: {repo}")
            for item, action in plan(items, github.read()):
                print(f"  {item['ref']} [{action}] {item['title']}")
                if action == "criar":
                    print(f"      labels: {', '.join(item['labels'])} · milestone: {item['milestone'] or '-'}"
                          f" · depende de: {', '.join(item['depends']) or '-'} · critérios: {len(item['criteria'])}")
        if missing:
            print("Abertas sem arquivo (não entram): " + ", ".join(missing))
    except (issue.Fail, issue_github.GitHubError, issue_github.Unpublishable) as exc:
        sys.exit(f"migrate: {exc}")


if __name__ == "__main__":
    main()
