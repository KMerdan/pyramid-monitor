"""All account, session and request data here are synthetic."""

import json
import shlex
import subprocess
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import observe

HERE = Path(__file__).resolve().parent
SETUP = HERE / "automatic.py"


def event(project):
    return {
        "hook_event_name": "PostModelRequest",
        "cwd": str(project),
        "transcript_path": None,
        "session_id": "worker-thread",
        "thread_id": "worker-thread",
        "turn_id": "turn",
        "request_id": "request",
        "response_id": "response",
        "status": "completed",
        "attempt_number": 1,
        "kind": "sampling",
        "token_usage": {
            "input_tokens": 80,
            "output_tokens": 20,
            "total_tokens": 100,
            "cached_input_tokens": 40,
            "reasoning_output_tokens": 5,
        },
        "error": "PRIVATE",
    }


class AutomaticTests(unittest.TestCase):
    def setUp(self):
        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.home = Path(workspace.name).resolve()
        self.account = (
            self.home / "Library/Application Support/orca/codex-accounts/test case's account/home"
        )
        self.account.mkdir(parents=True)
        self.store = (
            self.home / ".local/state/pyramid-monitor/codex" / observe.directory_key(self.account)
        )
        self.checkout = self.home / "workspace"
        self.checkout.mkdir()
        self.hooks = self.account / "hooks.json"
        self.env = {"HOME": str(self.home), "CODEX_HOME": str(self.account)}

    def setup_command(self, action, success=True):
        p = subprocess.run(
            [sys.executable, "-I", SETUP, action],
            capture_output=True,
            env=self.env,
            check=False,
            timeout=10,
        )
        self.assertEqual(p.returncode == 0, success, p.stderr)
        return p.stdout

    def test_enable_once_disable_preserves_other_hooks_and_trust(self):
        other = {"hooks": [{"type": "command", "command": "existing"}]}
        original = {
            "hooks": {"SessionStart": [other], "PostModelRequest": [other]},
            "description": "existing",
        }
        self.hooks.write_text(json.dumps(original))
        trust = self.account / "config.toml"
        trust.write_text("# original")
        self.setup_command("enable")
        first = self.hooks.read_bytes()
        self.setup_command("enable")
        self.assertEqual(first, self.hooks.read_bytes())
        self.assertEqual(
            self.setup_command("status"), b"registered (trust unknown, verify in /hooks)\n"
        )
        hooks = json.loads(first)["hooks"]
        self.assertEqual(hooks["SessionStart"], [other])
        self.assertEqual(hooks["PostModelRequest"][0], other)
        self.assertEqual(len(hooks["PostModelRequest"]), 2)
        command = shlex.split(hooks["PostModelRequest"][1]["hooks"][0]["command"])
        self.assertEqual(
            Path(command[command.index("-B") + 1]).read_bytes(), (HERE / "observe.py").read_bytes()
        )
        self.setup_command("disable")
        self.assertEqual(json.loads(self.hooks.read_bytes()), original)
        self.assertEqual(self.setup_command("status"), b"absent\n")
        self.assertEqual(trust.read_text(), "# original")

    def test_mirror_keeps_only_selected_account_active(self):
        default = self.home / ".codex"
        default.mkdir()
        src = default / "hooks.json"
        original = {
            "hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "existing"}]}]}
        }
        src.write_text(json.dumps(original))
        self.hooks.write_text(json.dumps(original))
        (self.account / ".orca-managed-home").touch()
        self.setup_command("enable", False)

        def shared(action):
            return subprocess.check_output(
                [sys.executable, "-I", SETUP, action, "--shared"], env=self.env, timeout=10
            )

        shared("enable")
        self.assertEqual(json.loads(src.read_bytes()), json.loads(self.hooks.read_bytes()))
        # Replace the managed copy with a fresh mirror before the second enable.
        self.hooks.write_bytes(src.read_bytes())
        shared("enable")
        (group,) = json.loads(src.read_bytes())["hooks"]["PostModelRequest"]
        command = group["hooks"][0]["command"]
        other = dict(self.env, CODEX_HOME=str(default), ORCA_AGENT_SESSION_ID="session")
        data = json.dumps(event(self.checkout)).encode()
        for env in (other, self.env):
            self.assertEqual(
                subprocess.check_output(["/bin/sh", "-c", command], input=data, env=env), b""
            )
        script = next((self.account / "pyramid-monitor").glob("observer-*.py"))
        subprocess.check_output([sys.executable, "-I", script], input=data, env=other)
        self.assertFalse(self.store.exists())
        subprocess.check_output(
            ["/bin/sh", "-c", command], input=data, env=dict(self.env, ORCA_AGENT_SESSION_ID="session")
        )
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 1)
        shared("disable")
        self.assertEqual(json.loads(src.read_bytes()), original)
        self.assertEqual(json.loads(self.hooks.read_bytes()), original)

    def test_reject_invalid_config_and_wrong_account(self):
        for body in ("broken", '{"hooks":{},"hooks":{}}', '{"hooks": {"PostModelRequest": "x"}}'):
            self.hooks.write_text(body)
            self.setup_command("enable", False)
            self.assertEqual(self.hooks.read_text(), body)
        self.hooks.unlink()
        other = self.home / "other.json"
        other.write_text("{}")
        self.hooks.symlink_to(other)
        self.setup_command("enable", False)
        self.assertEqual(other.read_text(), "{}")
        self.env["CODEX_HOME"] = str(self.home)
        self.setup_command("enable", False)
        self.assertFalse((self.home / "hooks.json").exists())

    def test_ignores_chat_missing_context_failed_and_invalid_counts(self):
        base = event(self.checkout)
        for change in (
            {"transcript_path": "PRIVATE"},
            {"kind": "compaction"},
            {"status": "failed"},
            {"session_id": "parent"},
            {"token_usage": None},
            {"request_id": None, "response_id": None},
            {"token_usage": dict(base["token_usage"], total_tokens=101)},
            {"token_usage": dict(base["token_usage"], reasoning_output_tokens=21)},
        ):
            observe.collect({**base, **change}, "session", self.store)
        observe.collect(base, None, self.store)
        self.assertFalse(self.store.exists())

    def test_concurrent_sessions_and_worktrees_replay(self):
        self.setup_command("enable")
        hook = json.loads(self.hooks.read_text())["hooks"]["PostModelRequest"][0]["hooks"][0]
        worktrees = [self.home / "one", self.home / "two"]
        for project in worktrees:
            project.mkdir()

        def send(values):
            project, session = values
            notification = dict(event(project), turn_id=session)
            cp = subprocess.run(
                ["/bin/sh", "-c", hook["command"]],
                input=json.dumps(notification).encode(),
                capture_output=True,
                check=True,
                timeout=10,
                env=dict(self.env, ORCA_AGENT_SESSION_ID=session),
            )
            self.assertEqual(cp.stdout + cp.stderr, b"")

        jobs = [(p, s) for p in worktrees for s in ("session-1", "session-2")] * 4
        with ThreadPoolExecutor(max_workers=8) as pool:
            list(pool.map(send, jobs))
        files = list(self.store.glob("*/*.json"))
        self.assertEqual(len(files), 4)
        self.assertEqual(len({f.parent for f in files}), 2)
        self.assertEqual(len({json.loads(f.read_text())["origin"] for f in files}), 4)
        for project in worktrees:
            label = subprocess.check_output(
                [sys.executable, "-I", SETUP, "status", "--worktree", project],
                env=dict(self.env, ORCA_AGENT_SESSION_ID="session-1"),
                text=True,
                timeout=10,
            ).split()[-1]
            self.assertEqual(len(label), 6)
            self.assertTrue(
                any(json.loads(f.read_text())["origin"].startswith(label.lower()) for f in files)
            )
        schema = json.loads((HERE / "request.schema.json").read_text())
        for file in files:
            self.assertNotRegex(
                file.read_text(), "PRIVATE|worker-thread|session-|request_id|cwd|turn_id"
            )
            self.assertEqual(file.stat().st_mode & 0o777, 0o600)
            row = json.loads(file.read_text())
            self.assertEqual(set(row), set(schema["required"]))
            self.assertRegex(row["origin"], schema["properties"]["origin"]["pattern"])
            self.assertEqual(row["totalTokens"], 100)
            self.assertEqual(file.stat().st_nlink, 1)

    def test_requests_replay_and_worktree_symlinks(self):
        base = event(self.checkout)
        for attempt in [1, 2, 1]:
            observe.collect(dict(base, response_id=None, attempt_number=attempt), "session", self.store)
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 2)
        alternate = self.home / "alternate"
        alternate.symlink_to(self.store, target_is_directory=True)
        observe.collect(base, "session", alternate)
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 2)

    def test_parsing_has_no_host_requirement_and_ignores_private_fields(self):
        e = event(self.checkout)
        del e["cwd"]
        turn, req, row = observe.parse_request(e)
        self.assertEqual(
            (turn, req),
            (observe.digest(["worker-thread", "turn"]), observe.digest(["response", "response"])),
        )
        self.assertEqual(
            row,
            {
                "inputTokens": 80,
                "outputTokens": 20,
                "cachedInputTokens": 40,
                "reasoningOutputTokens": 5,
                "totalTokens": 100,
            },
        )
        for v in (-1, True, None, "80", 80.0, 10**10 + 1):
            self.assertIsNone(
                observe.parse_request({**e, "token_usage": dict(e["token_usage"], input_tokens=v)})
            )
        observe.collect(e, "session", self.store)
        self.assertFalse(self.store.exists())

    def test_upgrade_two_managed_accounts_and_invalid_mirror(self):
        shared = self.home / ".codex"
        shared.mkdir()
        source = shared / "hooks.json"
        original = {
            "hooks": {"PostModelRequest": [{"hooks": [{"command": "other", "type": "command"}]}]}
        }
        source.write_text(json.dumps(original))
        homes = [self.account, self.account.parent.parent / "second/home"]
        for account in homes:
            account.mkdir(exist_ok=True, parents=True)
            (account / ".orca-managed-home").touch()
            (account / "config.toml").write_text("# existing")

        def run(home, mode, ok=True):
            proc = subprocess.run(
                [sys.executable, "-I", SETUP, mode, "--shared"],
                check=False,
                capture_output=True,
                timeout=10,
                env=dict(self.env, CODEX_HOME=str(home)),
            )
            self.assertEqual(proc.returncode == 0, ok, proc.stderr)
            return proc.stdout

        self.hooks.write_text("broken")
        run(homes[0], "enable", False)
        self.assertEqual(json.loads(source.read_bytes()), original)
        self.hooks.unlink()
        run(homes[0], "enable")
        old = source.read_text()
        import hashlib

        simulated = old.replace(
            hashlib.sha256((HERE / "observe.py").read_bytes()).hexdigest(), "0" * 64
        )
        self.assertNotEqual(old, simulated)
        for path in (source, self.hooks):
            path.write_text(simulated)
        run(homes[0], "enable")
        self.assertEqual(source.read_text(), old)
        self.assertIn(b"trust unknown", run(homes[0], "status"))
        run(homes[1], "enable")
        groups = json.loads(source.read_text())["hooks"]["PostModelRequest"]
        self.assertEqual(len(groups), 3)
        for i, account in enumerate(homes):
            for g in groups[1:]:
                subprocess.run(
                    ["/bin/sh", "-c", g["hooks"][0]["command"]],
                    input=json.dumps(dict(event(self.checkout), turn_id=str(i))).encode(),
                    check=True,
                    timeout=10,
                    env=dict(self.env, CODEX_HOME=str(account), ORCA_AGENT_SESSION_ID="orca"),
                )
        for account in homes:
            folder = self.store.parent / observe.directory_key(account)
            self.assertEqual(len(list(folder.glob("*/*.json"))), 1)
            self.assertEqual((account / "config.toml").read_text(), "# existing")
        run(homes[0], "disable")
        self.assertEqual(
            json.loads(source.read_text())["hooks"]["PostModelRequest"], [groups[0], groups[2]]
        )
        run(homes[1], "disable")
        self.assertEqual(json.loads(source.read_text()), original)

    def test_malformed_oversize_and_unavailable_storage_are_silent(self):
        self.setup_command("enable")
        h = json.loads(self.hooks.read_text())["hooks"]["PostModelRequest"][0]["hooks"][0]
        data = json.dumps(event(self.checkout)).encode()

        def invoke(content):
            cp = subprocess.run(
                ["/bin/sh", "-c", h["command"]],
                check=False,
                input=content,
                env=dict(self.env, ORCA_AGENT_SESSION_ID="orca"),
                capture_output=True,
                timeout=10,
            )
            self.assertEqual((cp.returncode, cp.stdout, cp.stderr), (0, b"", b""))

        for bad in (b"[", b"\xff", data + b" " * 65536, b'{"kind":"bad",' + data[1:], b"[" * 2048):
            invoke(bad)
        self.assertFalse(self.store.exists())
        (self.home / ".local").touch()
        invoke(data)
        self.assertFalse(self.store.exists())

    def test_malformed_identity_does_not_fall_back_to_a_second_key(self):
        base = event(self.checkout)
        observe.collect(base, "session", self.store)
        for patch in (
            {"turn_id": "  "},
            {"response_id": ""},
            {"response_id": []},
            {"response_id": False},
            {"response_id": " " * 5},
            {"response_id": "a" * 257},
        ):
            self.assertIsNone(observe.parse_request({**base, **patch}))
            observe.collect({**base, **patch}, "session", self.store)
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 1)

    def test_upgrade_legacy_command_and_tolerate_missing_observer(self):
        self.setup_command("enable")
        current = self.hooks.read_text()
        legacy = current.replace("; then ", "; then exec ").replace(" >/dev/null 2>&1 || :; fi", "; fi")
        self.assertNotEqual(current, legacy)
        self.hooks.write_text(legacy)
        self.setup_command("enable")
        self.assertEqual(self.hooks.read_text(), current)
        script = next((self.account / "pyramid-monitor").glob("observer-*.py"))
        script.unlink()
        cmd = json.loads(current)["hooks"]["PostModelRequest"][0]["hooks"][0]["command"]
        proc = subprocess.run(
            ["/bin/sh", "-c", cmd],
            check=True,
            env=dict(self.env, ORCA_AGENT_SESSION_ID="orca"),
            input=json.dumps(event(self.checkout)).encode(),
            timeout=10,
            capture_output=True,
        )
        self.assertEqual(proc.stdout + proc.stderr, b"")
        self.assertFalse(self.store.exists())
        self.setup_command("disable")
        self.assertEqual(self.setup_command("status"), b"absent\n")

    def test_reused_directory_has_a_distinct_ledger(self):
        data = event(self.checkout)
        observe.collect(data, "session", self.store)
        old = observe.directory_key(self.checkout)
        self.checkout.rename(self.home / "old")
        self.checkout.mkdir()
        observe.collect(data, "session", self.store)
        self.assertNotEqual(old, observe.directory_key(self.checkout))
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 2)


if __name__ == "__main__":
    unittest.main()
