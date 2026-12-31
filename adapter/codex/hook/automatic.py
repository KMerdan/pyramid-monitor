"""Install or remove one diagnostic hook in the active Orca Codex account."""

import argparse
import fcntl
import hashlib
import json
import os
import re
import shlex
import stat
import sys
import tempfile
from pathlib import Path

NAME = "Pyramid Monitor · Codex usage"
EVENT = "PostModelRequest"
SILENT = " >/dev/null 2>&1 || :; fi"


def account():
    home = Path(os.environ.get("CODEX_HOME", ""))
    accounts = Path.home() / "Library/Application Support/orca/codex-accounts"
    if not (
        home.parent.parent == accounts and home.name == "home" and home.resolve(strict=True) == home
    ):
        raise ValueError("Run this from the target local Orca Codex account.")
    info = home.stat()
    if info.st_uid != os.getuid() or info.st_mode & 0o022:
        raise ValueError("Unsafe account directory.")
    return home


def unique(pairs):
    data = dict(pairs)
    if len(data) != len(pairs):
        raise ValueError("Duplicate configuration keys.")
    return data


def current(path):
    try:
        info = path.lstat()
    except FileNotFoundError:
        return None
    if (
        not stat.S_ISREG(info.st_mode)
        or info.st_uid != os.getuid()
        or info.st_nlink != 1
        or info.st_mode & 0o022
        or info.st_size > 1024 * 1024
    ):
        raise ValueError("Unsafe hooks.json. Refusing to modify it.")
    return path.read_bytes()


def guard(home):
    # The shared definition can appear under other accounts. The shell
    # only starts Python for a matching Orca-managed session.
    return (
        'if [ "$CODEX_HOME" = '
        + shlex.quote(str(home))
        + ' ] && [ -n "$ORCA_AGENT_SESSION_ID" ]; then '
    )


def directory_key(path):
    st = path.stat()
    return hashlib.sha256(f"{st.st_dev}:{st.st_ino}:{path}".encode()).hexdigest()


def managed(group, home, directory):
    if not isinstance(group, dict) or set(group) != {"hooks"} or not isinstance(group["hooks"], list):
        return
    if len(group["hooks"]) != 1:
        return
    hook = group["hooks"][0]
    if not isinstance(hook, dict) or hook.get("statusMessage") != NAME or hook.get("type") != "command":
        return
    command = hook.get("command", "")
    if not isinstance(command, str):
        return
    prefix = guard(home)
    if command.startswith(prefix) and command.endswith(SILENT):
        command = command[len(prefix) : -len(SILENT)]
    elif command.startswith(prefix + "exec ") and command.endswith("; fi"):
        # Upgrade registrations created by the prototype in place.
        command = command[len(prefix + "exec ") : -4]
    else:
        return
    try:
        args = shlex.split(command)
    except ValueError:
        return
    if len(args) not in (4, 6) or args[1:3] != ["-I", "-B"]:
        return
    if len(args) == 6 and (args[4] != "--include-chats" or not re.fullmatch("[a-f0-9]{64}", args[5])):
        return
    observer = Path(args[3])
    if not re.fullmatch(r"observer-[a-f0-9]{64}\.py", observer.name):
        return
    if observer.parent == home / "pyramid-monitor" or (
        observer.parent.parent == directory.parent and re.fullmatch("[a-f0-9]{64}", observer.parent.name)
    ):
        return args


def observer_status(args, home, directory):
    observer = Path(args[3])
    if observer.parent == home / "pyramid-monitor":
        if observer.parent.is_symlink():
            return "legacy-symlink"
    elif observer.parent != directory:
        # A rebuilt mirror has a new account directory identity. Do not
        # inspect the referenced old account's files or register twice.
        return "stale-account"
    if observer.resolve() != observer:
        return "unsafe"
    code = current(observer)
    if code is None:
        return "missing"
    if observer.name != "observer-" + hashlib.sha256(code).hexdigest() + ".py":
        return "changed"
    return "current" if code == Path(__file__).with_name("observe.py").read_bytes() else "outdated"


def counter_files(home, root):
    # Inspect only names and metadata in this ledger. The bounded Go reader
    # validates the evidence and the service separately checks attribution.
    folder = Path.home() / ".local/state/pyramid-monitor/codex" / directory_key(home) / directory_key(root)
    if not root.is_dir() or folder.is_relative_to(root) or folder.resolve() != folder:
        return "unavailable"
    try:
        info = folder.stat()
    except FileNotFoundError:
        return "0"
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        return "unavailable"
    count = 0
    with os.scandir(folder) as entries:
        for i, entry in enumerate(entries):
            if i >= 16384:
                return "over import limit"
            if re.fullmatch(r"(?:[a-f0-9]{64}-){2}[a-f0-9]{64}\.json", entry.name) and entry.is_file(
                follow_symlinks=False
            ):
                count += 1
    return str(count)


def private_copy(path, data, preflight):
    if preflight:
        if current(path) not in (None, data):
            raise ValueError("Unexpected contents in a pinned file.")
        return
    try:
        with path.open("xb") as handle:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(data)
    except FileExistsError:
        if current(path) != data:
            raise ValueError("Unexpected contents in a pinned file.")


def configure(home, action, destination, *, preflight=False, root_key=None):
    # Keep pinned code and backups out of Orca's replaceable account mirror.
    directory = Path.home() / ".local/state/pyramid-monitor/hooks" / directory_key(home)
    path = destination / "hooks.json"
    original = current(path)
    cfg = json.loads(original, object_pairs_hook=unique) if original is not None else {}
    groups = cfg.setdefault("hooks", {}).setdefault(EVENT, [])
    if not isinstance(groups, list):
        raise TypeError("Unexpected PostModelRequest settings.")
    ours = {i: args for i, g in enumerate(groups) if (args := managed(g, home, directory))}
    if len(ours) > 1:
        raise ValueError("Multiple Monitor hooks found. No changes made.")
    if action in ("status", "disable") and not ours:
        return "absent"
    index = next(iter(ours), None)
    if action == "status":
        args = ours[index]
        chats = "on" if args[4:] else "off"
        if args[4:] and root_key:
            chats += " (this worktree)" if args[5] == root_key else " (other worktree)"
        state = observer_status(args, home, directory)
        return f"registered (include-chats={chats}, observer={state}, trust unknown, verify in /hooks)"
    if directory.resolve() != directory:
        raise ValueError("Unsafe monitor directory.")
    if not preflight:
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    if directory.exists() and (
        not directory.is_dir() or directory.stat().st_uid != os.getuid() or directory.stat().st_mode & 0o077
    ):
        raise ValueError("Unsafe monitor directory.")
    if action == "enable":
        code = Path(__file__).with_name("observe.py").read_bytes()
        observer = directory / ("observer-" + hashlib.sha256(code).hexdigest() + ".py")
        private_copy(observer, code, preflight)
        args = [str(Path(sys.executable).resolve()), "-I", "-B", str(observer)]
        if root_key:
            args.extend(["--include-chats", root_key])
        command = guard(home) + shlex.join(args) + SILENT
        group = {
            "hooks": [{"type": "command", "command": command, "timeout": 3, "statusMessage": NAME}]
        }
        if ours:
            if groups[index] == group:
                return "already registered"
            groups[index] = group
        else:
            groups.append(group)
    else:
        groups.pop(index)
        if not groups:
            del cfg["hooks"][EVENT]
    if original is not None:
        backup = directory / ("before-" + hashlib.sha256(original).hexdigest() + ".json")
        private_copy(backup, original, preflight)
    if preflight:
        change = "replace" if ours else "add"
        mode = "on for this worktree" if root_key else "off"
        return f"would {change} Monitor hook (include-chats={mode})"
    # No trust decisions or other Codex settings are written here.
    with tempfile.NamedTemporaryFile("w", dir=destination, delete=False) as handle:
        temp = Path(handle.name)
        try:
            json.dump(cfg, handle, ensure_ascii=False, indent=2, allow_nan=False)
            handle.write("\n")
            handle.flush()
            os.fsync(handle.fileno())
            if current(path) != original:
                raise ValueError("Concurrent hooks change. Retry with the new settings.")
            os.replace(temp, path)
        finally:
            temp.unlink(missing_ok=True)
    return "registered (review in /hooks)" if action == "enable" else "removed"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("enable", "status", "disable"))
    parser.add_argument(
        "--worktree", type=Path, help="Select an exact chat root for enable or inspect this root with status."
    )
    parser.add_argument(
        "--include-chats",
        action="store_true",
        help="Include new ordinary Orca root requests only in the specified worktree.",
    )
    parser.add_argument("--dry-run", action="store_true", help="Preview enable without writing any files.")
    parser.add_argument(
        "--shared",
        action="store_true",
        help="Update the shared Codex hook source and this account mirror, guarded by account and session.",
    )
    args = parser.parse_args()
    action = args.action
    if args.dry_run and action != "enable":
        parser.error("--dry-run applies only to enable")
    if args.worktree and action != "status" and not args.include_chats:
        parser.error("--worktree requires status or enable --include-chats")
    if args.include_chats and action != "enable":
        parser.error("--include-chats applies only to enable")
    if args.include_chats and not args.worktree:
        parser.error("--include-chats requires --worktree")
    root = args.worktree.resolve(strict=True) if args.worktree else None
    if root and not root.is_dir():
        parser.error("--worktree requires a directory")
    root_key = directory_key(root) if root else None
    home = account()
    if not args.shared and action != "status" and (home / ".orca-managed-home").exists():
        raise ValueError("Orca rebuilds this mirror. Use --shared for the account-guarded source.")
    directory = Path.home() / ".codex" if args.shared else home
    if (
        directory.resolve(strict=True) != directory
        or directory.stat().st_uid != os.getuid()
        or directory.stat().st_mode & 0o022
    ):
        raise ValueError("Unsafe configuration directory.")
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.shared and action != "status" and not args.dry_run:
            # Validate both inputs before changing either of them.
            configure(home, action, home, preflight=True, root_key=root_key)
        if args.shared:
            shared = configure(home, action, directory, preflight=args.dry_run, root_key=root_key)
            print("Shared source", shared)
        print(configure(home, action, home, preflight=args.dry_run, root_key=root_key))
        if action == "status" and root:
            print("Worktree counter files (unverified)", counter_files(home, root))
            session = os.getenv("ORCA_AGENT_SESSION_ID")
            if not session:
                print("Orca session unavailable")
                return
            worktree = hashlib.sha256(str(root).encode()).hexdigest()
            label = json.dumps(["orca", worktree, session], ensure_ascii=False, separators=(",", ":"))
            print("Orca session", hashlib.sha256(label.encode()).hexdigest()[:6].upper())
    finally:
        os.close(fd)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, AttributeError, TypeError) as exc:
        message = (
            str(exc)
            if type(exc) is ValueError
            and str(exc).startswith(
                ("Run this", "Orca rebuilds", "Unsafe ", "Concurrent ", "Multiple Monitor")
            )
            else "Check account scope and hooks.json. Inspect both registrations before retrying."
        )
        raise SystemExit(f"Monitor setup stopped. {message}") from None
