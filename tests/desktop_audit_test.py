import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("audit", Path(__file__).resolve().parents[1] / "deploy/desktop_audit.py")
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)


class AuditTests(unittest.TestCase):
    host = [
        "1 0 8:1 / / rw - ext4 /dev/a rw",
        "2 1 8:2 / /data rw,nodev,nosuid - ext4 /dev/b rw",
        "3 1 8:1 /srv/appdata /srv/appdata rw,nosuid,nodev - ext4 /dev/a rw",
    ]

    def test_mounts_in_container(self):
        devices = audit.check_mounts(self.host, host=True)
        for source in ("8:1 /srv/appdata/firefox", "8:2 /media"):
            row = "4 1 " + source + " /config rw,nosuid,nodev - ext4 /dev/a rw"
            audit.check_mounts([row], devices=devices)
            for missing in (",nosuid", ",nodev"):
                with self.assertRaises(ValueError):
                    audit.check_mounts([row.replace(missing, "")], devices=devices)

    def test_unrecognized_nested_filesystem(self):
        for path in ("/data", "/srv/appdata"):
            row = f"4 2 8:3 / {path}/nested rw - ext4 /dev/c rw"
            with self.assertRaises(ValueError):
                audit.check_mounts(self.host + [row], host=True)

    def test_same_device_bind_from_outside_appdata(self):
        for flags in ("rw", "rw,nodev,nosuid"):
            row = f"4 3 8:1 /srv/appdata-old /srv/appdata/firefox {flags} - ext4 /dev/a rw"
            with self.assertRaises(ValueError):
                audit.check_mounts(self.host + [row], host=True)

    def test_incomplete_snapshot(self):
        for rows in ([], self.host[:-1], self.host * 2, self.host + ["bad"]):
            with self.assertRaises(ValueError):
                audit.check_mounts(rows, host=True)

    def test_profiles_only_stat_known_directories(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            profile = root / "firefox/.config/mozilla"
            profile.mkdir(parents=True)
            (profile / "private-filename").touch()
            entries = dict(audit.profiles(root))
            self.assertIn("retained", entries["firefox"])
            self.assertIn("absent", entries["chrome"])
            self.assertNotIn("private-filename", str(entries))
            (root / "chrome").symlink_to(root / "firefox")
            with self.assertRaises(ValueError):
                list(audit.profiles(root))
