"""Run only as Homepage's config folder owner, never with elevated access."""
import hashlib
import os
import stat
import sys
import tempfile
from pathlib import Path

LIMIT = 1 << 20


def read(path):
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None, 0o600
    with os.fdopen(fd, 'rb') as stream:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_uid != os.getuid() or st.st_nlink != 1:
            raise ValueError("unexpected file")
        data = stream.read(LIMIT + 1)
        if len(data) > LIMIT:
            raise ValueError("file too large")
        return data, st.st_mode & 0o777


def main(folder, name, action, expected):
    os.chdir(folder)
    path = Path(name)
    if os.stat('.').st_uid != os.getuid():
        raise ValueError("owner changed")
    old, mode = read(path)
    if action == "read":
        if old is None:
            return 3
        sys.stdout.buffer.write(old)
        return 0
    if expected != ("-" if old is None else hashlib.sha256(old).hexdigest()):
        raise ValueError("concurrent modification")
    if action == "remove":
        path.unlink()
        return 0
    if action != "write":
        raise ValueError("unknown action")
    with tempfile.NamedTemporaryFile(dir=".", delete=False) as temp:
        staged = Path(temp.name)
        try:
            temp.write(sys.stdin.buffer.read())
            temp.flush()
            os.fchmod(temp.fileno(), mode)
            os.fsync(temp.fileno())
            os.replace(staged, path)
        finally:
            staged.unlink(missing_ok=True)
    return 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
