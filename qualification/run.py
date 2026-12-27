#!/usr/bin/env python3
"""Six synthetic projects. Only redacted timings and counts leave the fixture."""

import argparse
import concurrent.futures
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import queue
import shlex
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
TREES = range(6)
READERS = [(i, n) for i in TREES for n in range(1 if i else 3)]
clock = time.monotonic_ns
DAY = datetime.timezone.utc


def check(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def ms(elapsed):
    return round(elapsed / 1e6, 3)


def parallel(fn):
    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as workers:
        return list(workers.map(fn, TREES))


def out(*cmd):
    return subprocess.check_output(cmd, cwd=REPO, text=True).strip()


def digest_tree(folder, suffix):
    digest = hashlib.sha256()
    for p in sorted(folder.glob("*." + suffix)):
        digest.update(p.name.encode() + b"\0" + p.read_bytes())
    return digest.hexdigest()


class Fixture:
    def __init__(self, home, options, kind):
        self.home = home
        self.kind = kind
        self.runtime = options.runtime
        self.env = {"HOME": str(home), "QUALIFICATION_HOME": str(home), "PATH": "/usr/bin:/bin",
                    "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                    "PYRAMID_USAGE": "off", "PYRAMID_CHECKPOINT_DIR": str(home / "private")}
        self.state = home / (".pyramid-monitor" if kind == "monitor" else "trust.json")
        self.program = ([options.binary, "-test.run=^TestQualificationObserver$", "-test.timeout=180s"]
                        if kind == "monitor" else [options.node, HERE / "prototype.mjs", options.prototype])
        self.trace = home / "launches"
        self.trace.touch()
        # Both readers get the same small launcher. It appends only the synthetic
        # worktree label and operation before exec'ing the trusted interpreter.
        probe = home / "python"
        probe.write_text(
            '#!/bin/sh\nset -eu\n'
            'case "$6" in validate|inspect) ;; *) exit 1;; esac\n'
            'label=${8##*/}\ncase "$label" in w[0-5]) ;; *) exit 1;; esac\n'
            f'echo "$label $6" >> {shlex.quote(str(self.trace))}\n'
            f'if [ "$label $6" = "w5 validate" ] && [ -f {shlex.quote(str(home / "slow"))} ]; '
            'then /bin/sleep 2.5; fi\n'
            f'exec {shlex.quote(sys.executable)} "$@"\n')
        probe.chmod(0o700)
        (home / "observer.json").write_text(json.dumps(
            dict(Python=str(probe), Runtime=str(self.runtime), CheckpointDir=str(home / "private"))))
        base = home / "base"

        def git(*args):
            subprocess.run(["/usr/bin/git", "-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture",
                            "-c", "user.email=fixture@example.invalid", *args],
                           check=True, cwd=home, env=self.env, timeout=10)

        git("init", "-q", "--template=", "--initial-branch=seed", base)
        (base / "src/operation-plan").mkdir(parents=True)
        (base / "src/operation-plan/case").write_text("synthetic")
        git("-C", base, "add", "src")
        git("-C", base, "commit", "-qm", "fixture")
        for i in TREES:
            git("-C", base, "worktree", "add", "-q", "-b", f"w{i}", self.tree(i))
        self.graph = [2 + i % 2 for i in TREES]
        parallel(self.create)
        command, env = self.command("enroll")
        subprocess.run(command, cwd=home, env=env, stdout=subprocess.DEVNULL, timeout=30, check=True)
        if self.kind == "monitor":
            self.grants = json.loads((home / "grants.json").read_text())

    def command(self, mode):
        argv = self.program + ([mode] if self.kind == "prototype" else [])
        return argv, self.env | {"QUALIFICATION_MODE": mode}

    def tree(self, i):
        return self.home / f"w{i}"

    def cli(self, i, action, *args):
        return [sys.executable, "-E", "-s", "-S", "-B", self.runtime / "scripts/pyramid.py",
                action, "--project", self.tree(i), "--json", *args]

    def create(self, i):
        actions = [("create", "--mode", "greenfield", "--actor", "planner", "--plan",
                    self.runtime / "assets/example-harness-plan.json"),
                   ("take", "--node", "RESEARCH-101", "--actor", "fixture")]
        if i % 2:
            actions.append(self.update("blocked"))
        for args in actions:
            subprocess.run(self.cli(i, *args), env=self.env, cwd=self.home,
                           check=True, timeout=15, stdout=subprocess.DEVNULL)

    @staticmethod
    def update(status):
        return ("update", "--actor", "fixture", "--node", "RESEARCH-101",
                "--status", status, "--reason", "synthetic")

    def publish(self, i):
        head = self.tree(i) / ".pyramid/head.json"
        initial = head.stat().st_ino
        status = "blocked" if self.graph[i] % 2 == 0 else "clear"
        with subprocess.Popen(self.cli(i, *self.update(status)), env=self.env, cwd=self.home,
                              stdout=subprocess.DEVNULL) as cmd:
            start = before = clock()
            while True:
                tick = clock()
                if head.stat().st_ino != initial:
                    after = clock()
                    break
                before = tick
                if cmd.poll() is not None or tick - start > 15e9:
                    cmd.kill()
                    raise RuntimeError("missing atomic head publication")
                time.sleep(.002)
            check(cmd.wait(timeout=10) == 0, "source update failed")
        self.graph[i] += 1
        return before, after

    def expected(self):
        return [3 + g % 2 for g in self.graph]

    def verify(self, i):
        data = json.loads(subprocess.check_output(self.cli(i, "inspect", "--status", "--full"),
                                                  env=self.env, cwd=self.home, timeout=10))
        check(data["graph_version"] == self.graph[i] and len(data["blocked"]) == self.expected()[i],
              "independent CLI disagrees with planned transitions")
        return {"graph": data["graph_version"], "blocked": len(data["blocked"])}

    def launches(self):
        lines = self.trace.read_text().splitlines()
        self.trace.write_text("")
        return [[lines.count(f"w{i} validate"), lines.count(f"w{i} inspect")] for i in TREES]

    def retained(self):
        paths = self.state.rglob("*") if self.state.is_dir() else [self.state]
        return sum(p.stat().st_size for p in paths if p.is_file())


class Client:
    """One real v1 Unix connection. Validate scope on every reply and hint."""

    def __init__(self, fixture, i):
        self.id = fixture.grants[i]
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(15)
        for attempt in range(100):
            try:
                self.sock.connect(str(fixture.state / "monitord.sock"))
                break
            except (FileNotFoundError, ConnectionRefusedError):
                time.sleep(.01)
        self.fp = self.sock.makefile("rb")
        self.serial = self.hints = self.responses = 0
        self.sub = self.cursor = None
        self.rpc("hello", major=1, minor=0)

    def frame(self, method, **params):
        self.serial += 1
        msg = dict(jsonrpc="2.0", method="monitor." + method, id=str(self.serial), params=params)
        body = json.dumps(msg).encode()
        return struct.pack(">I", len(body)) + body

    def receive(self):
        header = self.fp.read(4)
        check(len(header) == 4, "closed subscription")
        size = struct.unpack(">I", header)[0]
        check(0 < size <= 262144, "invalid size")
        msg = json.loads(self.fp.read(size))
        if "method" in msg:
            p = msg["params"]
            check(p["worktree_id"] == self.id and p["subscription_id"] == self.sub,
                  "cross-worktree notification")
            check(msg["method"] == "monitor.changed", "unexpected reset")
            self.hints += 1
        return msg

    def rpc(self, method, **params):
        self.sock.sendall(self.frame(method, **params))
        while True:
            msg = self.receive()
            if "method" not in msg:
                break
        check(msg.get("id") == str(self.serial) and "result" in msg,
              f"RPC {method} failed {msg.get('error', {}).get('code')}")
        view = msg["result"]
        if method != "hello":
            check(view["worktree_id"] == self.id, "cross-worktree reply")
        return view

    def snapshot(self):
        r = self.rpc("snapshot", worktree_id=self.id)
        self.responses += 1
        self.cursor = r["cursor"]
        value = r["metrics"]["blocked"]
        check(value["state"] == "known" and r["kind"] == "snapshot", "invalid result")
        return value["value"], r["freshness"]

    def subscribe(self):
        self.sub = self.rpc("subscribe", worktree_id=self.id, after=self.cursor)["subscription_id"]
        self.sock.settimeout(120)

    def close(self):
        self.fp.close()
        self.sock.close()


class Observer:
    def __init__(self, fixture, mode="normal"):
        self.f = fixture
        self.mode = mode
        self.control = queue.Queue()
        self.views = queue.Queue()
        self.ready = {key: threading.Event() for key in READERS}
        self.clients = {}
        self.cursors = {}
        self.closing = False
        self.nviews = 0

    def read_wire(self, i, n):
        try:
            c = self.clients[i, n] = Client(self.f, i)
            while True:
                prior = c.hints
                blocked, freshness = c.snapshot()
                if c.hints != prior:
                    continue
                self.views.put((clock(), (i, n), blocked, None, freshness, c.cursor))
                if not c.sub:
                    c.subscribe()
                    self.ready[i, n].set()
                check("method" in c.receive(), "unsolicited response")
        except Exception as error:
            if not self.closing:
                self.views.put(error)

    def stdout(self):
        for line in self.proc.stdout:
            if not line.startswith(b"{"):
                continue
            row = json.loads(line)
            if "view" in row:
                self.views.put((clock(), (row["view"], row["reader"]), row["blocked"],
                                row["graph"], "current", None))
            else:
                self.control.put(row)
        if not self.closing:
            error = RuntimeError("observer stopped prematurely")
            self.control.put(error)
            self.views.put(error)

    def __enter__(self):
        cmd, env = self.f.command(self.mode)
        self.launch = clock()
        self.proc = subprocess.Popen(cmd, cwd=self.f.home, env=env, stdin=subprocess.PIPE,
                                     stdout=subprocess.PIPE, start_new_session=True)
        self.threads = [threading.Thread(target=self.stdout, daemon=True)]
        self.threads[0].start()
        try:
            check(self.query(None)["ready"], "observer not ready")
            if self.f.kind == "monitor":
                for key in READERS:
                    worker = threading.Thread(target=self.read_wire, args=key, daemon=True)
                    self.threads.append(worker)
                    worker.start()
            return self
        except BaseException:
            self.stop(True)
            raise

    def stop(self, kill=False):
        self.closing = True
        if kill:
            self.proc.kill()
        self.proc.stdin.close()
        # wait4 accounts for this observer and its waited-for descendants.
        # Publisher, setup, client and resource-sampler processes are separate.
        deadline = clock() + 10e9
        while True:
            pid, code, usage = os.wait4(self.proc.pid, os.WNOHANG)
            if pid:
                status = self.proc.returncode = os.waitstatus_to_exitcode(code)
                self.cpu_ms = round(1000 * (usage.ru_utime + usage.ru_stime), 3)
                break
            if clock() > deadline:
                self.proc.kill()
                self.proc.wait()
                raise RuntimeError("observer shutdown timed out")
            time.sleep(.01)
        for t in self.threads:
            t.join(timeout=1)
        for c in self.clients.values():
            c.close()
        check(status == (-9 if kill else 0), "observer shutdown failed")

    def __exit__(self, typ, value, trace):
        self.stop(typ is not None or self.mode == "interrupt")

    def query(self, op):
        if op:
            self.proc.stdin.write((op + "\n").encode())
            self.proc.stdin.flush()
        row = self.control.get(timeout=15)
        if isinstance(row, Exception):
            raise row
        return row

    def sample(self):
        data = self.query("stats")
        data["elapsed_ms"] = ms(clock() - self.launch)
        data["rss_bytes"] = int(out("/bin/ps", "-p", str(self.proc.pid), "-o", "rss=")) * 1024
        return data

    def collect(self, markers=None, burst=False):
        cold = markers is None
        if cold:
            markers = [(self.launch, self.launch)] * 6
        expected = self.f.expected()
        needed = {key for key in READERS if markers[key[0]]}
        results = {}
        ignored = 0
        deadline = clock() + 15e9
        while needed:
            row = self.views.get(timeout=max(0, (deadline - clock()) / 1e9))
            if isinstance(row, Exception):
                raise row
            at, key, blocked, graph, freshness, cursor = row
            self.nviews += 1
            i = key[0]
            marker = markers[i]
            correct = (marker and at >= marker[0] and freshness == "current" and
                       blocked == expected[i] and (graph is None or graph == self.f.graph[i]))
            if burst and i == 0 and not correct:
                ignored += 1
                continue
            check(correct and key in needed, "unexpected response or wrong generation")
            if cursor:
                check(self.cursors.get(key) != cursor, "unchanged cursor for new generation")
                self.cursors[key] = cursor
            results[key] = ms(at - marker[0])
            needed.remove(key)
        if cold and self.f.kind == "monitor":
            check(all(x.wait(timeout=5) for x in self.ready.values()), "missing subscriber")
        if self.clients:
            check(len(set(self.cursors[0, j] for j in range(3))) == 1, "reader cursor mismatch")
        return {
            "project_ms": [max(d for (k, _), d in results.items() if k == i)
                           for i in TREES if markers[i]],
            "reader_ms": [results[key] for key in READERS if key in results],
            "head_bracket_ms": [ms(end - start) for start, end in filter(None, markers)],
            "python": self.f.launches(), "graph": list(self.f.graph), "blocked": expected,
            "intermediate": ignored, "resource": self.sample()
        }

    def proof(self):
        rows = self.query("proof")["states"]
        for i, state in enumerate(rows):
            files = (self.f.tree(i) / ".pyramid/events").glob("*.json")
            ids = sorted(json.loads(p.read_bytes())["id"] for p in files)
            digest = hashlib.sha256("\n".join(ids).encode()).hexdigest()
            check(state.pop("digest") == digest and state["scoped"] and
                  state["graph"] == state["events"] == self.f.graph[i], "mismatched durable history")
            check(state.pop("cursor") == self.cursors[i, 0], "client behind publication")
        return rows

    def cache(self):
        c = Client(self.f, 0)
        c.snapshot()
        elapsed = []
        for _ in range(24):
            start = clock()
            value = c.snapshot()
            elapsed.append(ms(clock() - start))
            check(value == (self.f.expected()[0], "current"), "wrong cache result")
        c.close()
        return {"roundtrip_ms": elapsed, "python": self.f.launches()}

    def traffic(self):
        return {"views": self.nviews, "hints": [self.clients[k].hints for k in READERS] if self.clients else None}


def compare(fixture):
    result = {"initial": parallel(fixture.verify), "cold": [], "steady": []}
    for launch in range(4):
        with Observer(fixture) as obs:
            result["cold"].append(obs.collect())
            if launch == 3:
                for _ in range(4):
                    result["steady"].append(obs.collect(parallel(fixture.publish)))
                result["traffic"] = obs.traffic()
                idle = [obs.sample()]
                for _ in range(11):
                    time.sleep(1)
                    idle.append(obs.sample())
                result["idle"] = idle
                result["idle_python"] = fixture.launches()
                result["active_bytes"] = fixture.retained()
                if fixture.kind == "monitor":
                    result["proof"] = obs.proof()
        result["cold"][-1]["process_tree_cpu_ms"] = obs.cpu_ms
    result["retained_bytes"] = fixture.retained()
    result["final"] = parallel(fixture.verify)
    return result


def faults(f):
    with Observer(f, "interrupt") as obs:
        data = {"initial": obs.collect(), "cache_only": obs.cache(), "replay": obs.query("replay")}
        stopped = Client(f, 0)
        stopped.sock.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 512)
        stopped.snapshot()
        stopped.subscribe()
        data["limited_writers"] = obs.query("pressure")["writers"]
        stopped.sock.sendall(b"".join(stopped.frame("snapshot", worktree_id=stopped.id)
                                    for _ in range(6)))
        # A second connection fills the bounded request queue and stops reading.
        flood = Client(f, 2)
        requests = b"".join(flood.frame("snapshot", worktree_id=flood.id) for _ in range(64))
        flood.sock.sendall(requests)
        (f.home / "slow").touch()

        def pressure(i):
            if i:
                return f.publish(i)
            # One continuously changing tree while the other five publish once.
            # A stable generation after an odd number of changes flips its count.
            path = f.tree(0) / "src/operation-plan/case"
            for step in range(13):
                for n in range(320):
                    path.write_text(f"{step}-{n}")
                marker = f.publish(0)
            return marker

        data["source_writes"] = 13 * 320
        data["burst"] = obs.collect(parallel(pressure), burst=True)
        data["traffic"] = obs.traffic()
        data["proof"] = obs.proof()
        (f.home / "slow").unlink()
        try:
            flood.sock.settimeout(5)
            while flood.sock.recv(65536):
                pass
            data["flood_disconnected"] = True
        except ConnectionResetError:
            data["flood_disconnected"] = True
        except TimeoutError:
            data["flood_disconnected"] = False
        flood.close()
        stopped.sock.settimeout(2)
        data["bytes_waiting"] = len(stopped.sock.recv(65536, socket.MSG_PEEK))
        stopped.close()
    # Process was killed with all normal readers attached. Change the source
    # before the next observer resumes the same store and grants.
    offline = f.publish(1)
    with Observer(f, "loss") as obs:
        data["restart"] = obs.collect()
        data["offline_to_launch_ms"] = ms(obs.launch - offline[0])
        markers = [None] * 6
        markers[2] = f.publish(2)
        data["lost_hint"] = obs.collect(markers)
        data["recovered"] = obs.proof()
        data["post_restart_traffic"] = obs.traffic()
    data["final"] = parallel(f.verify)
    data["retained_bytes"] = f.retained()
    return data


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--runtime", required=True, type=lambda p: Path(p).resolve(strict=True))
    parser.add_argument("--prototype", required=True, type=lambda p: Path(p).resolve(strict=True))
    parser.add_argument("--output", type=Path, required=True)
    opts = parser.parse_args()
    opts.node = shutil.which("node")
    check(opts.node and not opts.output.exists(), "need Node and a fresh output path")
    check(not sys.flags.optimize, "optimized Python unsupported")
    data = {
        "at": datetime.datetime.now(DAY).isoformat(timespec="seconds"),
        "commit": out("git", "rev-parse", "HEAD"),
        "system": {"os": platform.system(), "kernel": platform.release(),
                   "arch": platform.machine(), "cpus": os.cpu_count(),
                   "python": platform.python_version(), "git": out("/usr/bin/git", "--version"),
                   "go": out("go", "version"), "node": out(opts.node, "--version")},
        "scripts_sha256": {"pyramid": digest_tree(opts.runtime / "scripts", "py"),
                           "prototype": digest_tree(opts.prototype / "src", "ts")},
    }
    if sys.platform == "darwin":
        data["system"].update(macOS=platform.mac_ver()[0], model=out("sysctl", "-n", "hw.model"),
                              ram_bytes=int(out("sysctl", "-n", "hw.memsize")))
    runtime = json.loads((opts.runtime / ".codex-plugin/plugin.json").read_bytes())
    check(runtime["name"] == "pyramid-task" and runtime["version"] == "5.3.0", "select the 5.3.0 runtime")
    data["system"]["pyramid"] = runtime["version"]
    with tempfile.TemporaryDirectory(prefix="pm14-bin-", dir="/tmp") as build:
        opts.binary = Path(build).resolve() / "observer.test"
        subprocess.run(["go", "test", "-tags", "qualification", "-c", "-o", opts.binary, "./internal/live"],
                       env=os.environ | {"CGO_ENABLED": "0"}, check=True, cwd=REPO, timeout=120)
        for kind in ("prototype", "monitor"):
            print("Matched workload", kind, flush=True)
            with tempfile.TemporaryDirectory(prefix="pm14-", dir="/tmp") as home:
                f = Fixture(Path(home).resolve(), opts, kind)
                data[kind] = compare(f)
                if kind == "monitor":
                    print("Failure and recovery workload", flush=True)
                    data["faults"] = faults(f)
    opts.output.write_text(json.dumps(data, indent=2) + "\n")


if __name__ == "__main__":
    main()
