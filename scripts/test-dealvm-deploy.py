"""Exercise remote activation against a temporary installation; never uses SSH."""
import hashlib
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest

HELPER = Path(__file__).resolve().parent / "activate-dealvm-release.sh"


class ActivationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.commands = self.root / "bin"
        self.commands.mkdir()
        self.command("sudo", 'printf "%s\\n" "$*" >> "$TEST_ROOT/commands"\nexit 0')
        self.command("systemctl", "exit 0")
        self.command("sleep", "exit 0")
        self.command("curl", 'exit "${CURL_STATUS:-0}"')
        self.old = self.root / "releases" / "old"
        self.new = self.root / "releases" / "new"
        self.old.mkdir(parents=True)
        self.new.mkdir()
        (self.old / "dealscanner").write_text("old")
        (self.old / "dealscanner").chmod(0o755)
        (self.root / "current").symlink_to(self.old)
        (self.root / ".env").write_text("preserve-me\n")
        (self.root / "data").mkdir()
        with sqlite3.connect(self.root / "data" / "dealscanner.db") as db:
            db.execute("create table example (value text)")
            db.execute("insert into example values ('original')")
        for name in ["dealscanner", "frontend/index.html", "playwright-driver/package/cli.js", "playwright-driver/node"]:
            path = self.new / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("artifact")
            path.chmod(0o755)
        lines = [f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.relative_to(self.new)}\n"
                 for p in self.new.rglob("*") if p.is_file()]
        (self.new / "SHA256SUMS").write_text("".join(lines))

    def command(self, name, body):
        path = self.commands / name
        path.write_text("#!/bin/bash\n" + body + "\n")
        path.chmod(0o755)

    def activate(self, compact=False, **overrides):
        env = dict(os.environ, PATH=f"{self.commands}:{os.environ['PATH']}", TEST_ROOT=str(self.root), **overrides)
        return subprocess.run(["bash", str(HELPER), str(self.root), "new", str(compact).lower()], env=env, capture_output=True, text=True, timeout=10)

    def test_success_preserves_environment_and_backs_up_database(self):
        result = self.activate()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "current").resolve(), self.new)
        self.assertEqual((self.root / ".env").read_text(), "preserve-me\n")
        backup = self.root / "data" / "dealscanner.db.backup-new"
        self.assertEqual(backup.stat().st_mode & 0o777, 0o600)
        with sqlite3.connect(backup) as db:
            self.assertEqual(db.execute("select value from example").fetchone(), ("original",))

    def test_failed_readiness_restores_previous_release(self):
        result = self.activate(CURL_STATUS="22")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / "current").resolve(), self.old)
        self.assertIn("Database is not automatically reverted", result.stderr)
        self.assertEqual((self.root / "commands").read_text().count("start dealscanner"), 2)

    def test_compact_readiness_failure_restores_database_and_release(self):
        storage = self.new / "storage"
        storage.mkdir()
        (storage / "compact-sqlite-catalog.py").write_text("import os,sys\nfrom pathlib import Path\nargs=sys.argv\np=Path(args[args.index('--database')+1])\nb=Path(args[args.index('--rollback-path')+1])\np.rename(b)\np.write_bytes(b'new database')\n")
        result = self.activate(compact=True, CURL_STATUS="22")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / "current").resolve(), self.old)
        with sqlite3.connect(self.root / "data" / "dealscanner.db") as db:
            self.assertEqual(db.execute("select value from example").fetchone(), ("original",))
        self.assertEqual((self.root / "data" / "dealscanner.db.failed-new").read_bytes(), b"new database")

    def test_corrupt_artifact_does_not_stop_service(self):
        (self.new / "dealscanner").write_text("corrupt")
        result = self.activate()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / "current").resolve(), self.old)
        self.assertFalse((self.root / "commands").exists())

    def test_failed_backup_preflight_does_not_stop_service(self):
        self.command("python3", "exit 1")
        result = self.activate()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / "current").resolve(), self.old)
        self.assertFalse((self.root / "commands").exists())

    def test_concurrent_activation_is_rejected(self):
        import fcntl
        with (self.root / ".deploy.lock").open("w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.activate()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Another deployment", result.stderr)
        self.assertFalse((self.root / "commands").exists())

    def test_success_prunes_old_releases_and_backups(self):
        for idx in range(1, 5):
            rel = self.root / "releases" / f"older-{idx}"
            rel.mkdir()
            os.utime(rel, (idx * 10, idx * 10))
            bkp = self.root / "data" / f"dealscanner.db.backup-older-{idx}"
            bkp.write_text("old-backup")
            os.utime(bkp, (idx * 10, idx * 10))

        result = self.activate()
        self.assertEqual(result.returncode, 0, result.stderr)
        remaining_releases = sorted(p.name for p in (self.root / "releases").iterdir() if p.is_dir())
        remaining_backups = sorted(p.name for p in (self.root / "data").glob("dealscanner.db.backup-*"))
        self.assertIn("new", remaining_releases)
        self.assertIn("old", remaining_releases)
        self.assertLessEqual(len(remaining_releases), 4)
        self.assertNotIn("older-1", remaining_releases)
        self.assertIn("dealscanner.db.backup-new", remaining_backups)
        self.assertEqual(len(remaining_backups), 3)
        self.assertNotIn("dealscanner.db.backup-older-1", remaining_backups)


if __name__ == "__main__":
    unittest.main()
