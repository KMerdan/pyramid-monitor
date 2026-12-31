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
        self.pins = self.store.parent.parent / "hooks" / observe.directory_key(self.account)
        self.checkout = self.home / "workspace"
        self.checkout.mkdir()
        self.hooks = self.account / "hooks.json"
        self.env = {"HOME": str(self.home), "CODEX_HOME": str(self.account)}

    def setup_command(self, action, success=True, *, args=()):
        p = subprocess.run(
            [sys.executable, "-I", SETUP, action, *args],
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
            self.setup_command("status"),
            b"registered (include-chats=off, observer=current, trust unknown, verify in /hooks)\n",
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

    def test_enable_chats_upgrades_both_sources_and_downgrades_in_place(self):
        shared = self.home / ".codex"
        shared.mkdir()
        source = shared / "hooks.json"
        other = {"type": "command", "statusMessage": "Pyramid Monitor · Codex usage", "command": "other"}
        original = {"hooks": {"PostModelRequest": [{"hooks": [other]}]}}
        for path in (source, self.hooks):
            path.write_text(json.dumps(original))
        (self.account / ".orca-managed-home").touch()
        self.env["ORCA_AGENT_SESSION_ID"] = "PRIVATE-SESSION"
        status = ("--shared", "--worktree", self.checkout)
        both = ("--shared", "--include-chats", "--worktree", self.checkout)
        worker = event(self.checkout)
        chat = dict(worker, transcript_path="/PRIVATE/DO-NOT-READ", turn_id="private-chat-turn")

        def send(payload):
            groups = json.loads(self.hooks.read_bytes())["hooks"]["PostModelRequest"]
            self.assertEqual(len(groups), 2)
            command = groups[1]["hooks"][0]["command"]
            self.assertEqual(
                subprocess.check_output(
                    ["/bin/sh", "-c", command], input=json.dumps(payload).encode(), env=self.env, timeout=10
                ),
                b"",
            )

        self.setup_command("enable", False, args=("--shared", "--include-chats"))
        self.assertIn(b"would add Monitor hook", self.setup_command("enable", args=(*both, "--dry-run")))
        self.assertFalse(self.pins.exists())
        self.assertEqual(source.read_text(), json.dumps(original))
        self.assertEqual(self.hooks.read_text(), json.dumps(original))
        self.setup_command("enable", args=("--shared",))
        send(chat)
        self.assertFalse(self.store.exists())
        self.setup_command("enable", args=both)
        first = source.read_bytes()
        self.setup_command("enable", args=both)
        self.assertEqual(first, source.read_bytes())
        self.assertEqual(first, self.hooks.read_bytes())
        initial = self.setup_command("status", args=status)
        self.assertEqual(initial.count(b"include-chats=on (this worktree), observer=current"), 2)
        self.assertNotIn(str(self.checkout).encode(), first)
        self.assertIn(b"counter files (unverified) 0", initial)
        self.assertFalse(self.store.exists())
        for data in (chat, worker, chat, worker):
            send(data)
        files = list(self.store.glob("*/*.json"))
        self.assertEqual(len(files), 2)
        for path in files:
            self.assertNotRegex(path.read_text(), "PRIVATE|private-chat|transcript|thread|turn|session|cwd")
        reported = self.setup_command("status", args=status)
        self.assertIn(b"counter files (unverified) 2", reported)
        self.assertNotIn(str(self.home).encode(), reported)
        self.assertNotIn(b"PRIVATE", reported)
        other = self.checkout / "nested"
        other.mkdir()
        send(dict(chat, cwd=str(other)))
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 2)
        send(dict(worker, cwd=str(other)))
        report = self.setup_command("status", args=("--worktree", other))
        self.assertIn(b"include-chats=on (other worktree)", report)
        self.assertIn(b"counter files (unverified) 1", report)
        self.setup_command("enable", args=("--shared",))
        send(dict(chat, response_id="later"))
        self.assertEqual(len(list(self.store.glob("*/*.json"))), 3)
        self.assertEqual(self.setup_command("status", args=status).count(b"include-chats=off"), 2)
        self.setup_command("enable", args=both)
        self.setup_command("disable", False, args=both)
        self.setup_command("disable", args=("--shared",))
        for path in (source, self.hooks):
            self.assertEqual(json.loads(path.read_bytes()), original)

    def test_chats_preserve_root_counter_and_payload_checks(self):
        chat = dict(event(self.checkout), transcript_path="/PRIVATE/NOT-OPENED")
        self.assertIsNone(observe.parse_request(chat))
        self.assertEqual(
            observe.parse_request(chat, include_chats=True),
            observe.parse_request(event(self.checkout)),
        )
        # Match the independent receipt fixture in adapter/pyramid/usage_test.go.
        receipt = dict(chat, thread_id="private-thread", session_id="private-thread", turn_id="private-turn")
        self.assertEqual(
            observe.parse_request(receipt, include_chats=True)[0],
            "ee94356b1be1b8795b14eee859644987380df3a503275d8580c9fff4c8f5aa0d",
        )
        for patch in (
            {"transcript_path": True},
            {"transcript_path": " "},
            {"session_id": "parent"},
            {"status": "failed"},
            {"kind": "compaction"},
            {"token_usage": None},
            {"token_usage": dict(chat["token_usage"], total_tokens=999)},
        ):
            self.assertIsNone(observe.parse_request({**chat, **patch}, include_chats=True))
        del chat["transcript_path"]
        self.assertIsNone(observe.parse_request(chat, include_chats=True))

    def test_status_does_not_follow_ledger_links_or_claim_an_observer_is_active(self):
        self.setup_command("enable", args=("--include-chats", "--worktree", self.checkout))
        script = next(self.pins.glob("observer-*.py"))
        script.write_text("# changed")
        self.assertIn(b"observer=changed", self.setup_command("status"))
        script.unlink()
        self.assertIn(b"observer=missing", self.setup_command("status"))
        self.store.mkdir(parents=True)
        (self.store / observe.directory_key(self.checkout)).symlink_to(self.checkout)
        report = self.setup_command("status", args=("--worktree", self.checkout))
        self.assertIn(b"counter files (unverified) unavailable", report)
        self.assertIn(b"Orca session unavailable", report)
        self.assertNotIn(str(self.home).encode(), report)

    def test_upgrade_mirrored_legacy_hook_leaves_symlink_and_target_untouched(self):
        shared = self.home / ".codex"
        target = shared / "pyramid-monitor"
        target.mkdir(parents=True)
        other = target / "other"
        other.write_text("preserve")
        legacy = self.account / "pyramid-monitor"
        legacy.symlink_to(target)
        (self.account / ".orca-managed-home").touch()
        self.setup_command("enable", args=("--shared",))
        config = json.loads(self.hooks.read_text())
        hook = config["hooks"]["PostModelRequest"][0]["hooks"][0]
        old = next(self.pins.glob("observer-*.py"))
        hook["command"] = hook["command"].replace(shlex.quote(str(old)), shlex.quote(str(legacy / old.name)))
        for path in (self.hooks, shared / "hooks.json"):
            path.write_text(json.dumps(config))
        self.assertIn(b"observer=legacy-symlink", self.setup_command("status"))
        options = ("--shared", "--include-chats", "--worktree", self.checkout)
        preview = self.setup_command("enable", args=(*options, "--dry-run"))
        self.assertEqual(preview.count(b"would replace Monitor hook"), 2)
        self.assertEqual(json.loads(self.hooks.read_text()), config)
        self.setup_command("enable", args=options)
        self.assertIn(b"observer=current", self.setup_command("status"))
        self.setup_command("disable", args=("--shared",))
        self.assertEqual(json.loads(self.hooks.read_text()), {"hooks": {}})
        self.assertTrue(legacy.is_symlink())
        self.assertEqual(list(target.iterdir()), [other])
        self.assertEqual(other.read_text(), "preserve")

    def test_pinned_directory_cannot_redirect_to_another_location(self):
        other = self.home / "untrusted"
        other.mkdir()
        self.pins.parent.parent.mkdir(parents=True)
        self.pins.parent.symlink_to(other)
        self.setup_command("enable", False)
        self.setup_command("enable", False, args=("--dry-run",))
        self.assertFalse(self.hooks.exists())
        self.assertEqual(list(other.iterdir()), [])

    def test_rebuilt_mirror_replaces_the_stale_setup_for_this_account(self):
        shared = self.home / ".codex"
        shared.mkdir()
        self.setup_command("enable", args=("--shared",))
        original = self.hooks.read_bytes()
        self.account.rename(self.account.parent / "old")
        self.account.mkdir()
        self.hooks.write_bytes(original)
        report = self.setup_command("status", args=("--shared",))
        self.assertEqual(report.count(b"observer=stale-account"), 2)
        self.setup_command("enable", args=("--shared",))
        self.assertNotEqual(self.hooks.read_bytes(), original)
        self.assertEqual(self.hooks.read_bytes(), (shared / "hooks.json").read_bytes())
        self.assertEqual(len(json.loads(self.hooks.read_bytes())["hooks"]["PostModelRequest"]), 1)
        self.assertIn(b"observer=current", self.setup_command("status"))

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
        script = next(self.pins.glob("observer-*.py"))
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
        self.assertIn(b"observer=missing", run(homes[0], "status"))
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
        self.store.parent.touch()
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
        script = next(self.pins.glob("observer-*.py"))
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
