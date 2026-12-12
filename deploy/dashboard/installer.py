"""Deploy the Aurora dashboard against the existing Media Stack (Linux)."""
import argparse
import fcntl
import hashlib
import json
import os
import pwd
import re
import secrets
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
STACK = Path("/opt/mediastack")
ROOT = Path("/root")
AURORA = Path("/etc/aurora/aurora.env")
COMPOSE = "docker-compose.yml"
BEFORE = "ffae874e4ca3e5310c4f3b4a28286078d8bd4c308490d46c2f44cfb37a26b8bf"
KEY = "AURORA_DASHBOARD_KEY"
HASH = "AURORA_DASHBOARD_TOKEN_SHA256"
CONFIG = ("services.yaml", "custom.js", "custom.css")
ICONS = ("aurora.svg", "store.svg", "lumi.svg", "seerr.svg", "tinyauth.svg")
LIMIT = 1 << 20


class InstallerError(ValueError):
    pass


def require(ok, message):
    if not ok:
        raise InstallerError(message)


def digest(data):
    return "-" if data is None else hashlib.sha256(data).hexdigest()


def trusted(folder):
    for parent in [folder, *folder.parents]:
        st = parent.lstat()
        require(stat.S_ISDIR(st.st_mode) and st.st_uid == 0 and not st.st_mode & 0o022,
                f"Expected a root-controlled directory at {parent}")


def root_read(path, optional=False):
    try:
        st = path.lstat()
    except FileNotFoundError:
        if optional:
            return None
        raise
    require(stat.S_ISREG(st.st_mode) and st.st_uid == 0 and not st.st_mode & 0o022
            and st.st_nlink == 1, f"Expected a regular root-owned file at {path}")
    if path.name in ('.env', 'aurora.env'):
        require(not st.st_mode & 0o007, f"Other users can read {path}")
    return path.read_bytes()


def root_write(path, data):
    if data is None:
        path.unlink()
        return
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        try:
            tmp.write(data)
            tmp.flush()
            if path.exists():
                st = path.stat()
                os.fchown(tmp.fileno(), st.st_uid, st.st_gid)
                os.fchmod(tmp.fileno(), st.st_mode & 0o777)
            else:
                os.fchmod(tmp.fileno(), 0o644)  # new icon
            os.fsync(tmp.fileno())
            os.replace(tmp.name, path)
        finally:
            Path(tmp.name).unlink(missing_ok=True)


def value(data, key, default=None):
    matches = [s for s in data.decode().splitlines()
               if re.match(r"^\s*(?:export\s+)?" + key + r"\s*=", s)]
    if not matches:
        return default
    require(len(matches) == 1 and matches[0].startswith(key + "="),
            f"Expected a single plain {key}= line")
    return matches[0].split("=", 1)[1]


def credentials(stack, aurora):
    key, configured = value(stack, KEY), value(aurora, HASH)
    if key is None and configured is None:
        key = secrets.token_hex(32)
        return (stack + f"\n{KEY}={key}\n".encode(),
                aurora + f"\n{HASH}={digest(key.encode())}\n".encode())
    require(key and re.fullmatch("[0-9a-f]{64}", key) and digest(key.encode()) == configured,
            "Dashboard credentials missing or inconsistent. Check both files locally.")
    return stack, aurora


def config_io(folder, owner, name, action="read", old=None, data=None):
    # Isolate the untrusted config folder. No inherited terminal, groups,
    # application credentials, or root paths opened by the child as root.
    cmd = ["setpriv", "--no-new-privs", "--clear-groups", f"--reuid={owner.pw_uid}",
           f"--regid={owner.pw_gid}", sys.executable, "-I", "-c",
           (HERE / "config_io.py").read_text(), str(folder), name, action, digest(old)]
    with tempfile.TemporaryFile() as out:
        p = subprocess.run(["prlimit", f"--fsize={LIMIT}", "--", *cmd], input=data or b"",
                           stdout=out, stderr=subprocess.DEVNULL, start_new_session=True,
                           cwd="/", env={"PATH": os.defpath}, timeout=30)
        if action == "read" and p.returncode == 3:
            return None
        require(p.returncode == 0, f"Could not {action} {name} as Homepage owner")
        out.seek(0)
        return out.read(LIMIT + 1)


RENDER_ERRORS = {
    "Expand YAML anchors before editing the dashboard.",
    "Duplicate service field.",
    "Use block YAML for dashboard services.",
    "Multiple Aurora cards without a unique Watching card.",
    "Incomplete Aurora dashboard widget pair.",
    "No compatible dashboard group for the missing tile.",
    "Check existing Aurora card markers.",
    "Check existing Store card markers.",
    "Check Store link markers.",
    "Cannot render Homepage files. Check YAML, encoding and staging paths.",
}


def run(cmd, purpose, *, cwd=STACK, timeout=90, env=None, render_errors=False):
    # Compose and YAML diagnostics can contain secrets. Never relay them.
    p = subprocess.run(cmd, cwd=cwd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                       stderr=subprocess.PIPE if render_errors else subprocess.DEVNULL,
                       timeout=timeout, env=env)
    if render_errors and p.returncode:
        error = p.stderr.decode(errors="replace").strip()
        if error in RENDER_ERRORS:
            raise InstallerError(error)
    require(p.returncode == 0, purpose + " failed")
    return p.stdout


def compose_command(file):
    cmd = ["docker", "compose", "--project-directory", str(STACK), "-f", str(file)]
    override = STACK / "docker-compose.override.yml"
    if root_read(override, optional=True) is not None:
        cmd.extend(["-f", str(override)])
    return cmd


def compose_hashes(file, key):
    lines = run(compose_command(file) + ["config", "--hash", "*"], "Compose comparison",
                env={**os.environ, KEY: key}).decode().splitlines()
    hashes = dict(line.split() for line in lines)
    require("homepage" in hashes, "Homepage service not found")
    return hashes


def render(current, domain):
    with tempfile.TemporaryDirectory(dir=ROOT) as tmp:
        src, dst = Path(tmp) / 'before', Path(tmp) / 'after'
        src.mkdir()
        dst.mkdir()
        for name in CONFIG:
            if current[name] is not None:
                (src / name).write_bytes(current[name])
        run(["prlimit", "--as=268435456", "--cpu=15", "--", sys.executable, "-I",
             str(HERE / "render.py"), "--input", str(src), "--output", str(dst),
             "--domain", domain], "Rendering Homepage files (check layout and python3-yaml)",
            render_errors=True)
        files = {name: (dst / name).read_bytes() for name in CONFIG}
        require(all(0 < len(data) <= LIMIT for data in files.values()), "Rendered file size invalid")
        return files


def backup(current, target):
    folder = Path(tempfile.mkdtemp(prefix="dashboard-backup-", dir=ROOT))
    for name, data in current.items():
        if data is not None:
            (folder / name).write_bytes(data)
    checks = {k: [digest(v), digest(target[k])] for k, v in current.items()}
    (folder / "manifest.json").write_text(json.dumps(checks))
    print("Rollback backup:", folder, flush=True)


def restore(folder, current):
    require(re.fullmatch(re.escape(str(ROOT)) + r"/dashboard-backup-[a-z0-9_]+", str(folder)), "Invalid backup path")
    trusted(folder)
    checks = json.loads(root_read(folder / "manifest.json"))
    target = {}
    for name, data in current.items():
        saved = root_read(folder / name, optional=True)
        before, after = checks[name]
        require(digest(saved) == before and digest(data) in (before, after),
                f"Unexpected changes to {name}. Compare privately before rollback.")
        target[name] = saved
    # On a resumed rollback the files may already match the backup but
    # Aurora may still be using the other credential in memory.
    return target, checks["aurora.env"][0] != checks["aurora.env"][1]


def refresh(aurora):
    if aurora:
        run(["systemctl", "restart", "aurora.service"], "Aurora restart", timeout=180)
    run(compose_command(STACK / COMPOSE) + ["up", "-d", "--no-deps", "--force-recreate",
         "--pull", "never", "homepage"], "Homepage restart", timeout=180)


def verify(domain):
    # Docker exec uses the new container's environment. Neither the bearer
    # nor the reply is in the command line, on the console, or in shell history.
    run(["docker", "exec", "homepage", "node", "-e", """
const http = require('node:http');
const local = path => new Promise((resolve, reject) => {
  const req = http.get('http://127.0.0.1:3000' + path,
    {headers: {Host: process.env.HOMEPAGE_ALLOWED_HOSTS}, signal:AbortSignal.timeout(2000)},
    res => {
      res.resume();
      const svg = (res.headers['content-type'] || '').startsWith('image/svg+xml');
      resolve(res.statusCode === 200 && (!path.endsWith('.svg') || svg));
    });
  req.on('error', reject);
});
const key = process.env.HOMEPAGE_VAR_AURORA_DASHBOARD_KEY;
if (!key || process.env.HOMEPAGE_VAR_DOMAIN !== process.argv[1]) process.exit(1);
const url = 'https://' + process.argv[1] + '/api/service/dashboard';
(async () => {
  for (let i=0; i<6; i++) {
    try {
      if (!await local('/api/healthcheck')) throw Error();
      const icons = ['aurora','lumi','store','seerr','tinyauth'];
      const ok = await Promise.all(icons.map(name => local('/icons/aurorapro/' + name + '.svg')));
      if (ok.includes(false)) throw Error();
      const opts = {redirect:'error', signal:AbortSignal.timeout(6000)};
      if ((await fetch(url, opts)).status !== 401) throw Error();
      const result = await fetch(url, {...opts,headers: {Authorization:'Bearer '+key}});
      if (result.ok && Array.isArray((await result.json()).streams)) return;
    } catch {}
    await new Promise(resolve => setTimeout(resolve, 2000));
  }
  process.exit(1);
})();
""", domain], "Homepage or authenticated Aurora dashboard check")


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    actions = cli.add_mutually_exclusive_group()
    actions.add_argument("--apply", action="store_true")
    actions.add_argument("--rollback", type=Path, metavar="BACKUP")
    args = cli.parse_args()
    require(os.geteuid() == 0 and sys.platform == "linux", "Run as root on the Linux server")
    os.umask(0o077)
    for folder in (STACK, AURORA.parent, ROOT):
        trusted(folder)
    lock = os.open(STACK, os.O_DIRECTORY)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        deploy(args)
    finally:
        os.close(lock)


def deploy(args):
    icons = STACK / "dashboard-icons"
    if icons.exists() or icons.is_symlink():
        trusted(icons)
        require(all(p.name in ICONS for p in icons.iterdir()),
                "Unexpected files in dashboard-icons. Use a dedicated directory.")
    paths = {".env": STACK / ".env", "aurora.env": AURORA, COMPOSE: STACK / COMPOSE,
             **{name: icons / name for name in ICONS}}
    current = {k: root_read(path, optional=k in ICONS) for k, path in paths.items()}
    env = current[".env"]
    domain = value(env, "DOMAIN", "")
    require(re.fullmatch(r"[a-z0-9-]+(?:\.[a-z0-9-]+)+", domain), "Invalid DOMAIN")
    folder = Path(value(env, "APPDATA", "")) / "homepage"
    require(folder.is_absolute() and ".." not in folder.parts, "Expected absolute APPDATA")
    st = folder.lstat()
    require(stat.S_ISDIR(st.st_mode) and st.st_uid == int(value(env, "PUID", "-1")),
            "Homepage must be a real directory owned by PUID")
    if not st.st_uid:
        trusted(folder)
    owner = pwd.getpwuid(st.st_uid)
    for name in CONFIG:
        current[name] = config_io(folder, owner, name)
    require(current["services.yaml"] is not None, "Missing Homepage services.yaml")
    if args.rollback:
        target, restart_aurora = restore(args.rollback, current)
    else:
        template = (HERE.parents[1] / "server" / COMPOSE).read_bytes()
        require(current[COMPOSE] == template or digest(current[COMPOSE]) == BEFORE,
                "Unexpected live Compose file. Reconcile its changes before installing.")
        stack, aurora = credentials(env, current["aurora.env"])
        require(value(aurora, HASH) != value(aurora, "AURORA_SERVICE_TOKEN_SHA256", "").strip("\"' ").lower(),
                "Dashboard credentials must be separate from Lumi")
        target = {".env": stack, "aurora.env": aurora, COMPOSE: template,
                  **{k: (HERE / 'icons' / k).read_bytes() for k in ICONS},
                  **render(current, domain)}
    with tempfile.TemporaryDirectory(dir=ROOT) as work:
        candidate = Path(work) / COMPOSE
        candidate.write_bytes(target[COMPOSE])
        before = compose_hashes(paths[COMPOSE], value(env, KEY, ""))
        after = compose_hashes(candidate, value(target[".env"], KEY, ""))
        before.pop("homepage")
        after.pop("homepage")
        require(before == after, "The Compose change would affect other services")
    changes = [k for k in current if target[k] != current[k]]
    if not args.rollback:
        restart_aurora = "aurora.env" in changes
    print("Files to change:", ", ".join(changes) or "none")
    if not args.apply and not args.rollback:
        print("Dry run complete. No services restarted.")
        return
    if not changes:
        if args.rollback:
            refresh(restart_aurora)
        else:
            verify(domain)
        return
    backup(current, target)
    if not icons.exists():
        icons.mkdir()
        icons.chmod(0o755)

    def replace(name, old, new):
        if name in CONFIG:
            action = "remove" if new is None else "write"
            config_io(folder, owner, name, action, old, new)
            require(config_io(folder, owner, name) == new, f"Could not verify {name}")
        else:
            path = paths[name]
            require(root_read(path, optional=True) == old, f"{name} changed during installation")
            root_write(path, new)

    # A private backup and exact-content checks allow recovery even after
    # an interruption. Avoid replacing files someone edited in the meantime.
    touched = []
    restarting = False
    try:
        for name in changes:
            touched.append(name)
            replace(name, current[name], target[name])
        restarting = True
        refresh(restart_aurora)
        if not args.rollback:
            verify(domain)
    except BaseException:
        print("Update failed. Restoring previous files.", file=sys.stderr)
        failed = []
        for name in reversed(touched):
            try:
                actual = (config_io(folder, owner, name) if name in CONFIG
                          else root_read(paths[name], optional=True))
                if actual != current[name]:
                    replace(name, target[name], current[name])
            except Exception:
                failed.append(name)
        if failed:
            raise InstallerError("Manual recovery needed for: " + ", ".join(failed))
        if restarting:
            refresh(restart_aurora)
        raise
    print("Rollback complete." if args.rollback else "Homepage and Aurora dashboard checks passed.")


if __name__ == "__main__":
    try:
        main()
    except ValueError as exc:
        sys.exit(str(exc) if type(exc) == InstallerError else "Invalid input file")
    except Exception as exc:
        sys.exit("Dashboard update stopped: " + type(exc).__name__)
