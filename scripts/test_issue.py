"""Exercise the issue workflow in disposable repositories, without touching project files."""
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
from test_issue_github import FAKE_GH  # noqa: E402

spec = importlib.util.spec_from_file_location("issue", HERE / "issue.py")
issue = importlib.util.module_from_spec(spec)
spec.loader.exec_module(issue)
spec = importlib.util.spec_from_file_location("version", HERE / "version.py")
version = importlib.util.module_from_spec(spec)
spec.loader.exec_module(version)


class ChangelogTests(unittest.TestCase):
    def test_rolls_unreleased_into_version(self):
        # Roll a new SemVer section while preserving the historical two-field section.
        text = "# Changelog\n\n## [Unreleased]\n\n### Added\n\n- New thing.\n\n## [0.7] - 2026-01-01\n\n- Old.\n"
        out = issue.roll_changelog(text, "0.0.8", "2026-11-13", "ISSUE-060")
        self.assertEqual(out, "# Changelog\n\n## [Unreleased]\n\n## [0.0.8] - 2026-11-13\n\n### Added\n\n- New thing.\n\n## [0.7] - 2026-01-01\n\n- Old.\n")

    def test_release_joins_equal_groups_and_keeps_the_introduction(self):
        text = ("# Changelog\n\n## [Unreleased]\n\nFaster pages.\n\n### Fixed\n\n- One (#1).\n\n### Added\n\n- Two (#2).\n\n"
                "### Fixed\n\n- Three (#3).\n  Wrapped.\n\n## [0.0.7] - 2026-01-01\n\n- Old.\n")
        out = issue.roll_changelog(text, "0.0.8", "2026-12-23", "#1")
        self.assertEqual(issue.changelog_section(out, "0.0.8"),
                         "Faster pages.\n\n### Added\n\n- Two (#2).\n\n### Fixed\n\n- One (#1).\n- Three (#3).\n  Wrapped.")
        self.assertTrue(out.endswith("\n\n## [0.0.7] - 2026-01-01\n\n- Old.\n"))

    def test_empty_unreleased_records_internal_release(self):
        # Empty releases use the same SemVer section format.
        out = issue.roll_changelog("# Changelog\n\n## [Unreleased]\n", "0.0.8", "2026-11-13", "ISSUE-060")
        self.assertIn("## [0.0.8] - 2026-11-13\n\n- No user-visible changes (ISSUE-060).", out)

    def test_branch_names(self):
        self.assertEqual([issue.resolve(v) for v in ("60", "#60", " 060 ")], ["#60"] * 3)
        task = {"title": "060 — Corrigir paginação do histórico de escutas antigas", "type": "bug"}
        self.assertEqual(issue.branch_name("#60", task), "fix/60-corrigir-paginacao-do-historico-de")


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        for name in ("issue.py", "issue_github.py", "version.py"):
            (self.root / "scripts").mkdir(exist_ok=True)
            (self.root / "scripts" / name).write_text((HERE / name).read_text())
        (self.root / "scripts/issue_map.json").write_text(json.dumps({"repo": "me/repo", "issues": {}}))
        # The fake gh and its state live outside the repository, like the real GitHub.
        outside = tempfile.TemporaryDirectory()
        self.addCleanup(outside.cleanup)
        (Path(outside.name) / "gh").write_text(FAKE_GH)
        self.gh_state = Path(outside.name) / "gh.json"
        self.gh_state.write_text(json.dumps({"enabled": True, "issues": [], "labels": ["bug"], "milestones": [], "calls": []}))
        self.env = {**os.environ, "GH_BIN": f"{sys.executable} {outside.name}/gh", "FAKE_GH_STATE": str(self.gh_state),
                    "CHECK_CMD": "true"}
        self.env.pop("FAKE_GH_OFFLINE", None)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Issue Test")
        self.git("config", "user.email", "issue-test@example.invalid")
        (self.root / "internal/version").mkdir(parents=True)
        (self.root / "internal/version/VERSION").write_text("0.0.7\n")
        # Each synchronized file holds the places that scripts/version.py declares (ISSUE-250).
        for name, places in version.PLACES.items():
            p = self.root / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text("".join(place.replace("@", "0.0.7").rstrip("\n") + "\n" for place in places))
        (self.root / "CHANGELOG.md").write_text("# Changelog\n\n## [Unreleased]\n\n- Visible fix (ISSUE-001).\n")
        (self.root / ".gitignore").write_text("__pycache__/\n")
        self.task("COMPLETED")
        self.git("add", ".")
        self.git("commit", "-qm", "base")
        self.git("checkout", "-qb", "fix/1-teste")
        (self.root / "feature.txt").write_text("x\n")
        self.git("add", ".")
        self.git("commit", "-qm", "#1: Corrige teste")

    def task(self, state, title="Teste", number=1):
        # state is "OPEN", or the reason a closed issue carries.
        data = json.loads(self.gh_state.read_text())
        closed = state != "OPEN"
        data["issues"][number - 1:number] = [{
            "number": number, "title": title, "body": "", "state": "CLOSED" if closed else "OPEN",
            "stateReason": state if closed else "", "labels": [{"name": "bug"}], "comments": [], "mine": True}]
        self.gh_state.write_text(json.dumps(data))

    def issues(self):
        return json.loads(self.gh_state.read_text())["issues"]

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, check=True, capture_output=True, text=True).stdout.strip()

    def script(self, *args, **env):
        return subprocess.run([sys.executable, "scripts/issue.py", *args],
                              cwd=self.root, env={**self.env, **env}, capture_output=True, text=True)

    def ok(self, *args, **env):
        result = self.script(*args, **env)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        return result

    def merge(self, *args, **env):
        return self.script("merge", "1", *args, **env)

    def state(self):
        # Everything a refused or failed command must leave untouched.
        return (self.git("for-each-ref"), self.git("rev-parse", "--abbrev-ref", "HEAD"), self.git("status", "--porcelain"))

    def second_task(self):
        # Another accepted task on its own branch, started from the same main.
        self.task("COMPLETED", "Outra", 2)
        self.git("checkout", "-q", "-b", "feat/2-outra", "main")
        (self.root / "second.txt").write_text("y\n")
        self.git("add", ".")
        self.git("commit", "-qm", "#2: Adiciona outra")
        self.git("checkout", "-q", "main")

    def test_merge_keeps_version_and_creates_no_tag(self):
        result = self.merge()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "main")
        self.assertEqual(self.git("log", "-1", "--format=%s"), "#1: Corrige teste")
        self.assertEqual(self.git("tag"), "")
        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.0.7\n")
        self.assertIn("## [Unreleased]\n\n- Visible fix", (self.root / "CHANGELOG.md").read_text())
        self.assertEqual(self.issues()[0]["comments"], [])
        self.assertEqual(self.git("branch", "--list", "fix/1-teste"), "")

    def test_merge_dry_run_changes_nothing(self):
        before = self.state()
        self.ok("merge", "1", "--dry-run")
        self.assertEqual(self.state(), before)

    def test_failed_check_undoes_the_merge(self):
        # The rebase already rewrote the branch when the check fails.
        self.git("checkout", "-q", "main")
        self.git("commit", "-q", "--allow-empty", "-m", "Main moved on")
        before = self.state()
        result = self.merge(CHECK_CMD="false")
        self.assertIn("voltou ao estado anterior", result.stderr)
        self.assertEqual(self.state(), before)

    def test_check_that_edits_tracked_files_undoes_the_merge(self):
        before = self.state()
        result = self.merge(CHECK_CMD=f"{sys.executable} -c \"open('feature.txt','a').write('z')\"")
        self.assertIn("alterou arquivos versionados", result.stderr)
        self.assertEqual(self.state(), before)

    def test_rebase_conflict_is_undone_and_reported(self):
        self.git("checkout", "-q", "main")
        (self.root / "feature.txt").write_text("other\n")
        self.git("add", ".")
        self.git("commit", "-qm", "Conflict")
        before = self.state()
        result = self.merge()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("rebase", result.stderr)
        self.assertEqual(self.state(), before)

    def test_release_groups_every_merged_task(self):
        self.second_task()
        self.ok("merge", "1")
        self.ok("merge", "2")
        self.assertIn("make release.push", self.ok("release").stdout)
        self.assertEqual(self.git("describe", "--tags"), "v0.0.8")
        self.assertEqual(self.git("log", "-1", "--format=%B"),
                         "Release version 0.0.8\n\n#1: Teste\n#2: Outra")
        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.0.8\n")
        self.assertIn("## [Unreleased]\n\n## [0.0.8] - ", (self.root / "CHANGELOG.md").read_text())
        for task in self.issues():
            self.assertEqual(task["comments"], [{"body": "Included in version 0.0.8."}])
        self.assertEqual(self.git("status", "--porcelain"), "")
        # The next release starts after this tag.
        self.assertIn("nenhuma tarefa integrada desde v0.0.8", self.script("release").stderr)

    def test_minor_release_opens_the_next_line(self):
        self.ok("merge", "1")
        self.ok("release", "--minor")
        self.assertEqual(self.git("describe", "--tags"), "v0.1.0")
        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.1.0\n")

    def test_release_dry_run_changes_nothing(self):
        self.ok("merge", "1")
        before = self.state()
        result = self.ok("release", "--dry-run")
        self.assertIn("0.0.7 → 0.0.8", result.stdout)
        self.assertIn("- Visible fix (ISSUE-001).", result.stdout)
        self.assertEqual(self.state(), before)

    def test_failed_release_is_undone(self):
        self.ok("merge", "1")
        before = self.state()
        self.assertIn("voltou ao estado anterior", self.script("release", CHECK_CMD="false").stderr)
        self.assertEqual(self.state(), before)
        # A place out of sync stops version.py after the check.
        (self.root / "DEPLOYMENT.md").write_text("stale\n")
        self.git("commit", "-qam", "Break a version place")
        before = self.state()
        self.assertIn("out of sync", self.script("release").stderr)
        self.assertEqual(self.state(), before)

    def test_release_refuses_reopened_task_dirty_tree_other_branch_and_existing_tag(self):
        self.assertIn("rode no checkout", self.script("release").stderr)
        self.ok("merge", "1")
        self.task("OPEN")
        self.assertIn("só integra ou lança tarefa aceita", self.script("release").stderr)
        self.task("COMPLETED")
        (self.root / "DEPLOYMENT.md").write_text("changed\n")
        self.assertIn("DEPLOYMENT.md", self.script("release").stderr)
        self.git("checkout", "DEPLOYMENT.md")
        self.git("tag", "v0.0.8", "main~1")
        self.assertIn("a tag v0.0.8 já existe", self.script("release").stderr)

    def test_push_sends_only_the_release(self):
        remote = tempfile.TemporaryDirectory()
        self.addCleanup(remote.cleanup)
        subprocess.run(["git", "init", "-q", "--bare", remote.name], check=True)
        self.git("remote", "add", "origin", remote.name)
        heads = lambda: self.git("ls-remote", "origin")
        self.ok("merge", "1")
        self.git("tag", "-a", "v0.0.7", "main~1", "-m", "older, never sent")
        self.ok("release")
        released = self.git("rev-parse", "HEAD")
        self.git("commit", "-q", "--allow-empty", "-m", "Not released yet")
        self.assertIn("publica a imagem no GHCR", self.ok("push", "--dry-run").stdout)
        self.assertEqual(heads(), "")
        self.ok("push")
        self.assertIn(f"{released}\trefs/heads/main", heads())
        self.assertIn("refs/tags/v0.0.8", heads())
        self.assertNotIn("v0.0.7", heads())
        # Repeating it is harmless, also once the remote branch is ahead of the release.
        self.git("push", "-q", "origin", "main")
        self.ok("push")
        self.assertIn(self.git("rev-parse", "main") + "\trefs/heads/main", heads())

    def fake_orca(self):
        # Minimal stand-in for the Orca CLI: worktree create/rm through plain git (ISSUE-129).
        fake = self.root.parent / f"{self.root.name}-orca"
        fake.write_text("""#!/usr/bin/env python3
import subprocess, sys
a = sys.argv[1:]
opt = lambda name: a[a.index(name) + 1]
if a[:2] == ["worktree", "create"]:
    path = opt("--repo")[5:] + "-wt-" + opt("--name")
    subprocess.run(["git", "worktree", "add", "-q", "-b", opt("--branch"), path, opt("--base-branch")], check=True)
elif a[:2] == ["worktree", "rm"]:
    subprocess.run(["git", "worktree", "remove", opt("--worktree")[5:]], check=True)
print("{}")
""")
        fake.chmod(0o755)
        self.addCleanup(fake.unlink)
        self.env["ORCA_BIN"] = str(fake)

    def test_merge_removes_clean_worktree_of_the_branch(self):
        self.fake_orca()
        branch = "fix/1-teste"
        self.git("checkout", "-q", "main")
        wt = str(self.root) + "-wt-merge"
        self.git("worktree", "add", "-q", wt, branch)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", wt], cwd=self.root, capture_output=True))
        # A failed check keeps the worktree, on the branch as it was.
        before = self.state()
        self.assertNotEqual(self.merge(CHECK_CMD="false").returncode, 0)
        self.assertEqual(self.state(), before)
        self.assertTrue(Path(wt).exists())
        # The check must use the files of the worktree, not the folders make exported for main.
        probe = "import os,sys; sys.exit(any(k in os.environ for k in ('TUNETRAIL_WEB_DIR', 'TUNETRAIL_LANGS_DIR')))"
        result = self.merge(CHECK_CMD=f'{sys.executable} -c "{probe}"', TUNETRAIL_WEB_DIR="/main/assets", TUNETRAIL_LANGS_DIR="/main/langs")
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertFalse(Path(wt).exists())
        self.assertEqual(self.git("log", "-1", "--format=%s"), "#1: Corrige teste")

    def test_merge_refuses_dirty_worktree(self):
        self.fake_orca()
        branch = "fix/1-teste"
        self.git("checkout", "-q", "main")
        wt = str(self.root) + "-wt-dirty"
        self.git("worktree", "add", "-q", wt, branch)
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", wt], cwd=self.root, capture_output=True))
        (Path(wt) / "feature.txt").write_text("unsaved\n")
        result = self.merge()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("mudanças não commitadas", result.stderr)
        self.assertEqual(self.git("tag"), "")

    def test_worktree_starts_task_in_its_own_checkout(self):
        self.fake_orca()
        self.git("checkout", "-q", "main")
        self.git("branch", "-D", "fix/1-teste")
        self.task("OPEN")
        result = subprocess.run([sys.executable, "scripts/issue.py", "worktree", "1"], cwd=self.root, env=self.env,
                                capture_output=True, text=True)
        wt = Path(str(self.root) + "-wt-issue-1")
        self.addCleanup(lambda: subprocess.run(["git", "worktree", "remove", "--force", str(wt)], cwd=self.root, capture_output=True))
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertEqual(self.git("rev-parse", "--abbrev-ref", "HEAD"), "main", "main checkout untouched")
        self.assertIn({"name": "in progress"}, self.issues()[0]["labels"])

    def assertRejected(self, needle):
        head = self.git("rev-parse", "HEAD")
        result = self.merge()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(needle, result.stderr)
        self.assertEqual(self.git("rev-parse", "HEAD"), head)

    def test_rejects_task_not_accepted(self):
        self.task("OPEN")
        self.assertRejected("só integra ou lança tarefa aceita")

    def test_rejects_commit_without_prefix(self):
        (self.root / "other.txt").write_text("y\n")
        self.git("add", ".")
        self.git("commit", "-qm", "wip")
        self.assertRejected(f"sem o prefixo '#1: '")

    def test_rejects_unrelated_changes(self):
        (self.root / "DEPLOYMENT.md").write_text("changed\n")
        self.assertRejected("DEPLOYMENT.md")


if __name__ == "__main__":
    unittest.main()
