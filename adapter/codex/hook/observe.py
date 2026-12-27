"""Opt-in Codex PostModelRequest diagnostics for one local Orca account."""

import hashlib
import json
import os
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

SCHEMA = "orca-codex-request-v1"
COUNTERS = {
    "inputTokens": "input_tokens",
    "outputTokens": "output_tokens",
    "cachedInputTokens": "cached_input_tokens",
    "reasoningOutputTokens": "reasoning_output_tokens",
    "totalTokens": "total_tokens",
}


def digest(value):
    data = json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
    return hashlib.sha256(data.encode()).hexdigest()


def identifier(value):
    return (
        isinstance(value, str) and 0 < len(value) <= 256 and value.isprintable() and bool(value.strip())
    )


def unique(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate field")
    return result


def parse_request(event):
    """Extract a completed, root, transient Codex request independently of any host."""
    if not isinstance(event, dict):
        return
    if (
        event.get("hook_event_name") != "PostModelRequest"
        or event.get("status") != "completed"
        or event.get("kind") != "sampling"
        or event.get("transcript_path", True) is not None
        or event.get("thread_id") != event.get("session_id")
    ):
        return
    thread, turn = event.get("thread_id"), event.get("turn_id")
    if not identifier(thread) or not identifier(turn):
        return
    # Each event is one request, not a cumulative turn counter. Replays
    # must resolve to the same filename even across concurrent handlers.
    if event.get("response_id") is not None:
        if not identifier(event["response_id"]):
            return
        request = digest(["response", event["response_id"]])
    else:
        attempt = event.get("attempt_number")
        if (
            not identifier(event.get("request_id"))
            or type(attempt) is not int
            or not 1 <= attempt <= 2**31 - 1
        ):
            return
        request = digest(["request", event["request_id"], attempt])
    usage = event.get("token_usage")
    if not isinstance(usage, dict):
        return
    row = {k: usage.get(field) for k, field in COUNTERS.items()}
    if not all(type(v) is int and 0 <= v <= 10**10 for v in row.values()):
        return
    if (
        row["inputTokens"] + row["outputTokens"] != row["totalTokens"]
        or row["cachedInputTokens"] > row["inputTokens"]
        or row["reasoningOutputTokens"] > row["outputTokens"]
    ):
        return
    return digest([thread, turn]), request, row


def directory_key(path):
    st = path.stat()
    return hashlib.sha256(f"{st.st_dev}:{st.st_ino}:{path}".encode()).hexdigest()


def collect(event, session, store):
    """Bind diagnostics to the exact working directory and an anonymous Orca origin."""
    if not identifier(session):
        return
    parsed = parse_request(event)
    if not parsed:
        return
    key, request, row = parsed
    cwd = event.get("cwd")
    if not isinstance(cwd, str) or not os.path.isabs(cwd):
        return
    root = Path(cwd).resolve(strict=True)
    if not root.is_dir() or store.is_relative_to(root):
        return
    worktree = hashlib.sha256(str(root).encode()).hexdigest()
    row["origin"] = digest(["orca", worktree, session])
    folder = store / directory_key(root)
    if folder.resolve() != folder:
        return
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    info = folder.stat()
    if info.st_uid != os.getuid() or info.st_mode & 0o077:
        return
    target = folder / f"{key}-{request}-{digest(row)}.json"
    at = datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
    # An exclusive link publishes a complete file without replacing an
    # earlier observation or locking other worktrees and sessions.
    with tempfile.NamedTemporaryFile("w", dir=folder, delete=False) as f:
        temp = Path(f.name)
        try:
            json.dump({"schema": SCHEMA, "at": at, **row}, f)
            f.flush()
            os.fsync(f.fileno())
            os.link(temp, target)
        except FileExistsError:
            pass
        finally:
            temp.unlink(missing_ok=True)


def main():
    try:
        session = os.environ.get("ORCA_AGENT_SESSION_ID")
        home = Path(os.environ.get("CODEX_HOME", ""))
        if not identifier(session) or not home.is_absolute() or home.resolve(strict=True) != home:
            return
        if Path(__file__).resolve().parent != home / "pyramid-monitor":
            return
        accounts = Path.home() / "Library/Application Support/orca/codex-accounts"
        if home.parent.parent != accounts or home.name != "home":
            return
        info = home.stat()
        if info.st_uid != os.getuid() or info.st_mode & 0o022:
            return
        account = directory_key(home)
        store = Path.home() / ".local/state/pyramid-monitor/codex" / account
        raw = sys.stdin.buffer.read(65537)
        if len(raw) <= 65536:
            collect(json.loads(raw, object_pairs_hook=unique), session, store)
    except (ValueError, TypeError, OSError, RuntimeError, OverflowError):
        # A diagnostic must not interrupt the model call or echo its input.
        return


if __name__ == "__main__":
    main()
