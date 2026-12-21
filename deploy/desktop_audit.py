#!/usr/bin/env python3
"""Read-only Linux evidence for desktop draft follow-up. Never print profile paths or values."""
import os
from pathlib import Path
import stat
import subprocess
import sys


def command(*args):
    return subprocess.run(args, check=True, timeout=30, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL).stdout.strip()


def check_mounts(lines, host=False, devices=None):
    rows = [line.split() for line in lines]
    if any(len(r) < 10 or "-" not in r[6:] for r in rows):
        raise ValueError("invalid mountinfo")
    if host:
        devices = {}
        for path in ("/", "/data", "/srv/appdata"):
            matches = [r for r in rows if r[4] == path]
            if len(matches) != 1:
                raise ValueError("missing or overlaid mount")
            devices[path] = matches[0][2]
        if devices["/srv/appdata"] != devices["/"] or devices["/data"] == devices["/"]:
            raise ValueError("unexpected mount layout")
        if not any(r[4] == "/srv/appdata" and r[3] == "/srv/appdata" for r in rows):
            raise ValueError("unexpected bind source")
    if not rows or not devices:
        raise ValueError("missing mount data")
    for r in rows:
        on_appdata = r[2] == devices["/srv/appdata"] and (r[3] + "/").startswith("/srv/appdata/")
        # The root filesystem shares appdata's device. A bind from another
        # directory on it would escape the source-based flag check below.
        if host and ((r[4].startswith("/srv/appdata/") and not on_appdata)
                     or (r[4].startswith("/data/") and r[2] != devices["/data"])):
            raise ValueError("unexpected nested mount needs a separate review")
        if r[2] == devices["/data"] or on_appdata:
            if not {"nosuid", "nodev"} <= set(r[5].split(",")):
                raise ValueError("unsafe mount")
    return devices


def profiles(root):
    # Metadata only. Do not descend into the profile, follow symlinks or
    # enumerate individual browser files.
    for browser, profile in (("firefox", "mozilla"), ("chrome", "google-chrome")):
        folder = root
        for part in (browser, ".config", profile):
            folder = folder / part
            try:
                mode = folder.lstat().st_mode
            except FileNotFoundError:
                yield browser, "profile directory absent"
                break
            if not stat.S_ISDIR(mode):
                raise ValueError("unexpected profile path")
        else:
            yield browser, "profile retained, directory mode %04o" % stat.S_IMODE(mode)


def running():
    ids = command("docker", "ps", "--no-trunc", "-q").splitlines()
    if not ids or not all(len(cid) == 64 and all(c in "0123456789abcdef" for c in cid) for cid in ids):
        raise ValueError("cannot establish running set")
    return set(ids)


def pid(cid):
    value = command("docker", "inspect", "--type", "container", "-f", "{{.State.Pid}}", cid)
    if not value.isdecimal() or int(value) < 2:
        raise ValueError("container stopped")
    return value


def audit():
    if os.geteuid() != 0 or sys.platform != "linux":
        raise ValueError("requires Linux root")
    command("systemctl", "is-active", "srv-appdata.mount")
    devices = check_mounts(Path("/proc/1/mountinfo").read_text().splitlines(), host=True)
    print("Host mounts have nosuid and nodev")
    before = {cid: pid(cid) for cid in running()}
    for value in before.values():
        check_mounts(Path("/proc", value, "mountinfo").read_text().splitlines(), devices=devices)
    if before != {cid: pid(cid) for cid in running()}:
        raise ValueError("containers changed")
    print("Running container mount tables checked:", len(before))
    if command("docker", "ps", "-aq", "--filter", "status=exited", "--filter", "status=dead",
               "--filter", "status=restarting"):
        raise ValueError("container status needs review")
    for browser, info in profiles(Path("/srv/appdata")):
        print(browser, info)
    docker_root = Path(command("docker", "info", "-f", "{{.DockerRootDir}}"))
    if not docker_root.is_absolute():
        raise ValueError("unknown Docker root")
    for label, directory in (("appdata", Path("/srv/appdata")), ("Docker", docker_root),
                             ("containerd", Path("/var/lib/containerd"))):
        if label == "containerd" and not directory.exists():
            print("No separate default containerd directory found")
            continue
        fs = os.statvfs(directory)
        print(label, "free GiB:", fs.f_bavail * fs.f_frsize // (1 << 30))
    print("Snapshot complete. Check boot logs and browser behavior separately.")


if __name__ == "__main__":
    try:
        audit()
    except (OSError, ValueError, subprocess.SubprocessError):
        sys.exit("STOP. Incomplete or unsafe desktop snapshot. Check mounts, services and profiles locally.")
