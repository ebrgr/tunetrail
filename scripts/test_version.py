"""Exercise version changes in isolated repositories, without touching project files."""
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("version.py")
# The lines of each synchronized file that state the current version, written as the real files do.
CURRENT = {
    "Dockerfile": ["ARG TUNETRAIL_VERSION={v}"],
    "deploy/compose.yaml": ["    image: ghcr.io/ebrgr/tunetrail:${{TUNETRAIL_IMAGE_TAG:-{v}}}"],
    "deploy/.env.example": ["TUNETRAIL_IMAGE_TAG={v}"],
    "README.md": [
        "Use a version tag such as `{v}` instead when you want a fixed release.",
        "The current source version is **TuneTrail {v}**; the 0.0.N version advances.",
    ],
    "DEPLOYMENT.md": [
        "**TuneTrail {v}**, a prerelease intended for testing.",
        "The target image is `ghcr.io/ebrgr/tunetrail:{v}`, built for Linux amd64",
        "Current source: **TuneTrail {v}**. A matching image must be published.",
    ],
}
# Sentences about the past. Their numbers stay even when they equal the current version (ISSUE-250).
HISTORY = (
    "Since {v} the compose project and service are named `tunetrail`.\n"
    "These paths were exercised with TuneTrail 0.5 and {v} on fictional data.\n"
    "Versions advance once per task ({v} becomes 0.10). TuneTrail {v} was released.\n"
    "historical upstream 0.3.2-SUM-RC3 and v0.3.2, image ghcr.io/ebrgr/tunetrail:{v}\n"
)


class VersionTests(unittest.TestCase):
    def setUp(self):
        # Each test uses its own disposable repository and version files.
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        (self.root / "scripts").mkdir()
        (self.root / "scripts/version.py").write_text(SCRIPT.read_text())
        (self.root / "internal/version").mkdir(parents=True)
        self.git("init", "-q")
        self.git("config", "user.name", "Version Test")
        self.git("config", "user.email", "version-test@example.invalid")

    def git(self, *args):
        # Git history is confined to the temporary test directory.
        return subprocess.run(["git", *args], cwd=self.root, check=True, capture_output=True, text=True)

    def content(self, name, version, history):
        # Current places followed by sentences that mention a version as history.
        return "".join(line.format(v=version) + "\n" for line in CURRENT[name]) + HISTORY.format(v=history)

    def files(self, version):
        # The history repeats the current number, which is how real sentences were once rewritten.
        (self.root / "internal/version/VERSION").write_text(version + "\n")
        for name in CURRENT:
            p = self.root / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(self.content(name, version, version))

    def run_version(self, *args):
        # Inspect both successful and rejected invocations.
        return subprocess.run(["python3", "scripts/version.py", *args], cwd=self.root, capture_output=True, text=True)

    def commit(self):
        # Make the parent comparison use actual commit history.
        self.git("add", ".")
        self.git("commit", "-qm", "test")

    def test_bump_numeric_and_preserve_history(self):
        # Increment the patch sequence without changing historical references.
        for current, expected in [("0.0.3", "0.0.4"), ("0.0.9", "0.0.10"), ("0.0.99", "0.0.100"), ("0.0.141", "0.0.142")]:
            with self.subTest(current=current):
                self.files(current)
                result = self.run_version("--bump")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((self.root / "internal/version/VERSION").read_text().strip(), expected)
                for name in CURRENT:
                    self.assertEqual((self.root / name).read_text(), self.content(name, expected, current))

    def test_history_survives_later_bumps(self):
        # Repeated SemVer bumps still preserve the original historical text.
        self.files("0.0.9")
        for _ in range(3):
            result = self.run_version("--bump")
            self.assertEqual(result.returncode, 0, result.stderr)
        for name in CURRENT:
            self.assertEqual((self.root / name).read_text(), self.content(name, "0.0.12", "0.0.9"))

    def test_missing_or_stale_place_rejected(self):
        # A place that is gone, outdated or malformed fails the check, and the bump writes nothing.
        for name, lines in CURRENT.items():
            for line in lines:
                for broken in ["removed", line.format(v="0.0.6"), line.format(v="0.0.7-rc1"),
                               line.format(v="0.0.7") + "\n" + line.format(v="0.0.6")]:
                    with self.subTest(name=name, broken=broken):
                        self.files("0.0.7")
                        p = self.root / name
                        p.write_text(p.read_text().replace(line.format(v="0.0.7") + "\n", broken + "\n", 1))
                        before = {n: (self.root / n).read_text() for n in CURRENT}
                        for args in [(), ("--bump",)]:
                            result = self.run_version(*args)
                            self.assertNotEqual(result.returncode, 0)
                            self.assertIn(f"Version out of sync: {name}", result.stderr)
                        self.assertEqual({n: (self.root / n).read_text() for n in CURRENT}, before)
                        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.0.7\n")

    def test_parent_migration_and_numeric_order(self):
        # Keep the original SUM transition and compare patch numbers numerically.
        self.files("0.3.2-SUM-RC3")
        self.commit()
        self.files("0.0.3")
        self.commit()
        self.assertEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.3")
        self.git("commit", "--allow-empty", "-qm", "same version")
        self.assertNotEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.4")
        self.commit()
        self.assertEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.10")
        self.commit()
        self.files("0.0.9")
        self.commit()
        self.assertNotEqual(self.run_version("--check-parent").returncode, 0)

    def test_not_lower_allows_unchanged_version(self):
        # Ordinary commits keep the version; only a regression is rejected.
        self.files("0.0.8")
        self.commit()
        self.git("commit", "--allow-empty", "-qm", "same version")
        self.assertEqual(self.run_version("--check-not-lower").returncode, 0)
        self.assertNotEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.9")
        self.commit()
        self.assertEqual(self.run_version("--check-not-lower").returncode, 0)
        self.files("0.0.7")
        self.commit()
        result = self.run_version("--check-not-lower")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("decreased", result.stderr)

    def test_legacy_migration_after_bump(self):
        # A first TuneTrail commit may already have been bumped to 0.4.
        self.files("0.3.2-SUM-RC3")
        self.commit()
        self.files("0.0.4")
        self.commit()
        self.assertEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.2")
        self.assertNotEqual(self.run_version("--check-parent").returncode, 0)

    def test_two_field_parent_transition(self):
        # A format-only commit may retain N; publication must increase it.
        for current, strict, nondecreasing in [
            ("0.0.142", True, True), ("0.0.141", False, True),
            ("0.0.140", False, False),
        ]:
            with self.subTest(current=current):
                self.files("0.141")
                self.commit()
                self.files(current)
                self.commit()
                for flag, accepted in [("--check-parent", strict), ("--check-not-lower", nondecreasing)]:
                    result = self.run_version(flag)
                    self.assertEqual(result.returncode == 0, accepted, result.stderr)

    def test_new_release_line(self):
        # A new line restarts the patch count and still ranks above every earlier version.
        for parent in ["0.141", "0.0.236"]:
            with self.subTest(parent=parent):
                self.files(parent)
                self.commit()
                self.files("0.1.0")
                self.commit()
                self.assertEqual(self.run_version("--check-parent").returncode, 0)
        result = self.run_version("--bump")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.1.1\n")
        self.commit()
        self.assertEqual(self.run_version("--check-parent").returncode, 0)
        # The minor bump opens the next line (#84).
        result = self.run_version("--bump", "minor")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "internal/version/VERSION").read_text(), "0.2.0\n")
        self.commit()
        self.assertEqual(self.run_version("--check-parent").returncode, 0)
        self.files("0.0.300")
        self.commit()
        self.assertNotEqual(self.run_version("--check-not-lower").returncode, 0)

    def test_invalid_version_rejected(self):
        # Current source versions require canonical 0.M.N without leading zeroes.
        for version in ["0.0.03", "0.01.0", "0.141", "1.0", "1.0.0", "0.0.3-SUM-RC3"]:
            with self.subTest(version=version):
                self.files(version)
                self.assertNotEqual(self.run_version().returncode, 0)


if __name__ == "__main__":
    unittest.main()
