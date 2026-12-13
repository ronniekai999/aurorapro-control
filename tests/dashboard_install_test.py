"""Installer tests use disposable files only. No real Docker/systemd commands."""
import argparse
import contextlib
import io
import os
from pathlib import Path
import subprocess
import shutil
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "deploy/dashboard"))
import installer as app
import config_io


class Credentials(unittest.TestCase):
    def test_pair_is_dedicated_and_idempotent(self):
        env, aurora = app.credentials(b"DOMAIN=test.invalid", b"OTHER=keep")
        key = app.value(env, app.KEY)
        self.assertEqual(app.value(aurora, app.HASH), app.digest(key.encode()))
        self.assertNotIn(key.encode(), aurora)
        self.assertEqual(app.credentials(env, aurora), (env, aurora))
        for a, b in [(env, b""), (b"", aurora), (env + env, aurora),
                     (env, aurora.rstrip() + b"x"), (env, aurora.replace(b"=", b"=x"))]:
            with self.assertRaises(ValueError):
                app.credentials(a, b)

    def test_reject_duplicate_settings(self):
        for line in (" export DOMAIN=x", "DOMAIN =x", "DOMAIN=x"):
            with self.assertRaises(ValueError):
                app.value(("DOMAIN=test.invalid\n" + line).encode(), "DOMAIN")


class OwnerIO(unittest.TestCase):
    @unittest.skipUnless(os.getuid() == 0 and shutil.which("setpriv") and shutil.which("prlimit"),
                         "requires root with util-linux")
    def test_drop_privileges(self):
        owner = app.pwd.getpwnam("nobody")
        with tempfile.TemporaryDirectory(dir="/tmp") as temp:
            folder = Path(temp) / "homepage"
            folder.mkdir()
            root_file = Path(temp) / "example"
            root_file.write_text("untouched")
            root_file.chmod(0o600)
            Path(temp).chmod(0o711)
            os.chown(folder, owner.pw_uid, owner.pw_gid)
            name = "custom.js"
            path = folder / name
            self.assertIsNone(app.config_io(folder, owner, name))
            app.config_io(folder, owner, name, "write", None, b"hello")
            self.assertEqual(path.stat().st_uid, owner.pw_uid)
            self.assertEqual(app.config_io(folder, owner, name), b"hello")
            app.config_io(folder, owner, name, "remove", b"hello")
            path.symlink_to(root_file)
            with self.assertRaises(ValueError):
                app.config_io(folder, owner, name, "write", None, b"changed")
            self.assertEqual(root_file.read_text(), "untouched")


class Readiness(unittest.TestCase):
    def test_only_known_probe_labels_are_displayed(self):
        for output, reason in [(b"startup", "4 minutes"), (b"icon-store", "store.svg"),
                               (b"authenticated", "authenticated"), (b"ok\\nSECRET", "Unexpected"),
                               (b"", "Unexpected")]:
            with patch.object(app, "run", return_value=output) as run, \
                    self.assertRaisesRegex(app.InstallerError, reason) as error:
                app.verify("test.invalid")
            self.assertNotIn("SECRET", str(error.exception))
            self.assertGreaterEqual(run.call_args.kwargs["timeout"], 330)

    @unittest.skipUnless(shutil.which("node"), "requires Node.js")
    def test_real_probe_with_virtual_clock(self):
        # Exercise the shipped node -e source, without any Docker or network.
        fake = """
const mode = process.env.MODE;
let now = 0;
global.performance = {now: () => now};
require('node:timers/promises').setTimeout = async ms => { now += ms; };
require('node:http').get = (url, opts, callback) => {
  if (mode === 'timeout' || now < 90000) throw Error('ECONNREFUSED');
  const svg = mode !== 'icon' || !url.endsWith('/lumi.svg');
  callback({resume() {}, statusCode: 200, headers: {'content-type': svg ? 'image/svg+xml' : 'text/plain'}});
  return {on() {}};
};
global.fetch = async (url, opts) => {
  if (!opts.headers) return {status: mode === 'public' ? 200 : 401};
  if (opts.headers.Authorization !== 'Bearer dummy') throw Error();
  return {ok: mode !== 'denied', json: async () => mode === 'bad' ? {} : {streams: []}};
};
"""
        code = fake + (app.HERE / "verify.cjs").read_text()
        for mode, result in [("slow", "ok"), ("timeout", "startup"), ("icon", "icon-lumi"),
                             ("public", "anonymous"), ("denied", "authenticated"), ("bad", "payload")]:
            with self.subTest(mode=mode):
                out = subprocess.check_output(
                    [shutil.which("node"), "-e", code, "test.invalid"], timeout=10,
                    env={"HOMEPAGE_VAR_DOMAIN": "test.invalid", "MODE": mode,
                         "HOMEPAGE_VAR_AURORA_DASHBOARD_KEY": "dummy"})
                self.assertEqual(out.strip(), result.encode())


class Deploy(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = root = Path(temp.name)
        stack = root / "stack"
        stack.mkdir()
        self.front = front = root / "homepage"
        front.mkdir()
        self.env = stack / ".env"
        self.env.write_text(f"DOMAIN=test.invalid\nPUID={os.getuid()}\nAPPDATA={root}\n")
        self.aurora = root / "aurora.env"
        self.aurora.write_text("OTHER=keep")
        self.compose = stack / app.COMPOSE
        self.compose.write_text("old compose")
        (front / "services.yaml").write_text("""- Apps:
    - AuroraPro:
        href: https://test.invalid
    - Store:
        href: https://store.test.invalid
""")
        (front / "custom.js").write_text("// My own code\n")
        self.before = self.snapshot()
        self.console = io.StringIO()
        self.events = []
        self.unhealthy = False
        self.extra_change = False
        args = dict(STACK=stack, ROOT=root, AURORA=self.aurora,
                    BEFORE=app.digest(self.compose.read_bytes()), trusted=lambda folder: None,
                    root_read=lambda path, optional=False: path.read_bytes()
                    if path.exists() or not optional else None, run=self.fake_run)
        overrides = patch.multiple(app, **args)
        overrides.start()
        self.addCleanup(overrides.stop)
        # Exercise the actual owner helper without requiring root on a developer Mac.
        original = subprocess.run

        def owner(cmd, **kw):
            self.assertEqual(cmd[0], "prlimit")
            return original(cmd[cmd.index(sys.executable):], **kw)
        self.real_run = original
        proc = patch.object(app.subprocess, "run", owner)
        proc.start()
        self.addCleanup(proc.stop)

    def fake_run(self, cmd, purpose, **kwargs):
        if cmd[0] == "prlimit":
            launch = cmd[cmd.index(sys.executable):]
            return self.real_run(launch, check=True, capture_output=True).stdout
        if "--hash" in cmd:
            key = kwargs["env"][app.KEY]
            other = "changed" if key and self.extra_change else "ok"
            return f"homepage updated\nother {other}\n".encode()
        if cmd[0] == "systemctl":
            self.events.append("aurora")
        elif cmd[:2] == ["docker", "compose"] and "up" in cmd:
            self.assertEqual(cmd[-1], "homepage")
            self.assertIn("--no-deps", cmd)
            self.events.append("homepage")
        elif cmd[:3] == ["docker", "exec", "homepage"]:
            self.events.append("probe")
            if self.unhealthy:
                raise ValueError("unhealthy")
            return b"ok\n"
        else:
            self.fail("Unexpected subprocess")

    def snapshot(self):
        return {p.relative_to(self.root): p.read_bytes() for p in self.root.rglob("*")
                if p.is_file() and "dashboard-backup-" not in str(p)}

    def install(self, apply=True, rollback=None):
        with contextlib.redirect_stdout(self.console):
            app.deploy(argparse.Namespace(apply=apply, rollback=rollback))

    def test_dry_apply_reapply_rollback(self):
        self.install(False)
        self.assertEqual(self.snapshot(), self.before)
        self.assertEqual(self.events, [])
        self.install()
        self.assertEqual(self.events, ["aurora", "homepage", "probe"])
        self.assertEqual(len(list((app.STACK / "dashboard-icons").glob("*.svg"))), 5)
        self.assertTrue((self.front / "custom.js").read_text().startswith("// My own code"))
        key = app.value(self.env.read_bytes(), app.KEY)
        self.assertNotIn(key, self.console.getvalue())
        self.assertNotIn(key, (self.front / "services.yaml").read_text())
        after = self.snapshot()
        self.install()
        self.assertEqual(self.snapshot(), after)
        self.assertEqual(self.events, ["aurora", "homepage", "probe", "probe"])
        folder, = self.root.glob("dashboard-backup-*")
        self.install(False, folder)
        self.assertEqual(self.snapshot(), self.before)

    def test_interrupted_rollback_reloads_credential_even_after_env_files_restored(self):
        self.install()
        folder, = self.root.glob("dashboard-backup-*")
        for file in (self.env, self.aurora):
            file.write_bytes((folder / file.name).read_bytes())
        self.events.clear()
        self.install(False, folder)
        self.assertEqual(self.snapshot(), self.before)
        self.assertEqual(self.events, ["aurora", "homepage"])
        self.events.clear()
        self.install(False, folder)
        self.assertEqual(self.events, ["aurora", "homepage"])

    def test_probe_failure_restores_everything(self):
        self.unhealthy = True
        with self.assertRaisesRegex(ValueError, "unhealthy"):
            self.install()
        self.assertEqual(self.events, ["aurora", "homepage", "probe", "aurora", "homepage"])
        self.assertEqual(self.snapshot(), self.before)

    def test_rollback_refuses_to_overwrite_new_edits(self):
        self.install()
        folder, = self.root.glob("dashboard-backup-*")
        (self.front / "custom.js").write_text("// changed later")
        after = self.snapshot()
        with self.assertRaisesRegex(ValueError, "Unexpected changes"):
            self.install(False, folder)
        self.assertEqual(self.snapshot(), after)

    def test_unrelated_compose_change_aborts(self):
        self.extra_change = True
        with self.assertRaisesRegex(ValueError, "other services"):
            self.install()
        self.assertEqual(self.snapshot(), self.before)

    def test_symlink_oversize_and_stale_content_are_rejected(self):
        link = self.front / "custom.css"
        link.symlink_to(self.env)
        with self.assertRaises(OSError):
            config_io.read(link)
        with self.assertRaisesRegex(ValueError, "Could not read"):
            self.install()
        link.unlink()
        link.write_bytes(b"x" * (app.LIMIT + 1))
        with self.assertRaisesRegex(ValueError, "Could not read"):
            self.install()
        link.write_text("previous")
        with self.assertRaisesRegex(ValueError, "Could not write"):
            app.config_io(self.front, app.pwd.getpwuid(os.getuid()), link.name, "write", b"wrong", b"new")
        self.assertEqual(link.read_text(), "previous")


if __name__ == "__main__":
    unittest.main()
