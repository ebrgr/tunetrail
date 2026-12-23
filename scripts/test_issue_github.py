"""Exercise tasks that live on GitHub, and their migration, against a fake gh (ISSUE-277)."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
import version  # noqa: E402

# In-memory GitHub kept in a JSON file; FAKE_GH_OFFLINE makes every call fail.
FAKE_GH = r'''#!/usr/bin/env python3
import json, os, sys
a = sys.argv[1:]
store = os.environ["FAKE_GH_STATE"]
if os.environ.get("FAKE_GH_OFFLINE"):
    sys.exit("error connecting to api.github.com")
s = json.load(open(store))
opt = lambda name: a[a.index(name) + 1]
opts = lambda name: [a[i + 1] for i, v in enumerate(a) if v == name]
s["calls"].append(a)
def issue():
    return s["issues"][int(a[2]) - 1]
out = ""
if a[:2] == ["repo", "view"]:
    out = json.dumps({"hasIssuesEnabled": s["enabled"], "visibility": "PUBLIC"})
else:
    assert "-R" in a or a[0] == "api", "every call must name the repository: %r" % a
    if a[:2] == ["issue", "list"]:
        out = json.dumps([i for i in s["issues"] if i["mine"]])
    elif a[:2] == ["issue", "create"]:
        n = len(s["issues"]) + 1
        s["issues"].append({"number": n, "title": opt("--title"), "body": sys.stdin.read(), "state": "OPEN", "stateReason": "",
                            "labels": [{"name": v} for v in opts("--label")], "comments": [], "mine": True,
                            "milestone": opt("--milestone") if "--milestone" in a else ""})
        out = "https://github.com/me/repo/issues/%d" % n
    elif a[:2] == ["issue", "view"]:
        out = json.dumps(issue())
    elif a[:2] == ["issue", "edit"]:
        i = issue()
        if "--title" in a:
            i["title"] = opt("--title")
        if "--body-file" in a:
            i["body"] = sys.stdin.read()
        i["labels"] = [l for l in i["labels"] if l["name"] not in opts("--remove-label")]
        i["labels"] += [{"name": v} for v in opts("--add-label")]
    elif a[:2] == ["issue", "close"]:
        issue().update(state="CLOSED", stateReason=opt("--reason").upper().replace(" ", "_"))
    elif a[:2] == ["issue", "reopen"]:
        issue()["state"] = "OPEN"
    elif a[:2] == ["issue", "comment"]:
        issue()["comments"].append({"body": sys.stdin.read()})
    elif a[:2] == ["release", "create"]:
        if any(r["tag"] == a[2] for r in s.setdefault("releases", [])):
            sys.exit("a release with the same tag name already exists: " + a[2])
        s["releases"].append({"tag": a[2], "notes": sys.stdin.read()})
    elif a[:2] == ["label", "list"]:
        out = json.dumps([{"name": v} for v in s["labels"]])
    elif a[:2] == ["label", "create"]:
        s["labels"].append(a[2])
    elif a[0] == "api" and "-f" in a:
        s["milestones"].append(opt("-f").split("=", 1)[1])
    elif a[0] == "api":
        out = json.dumps([{"title": v} for v in s["milestones"]])
    else:
        sys.exit("unknown command %r" % a)
json.dump(s, open(store, "w"))
print(out)
'''

# Creates and edits task files the way Backlog.md lays them out.
FAKE_BACKLOG = r'''#!/usr/bin/env python3
import sys, glob, re
args = sys.argv[1:]
opt = lambda name: args[args.index(name) + 1]
if args[1] == "create":
    num = re.match(r"(\d+)", args[2])[1]
    open("backlog/tasks/issue-%s - x.md" % num, "w").write(
        "---\nid: ISSUE-%s\ntitle: %s\nstatus: Aberta\ntype: %s\nlabels: []\n---\n\n"
        "<!-- SECTION:DESCRIPTION:BEGIN -->\n%s\n<!-- SECTION:DESCRIPTION:END -->\n\n"
        "<!-- COMMENTS:BEGIN -->\n<!-- COMMENTS:END -->\n"
        % (num, args[2], opt("--type"), opt("-d") if "-d" in args else ""))
    print("Task ISSUE-%s created" % num)
    sys.exit()
if args[1] == "archive":
    import os
    num = re.sub(r"\D", "", args[2]).zfill(3)
    path = glob.glob("backlog/tasks/*-%s - *.md" % num)[0]
    os.makedirs("backlog/archive/tasks", exist_ok=True)
    os.rename(path, "backlog/archive/tasks/" + os.path.basename(path))
    sys.exit()
num = re.sub(r"\D", "", args[2]).zfill(3)
path = glob.glob("backlog/tasks/*-%s - *.md" % num)[0]
text = open(path).read()
if "-s" in args:
    text = re.sub(r"^status: .*$", "status: " + opt("-s"), text, count=1, flags=re.M)
if "--comment" in args:
    text = text.replace("<!-- COMMENTS:END -->", opt("--comment") + "\n<!-- COMMENTS:END -->")
open(path, "w").write(text)
'''


class GitHubTaskTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name) / "repo"
        (self.root / "scripts").mkdir(parents=True)
        (self.root / "backlog/tasks").mkdir(parents=True)
        (self.root / "en").mkdir()
        for name in ("issue.py", "issue_github.py", "github_migrate.py"):
            (self.root / "scripts" / name).write_text((HERE / name).read_text())
        for name, source in (("gh", FAKE_GH), ("backlog", FAKE_BACKLOG)):
            (Path(temp.name) / name).write_text(source)
        self.state = Path(temp.name) / "gh.json"
        self.state.write_text(json.dumps({"enabled": True, "issues": [], "labels": ["bug"], "milestones": [], "calls": []}))
        self.env = {**os.environ, "GH_BIN": f"{sys.executable} {temp.name}/gh",
                    "BACKLOG_BIN": f"{sys.executable} {temp.name}/backlog", "CHECK_CMD": "true",
                    "FAKE_GH_STATE": str(self.state), "ISSUE_AUTHOR": "test"}
        self.env.pop("ISSUE_GITHUB", None)
        self.env.pop("FAKE_GH_OFFLINE", None)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Issue Test")
        self.git("config", "user.email", "issue-test@example.invalid")
        self.git("remote", "add", "origin", "https://github.com/me/repo.git")
        self.git("remote", "add", "upstream", "https://github.com/them/repo.git")
        (self.root / ".gitignore").write_text("/backlog/\n__pycache__/\n")
        self.git("add", ".gitignore")
        self.git("commit", "-qm", "base")

    # --- helpers -----------------------------------------------------------------

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, check=True, capture_output=True, text=True).stdout.strip()

    def task(self, num, status="Aberta", criteria="- [ ] #1 Funciona", depends="[]"):
        (self.root / f"backlog/tasks/issue-{num} - x.md").write_text(
            f"---\nid: ISSUE-{num}\ntitle: {num} — Título local\nstatus: {status}\ntype: bug\n"
            f"labels:\n  - ingestao\nmilestone: m-12\ndependencies: {depends}\npriority: low\n---\n\n"
            f"<!-- SECTION:DESCRIPTION:BEGIN -->\nDescrição.\n<!-- SECTION:DESCRIPTION:END -->\n\n"
            f"<!-- AC:BEGIN -->\n{criteria}\n<!-- AC:END -->\n\n"
            f"<!-- COMMENTS:BEGIN -->\n<!-- COMMENTS:END -->\n")

    def english(self, num, publish="yes", depends="", text="Description."):
        (self.root / f"en/ISSUE-{num}.md").write_text(
            f"---\nid: ISSUE-{num}\ntitle: English title\nlabels: bug, ingest\nmilestone: Phase 3 · Integrations\n"
            f"depends_on: {depends}\npublish: {publish}\n---\n{text}\n\n## Acceptance criteria\n- [ ] It works\n")

    def script(self, name, *args, **env):
        return subprocess.run([sys.executable, f"scripts/{name}", *args], cwd=self.root,
                              env={**self.env, **env}, capture_output=True, text=True)

    def migrate(self, *args, **env):
        return self.script("github_migrate.py", "--dir", "en", *args, **env)

    def cycle(self, *args, **env):
        result = self.script("issue.py", *args, **env)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        return result

    def moved(self, num="001", status="Aberta"):
        # A task that went through the migration: archived locally, alive on GitHub.
        self.task(num, status=status)
        self.english(num)
        result = self.migrate("--apply")
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def github(self):
        return json.loads(self.state.read_text())

    def issues(self):
        return self.github()["issues"]

    def labels(self, number=1):
        return {l["name"] for l in self.issues()[number - 1]["labels"]}

    def activate(self):
        (self.root / "backlog/github.json").write_text(json.dumps({"repo": "me/repo", "issues": {}}))

    def versioned(self):
        # The files a release reads and rewrites, as scripts/version.py declares them.
        (self.root / "internal/version").mkdir(parents=True)
        (self.root / "internal/version/VERSION").write_text("0.0.7\n")
        (self.root / "scripts/version.py").write_text((HERE / "version.py").read_text())
        for name, places in version.PLACES.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("".join(place.replace("@", "0.0.7").rstrip("\n") + "\n" for place in places))
        (self.root / "CHANGELOG.md").write_text("# Changelog\n\n## [Unreleased]\n\n- Visible fix (#1).\n")

    def local_files(self):
        return sorted(p.name for p in (self.root / "backlog/tasks").glob("*.md"))

    # --- migration ---------------------------------------------------------------

    def test_dry_run_is_the_default_and_touches_nothing(self):
        self.task("001")
        self.english("001")
        result = self.migrate()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ISSUE-001 [criar]", result.stdout)
        self.assertEqual(self.github()["calls"], [])
        self.assertFalse((self.root / "backlog/github.json").exists())
        self.assertEqual(len(self.local_files()), 1)

    def test_apply_moves_idle_tasks_deletes_them_and_can_be_repeated(self):
        self.task("001", criteria="- [x] #1 Funciona")
        self.task("002", status="Planejada")
        self.task("003")
        self.task("004", status="Em andamento")
        self.english("001", depends="ISSUE-002")
        self.english("002")
        self.english("003", publish="no")
        self.english("004")
        for _ in range(2):
            result = self.migrate("--apply")
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertEqual([i["title"] for i in self.issues()],
                         ["ISSUE-001: English title", "ISSUE-002: English title"])
        self.assertIn("Depends on: ISSUE-002 (#2)\n", self.issues()[0]["body"])
        self.assertIn("- [x] It works", self.issues()[0]["body"])
        self.assertEqual(self.labels(2), {"bug", "ingest", "open"})
        self.assertEqual(self.issues()[0]["milestone"], "Phase 3 · Integrations")
        # Held back and in-progress tasks stay; moved ones are gone, not archived.
        self.assertEqual(self.local_files(), ["issue-003 - x.md", "issue-004 - x.md"])
        self.assertFalse((self.root / "backlog/archive").exists())

    def test_apply_skips_a_task_that_is_no_longer_local(self):
        # A cancelled (archived) task keeps its translation file but must not reach GitHub.
        self.english("001")
        result = self.migrate("--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.issues(), [])

    def test_apply_adopts_own_issue_but_not_a_strangers(self):
        self.task("001")
        self.english("001")
        state = self.github()
        for number, mine in ((1, False), (2, True)):
            state["issues"].append({"number": number, "title": "ISSUE-001: x", "body": "- [ ] It works\n", "state": "OPEN",
                                    "labels": [], "comments": [], "mine": mine})
        self.state.write_text(json.dumps(state))
        self.assertEqual(self.migrate("--apply").returncode, 0)
        self.assertEqual(json.loads((self.root / "backlog/github.json").read_text())["issues"]["ISSUE-001"], {"number": 2})
        self.assertEqual(len(self.issues()), 2)

    def test_apply_refuses_disabled_issues_and_the_parent_project(self):
        self.task("001")
        self.english("001")
        self.assertIn("recusado", self.migrate("--apply", "--repo", "them/repo").stderr)
        state = self.github()
        state["enabled"] = False
        self.state.write_text(json.dumps(state))
        self.assertIn("Issues desativadas", self.migrate("--apply").stderr)
        self.assertEqual(self.issues(), [])
        self.assertEqual(len(self.local_files()), 1)

    def test_apply_refuses_private_text(self):
        self.task("001")
        for text in ("See backlog/evidencias/x.", "In /Users/someone/x.", "Ask a@example.com.", "Ping @someone."):
            self.english("001", text=text)
            self.assertIn("não publicável", self.migrate("--apply").stderr, text)
        self.assertEqual(self.github()["calls"], [])

    # --- new tasks ---------------------------------------------------------------

    def test_without_the_map_everything_stays_local(self):
        self.cycle("new", "Local bug")
        self.assertEqual(len(self.local_files()), 1)
        self.assertEqual(self.github()["calls"], [])

    def test_new_task_lives_only_on_github_under_its_issue_number(self):
        # The issue number is the task id: no ISSUE-NNN in the title, nothing added to the map.
        self.task("005")
        self.activate()
        created = self.cycle("new", "English bug", "--description", "Broken.", "--labels", "ingestao", "--milestone", "m-12")
        self.assertIn("#1 criada no GitHub", created.stdout)
        self.assertIn("ISSUE=1", created.stdout)
        self.assertEqual(self.local_files(), ["issue-005 - x.md"])
        issue = self.issues()[0]
        self.assertEqual(issue["title"], "English bug")
        self.assertEqual(issue["body"], "Broken.\n")
        self.assertEqual(issue["milestone"], "Phase 3 · Integrations")
        self.assertIn("ingest", self.labels())
        self.cycle("new", "Another")
        self.assertEqual(self.issues()[1]["title"], "Another")
        self.assertEqual(json.loads((self.root / "backlog/github.json").read_text())["issues"], {})

    def test_a_new_task_runs_the_cycle_by_issue_number(self):
        self.activate()
        self.versioned()
        self.cycle("new", "English bug")
        self.cycle("start", "#1")
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "fix/1-english-bug")
        self.assertEqual(self.git("config", "core.commentChar"), ";")
        (self.root / "fix.txt").write_text("fixed\n")
        self.git("add", "fix.txt")
        self.git("commit", "-qm", "Fix without the prefix")
        self.cycle("accept", "1", "-m", "approved")
        self.assertIn("commits sem o prefixo '#1: '", self.script("issue.py", "merge", "1", "--dry-run").stderr)
        self.git("commit", "-q", "--amend", "-m", "#1: Fix the bug")
        plan = self.script("issue.py", "merge", "1", "--dry-run")
        self.assertIn("#1 — English bug", plan.stdout, plan.stderr)
        self.assertIn("#1: Fix the bug", plan.stdout)

    def test_an_older_task_keeps_its_branch_and_commit_prefix(self):
        # ISSUE-001 became issue 1: either name finds it, and the branch made before still counts.
        self.moved()
        self.versioned()
        self.git("checkout", "-q", "-b", "fix/issue-001-english-title")
        (self.root / "fix.txt").write_text("fixed\n")
        self.git("add", "fix.txt")
        self.git("commit", "-qm", "ISSUE-001: Fix the bug")
        self.git("checkout", "-q", "main")
        self.cycle("start", "ISSUE-001")
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "fix/issue-001-english-title")
        self.cycle("accept", "1", "-m", "approved")
        self.assertIn("ISSUE-001: Fix the bug", self.script("issue.py", "merge", "1", "--dry-run").stdout)

    def test_local_flag_keeps_a_task_private_and_works_offline(self):
        self.activate()
        self.cycle("new", "Security bug", "--local", FAKE_GH_OFFLINE="1")
        self.assertEqual(len(self.local_files()), 1)
        self.assertEqual(self.github()["calls"], [])

    def test_new_offline_or_with_private_text_fails_without_a_local_copy(self):
        self.activate()
        offline = self.script("issue.py", "new", "Offline bug", FAKE_GH_OFFLINE="1")
        self.assertNotEqual(offline.returncode, 0)
        leaky = self.script("issue.py", "new", "Leaky", "--description", "See /Users/someone.")
        self.assertIn("caminho da máquina", leaky.stderr)
        self.assertEqual(self.local_files(), [])
        self.assertEqual(self.issues(), [])

    # --- the cycle on a GitHub task ----------------------------------------------

    def test_accept_closes_the_issue_and_merge_checks_it(self):
        self.moved()
        refused = self.script("issue.py", "merge", "1", "--dry-run")
        self.assertIn("só integra ou lança tarefa Done", refused.stderr)
        self.cycle("accept", "1", "-m", "approved")
        issue = self.issues()[0]
        self.assertEqual((issue["state"], issue["stateReason"]), ("CLOSED", "COMPLETED"))
        self.assertEqual(issue["comments"][-1]["body"], "Accepted: approved")
        self.assertEqual(self.labels(), {"bug", "ingest", "closed"})
        # Accepted now: merging gets past the status checks and stops at the missing branch.
        self.assertIn("nenhuma branch", self.script("issue.py", "merge", "1", "--dry-run").stderr)

    def test_issue_hears_of_the_version_on_release_and_push_creates_the_page(self):
        self.activate()
        self.versioned()
        self.git("add", ".")
        self.git("commit", "-qm", "Add version files")
        self.git("tag", "-a", "v0.0.6", "-m", "sent")
        self.git("commit", "-q", "--allow-empty", "-m", "More work")
        self.git("tag", "-a", "v0.0.7", "-m", "never sent")
        bare = self.root.parent / "remote.git"
        subprocess.run(["git", "init", "-q", "--bare", str(bare)], check=True)
        self.git("remote", "set-url", "origin", str(bare))
        self.git("push", "-q", "origin", "v0.0.6")
        self.cycle("new", "English bug")
        self.cycle("start", "1")
        (self.root / "fix.txt").write_text("fixed\n")
        self.git("add", "fix.txt")
        self.git("commit", "-qm", "#1: Fix the bug")
        self.cycle("accept", "1", "-m", "approved")
        self.cycle("merge", "1")
        self.assertEqual(self.issues()[0]["comments"][-1]["body"], "Accepted: approved")
        self.cycle("release")
        self.assertEqual(self.issues()[0]["comments"][-1]["body"], "Included in version 0.0.8.")
        self.assertNotIn("releases", self.github(), "only the push publishes the page")
        notes = ("- Visible fix (#1).\n\n## All issues in this version\n\n- English bug (#1)\n\n## Docker image\n\n"
                 "```sh\ndocker pull ghcr.io/me/repo:0.0.8\n```\n\n"
                 "**Full Changelog**: https://github.com/me/repo/compare/v0.0.6...v0.0.8\n")
        self.assertIn(notes, self.cycle("push", "--dry-run").stdout)
        self.assertNotIn("releases", self.github())
        for _ in range(2):  # sending again finds the page and succeeds
            self.cycle("push")
        self.assertEqual(self.github()["releases"], [{"tag": "v0.0.8", "notes": notes}])

    def test_closed_as_not_planned_is_cancelled_not_accepted(self):
        self.moved()
        state = self.github()
        state["issues"][0].update(state="CLOSED", stateReason="NOT_PLANNED")
        self.state.write_text(json.dumps(state))
        self.assertIn("Cancelada", self.script("issue.py", "merge", "1", "--dry-run").stderr)
        self.assertIn("foi cancelada", self.script("issue.py", "accept", "1", "-m", "x").stderr)
        self.assertIn("reabra-a", self.script("issue.py", "start", "1").stderr)

    def test_start_and_review_only_comment(self):
        self.moved()
        self.cycle("start", "1")
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "fix/1-english-title")
        self.assertEqual(self.issues()[0]["comments"][-1]["body"], "Work started on branch `fix/1-english-title`.")
        self.assertEqual(self.labels(), {"bug", "ingest", "in progress"})
        private = self.script("issue.py", "review", "1", "-m", "Checked, see backlog/evidencias/x")
        self.assertIn("referência a arquivo local", private.stderr)
        self.cycle("review", "1", "-m", "Verified: make check passes.")
        self.assertEqual(self.issues()[0]["comments"][-1]["body"], "Verified: make check passes.")
        self.assertEqual((self.issues()[0]["state"], self.labels()), ("OPEN", {"bug", "ingest", "in progress"}))

    def test_a_task_that_only_exists_on_github_needs_it_reachable(self):
        self.moved()
        result = self.script("issue.py", "start", "1", FAKE_GH_OFFLINE="1")
        self.assertIn("só existe no GitHub", result.stderr)
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "main")


if __name__ == "__main__":
    unittest.main()
