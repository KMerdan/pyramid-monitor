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


def managed(group, directory):
    if not isinstance(group, dict) or set(group) != {"hooks"} or not isinstance(group["hooks"], list):
        return False
    if len(group["hooks"]) != 1:
        return False
    hook = group["hooks"][0]
    if not isinstance(hook, dict) or hook.get("statusMessage") != NAME:
        return False
    command = hook.get("command", "")
    prefix = guard(directory.parent)
    if command.startswith(prefix) and command.endswith(SILENT):
        command = command[len(prefix) : -len(SILENT)]
    elif command.startswith(prefix + "exec ") and command.endswith("; fi"):
        # Upgrade registrations created by the prototype in place.
        command = command[len(prefix + "exec ") : -4]
    args = shlex.split(command)
    return (
        len(args) == 4
        and args[1:3] == ["-I", "-B"]
        and Path(args[3]).parent == directory
        and re.fullmatch(r"observer-[a-f0-9]{64}\.py", Path(args[3]).name) is not None
    )


def private_copy(path, data):
    try:
        with path.open("xb") as handle:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(data)
    except FileExistsError:
        if current(path) != data:
            raise ValueError("Unexpected contents in a pinned file.")


def configure(home, action, destination, *, preflight=False):
    directory = home / "pyramid-monitor"
    path = destination / "hooks.json"
    original = current(path)
    cfg = json.loads(original, object_pairs_hook=unique) if original is not None else {}
    groups = cfg.setdefault("hooks", {}).setdefault(EVENT, [])
    if not isinstance(groups, list):
        raise TypeError("Unexpected PostModelRequest settings.")
    ours = [i for i, g in enumerate(groups) if managed(g, directory)]
    if len(ours) > 1:
        raise ValueError("Multiple Monitor hooks found. No changes made.")
    if action == "status":
        return "registered (trust unknown, verify in /hooks)" if ours else "absent"
    if preflight:
        return
    if action == "disable" and not ours:
        return "absent"
    directory.mkdir(mode=0o700, exist_ok=True)
    if (
        directory.resolve() != directory
        or directory.stat().st_uid != os.getuid()
        or directory.stat().st_mode & 0o077
    ):
        raise ValueError("Unsafe monitor directory.")
    if action == "enable":
        code = Path(__file__).with_name("observe.py").read_bytes()
        observer = directory / ("observer-" + hashlib.sha256(code).hexdigest() + ".py")
        private_copy(observer, code)
        command = shlex.join([str(Path(sys.executable).resolve()), "-I", "-B", str(observer)])
        command = guard(home) + command + SILENT
        group = {
            "hooks": [{"type": "command", "command": command, "timeout": 3, "statusMessage": NAME}]
        }
        if ours:
            if groups[ours[0]] == group:
                return "already registered"
            groups[ours[0]] = group
        else:
            groups.append(group)
    else:
        groups.pop(ours[0])
        if not groups:
            del cfg["hooks"][EVENT]
    if original is not None:
        backup = directory / ("before-" + hashlib.sha256(original).hexdigest() + ".json")
        private_copy(backup, original)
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
        "--worktree", type=Path, help="Show the current Orca session label for this root with status"
    )
    parser.add_argument(
        "--shared",
        action="store_true",
        help="Update the shared Codex hook source and this account mirror, guarded by account and session.",
    )
    args = parser.parse_args()
    action = args.action
    if args.worktree and action != "status":
        parser.error("--worktree applies only to status")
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
        if args.shared:
            # Validate both inputs before changing either of them.
            configure(home, action, home, preflight=True)
            print("Shared source", configure(home, action, directory))
        print(configure(home, action, home))
        if args.worktree:
            session = os.getenv("ORCA_AGENT_SESSION_ID")
            if not session:
                raise ValueError("No Orca session identifier is available.")
            worktree = hashlib.sha256(str(args.worktree.resolve(strict=True)).encode()).hexdigest()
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
