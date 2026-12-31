"""Independent Python consumer of the v1 contract fixtures. No service required."""
from datetime import datetime
from pathlib import Path
import json
import struct
import unittest
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from jsonschema import Draft202012Validator, FormatChecker, ValidationError

BASE = Path(__file__).parent / "v1"
EXAMPLES = BASE / "examples"
FORMATS = FormatChecker()


@FORMATS.checks("date-time", raises=ValueError)
def utc_instant(text):
    if not isinstance(text, str):
        return True
    # The schema also restricts this to RFC3339 UTC with at most nine fractional digits.
    return text.endswith("Z") and bool(datetime.fromisoformat(text[:-1] + "+00:00"))


def schema(name):
    value = json.loads((BASE / (name + ".schema.json")).read_bytes())
    Draft202012Validator.check_schema(value)
    return Draft202012Validator(value, format_checker=FORMATS)


RPC = schema("rpc")
OBSERVATION = schema("observation")


def unique(pairs):
    fields = dict(pairs)
    if len(pairs) != len(fields):
        raise ValueError("repeated key")
    return fields


def decode(data):
    return json.loads(data.decode("utf-8"), object_pairs_hook=unique)


def rows(name):
    return (EXAMPLES / (name + ".jsonl")).read_bytes().splitlines()


def stream(frags):
    buf = bytearray()
    for frag in frags:
        buf.extend(frag)
        while len(buf) >= 4:
            length, = struct.unpack_from(">I", buf)
            if not 0 < length <= 262144:
                raise ValueError("invalid size")
            if len(buf) < length + 4:
                break
            msg = decode(buf[4:length + 4])
            RPC.validate(msg)
            yield msg
            del buf[:length + 4]
    if buf:
        raise ValueError("truncated frame")


class Client:
    """Small transcript oracle, not a production endpoint."""

    def __init__(self):
        self.ready = False
        self.capabilities = set()
        self.pending = {}
        self.scopes = {}
        self.refresh = set()
        self.generations = {}
        self.latest_snapshot = {}
        self.metrics = {}
        self.closed = False

    def invalidate(self, scope):
        self.refresh.add(scope)
        self.generations[scope] = self.generations.get(scope, 0) + 1

    def step(self, message):
        RPC.validate(message)
        if self.closed:
            raise ValueError("message after incompatible version")
        rid = message.get("id")
        if "method" in message:
            method = message["method"].split(".")[1]
            params = message["params"]
            if not self.ready and method != "hello":
                raise ValueError("negotiate first")
            if method in ("report", "subscribe", "snapshot", "cancel") and method not in self.capabilities:
                raise ValueError("unsupported capability")
            if method == "report":
                window = params["window"]
                if window["start"] >= window["end"]:
                    raise ValueError("empty or reversed window")
                try:
                    ZoneInfo(window["time_zone"])
                except ZoneInfoNotFoundError as error:
                    raise ValueError("unknown time zone") from error
            if method == "cancel":
                if params["request_id"] not in self.pending:
                    raise ValueError("no such request")
            elif method in ("changed", "resync"):
                handle = params["subscription_id"]
                scope = self.scopes.get(handle)
                if scope != params["worktree_id"]:
                    raise ValueError("wrong scope or expired subscription")
                self.invalidate(scope)
                if method == "resync":
                    del self.scopes[handle]
            else:
                if rid in self.pending:
                    raise ValueError("duplicate pending ID")
                if method == "subscribe" and params["worktree_id"] in self.refresh:
                    raise ValueError("snapshot required")
                scope = params.get("worktree_id")
                if method == "snapshot":
                    self.latest_snapshot[scope] = rid
                self.pending[rid] = (method, params, self.generations.get(scope, 0))
            return

        if rid not in self.pending:
            raise ValueError("response without request")
        method, params, generation = self.pending.pop(rid)
        if "error" in message:
            code = message["error"]["code"]
            if code == -32001:
                self.closed = True
            elif code == -32003:
                self.invalidate(params["worktree_id"])
            return
        result = message["result"]
        expected = {"subscribe": "subscribed", "unsubscribe": "unsubscribed"}.get(method, method)
        if result["kind"] != expected or result.get("worktree_id") != params.get("worktree_id"):
            raise ValueError("response mismatch")
        if method == "hello":
            if result["major"] != params["major"] or result["minor"] > params["minor"]:
                raise ValueError("incompatible version")
            self.ready = True
            self.capabilities = set(result["capabilities"])
        elif method == "subscribe":
            handle = result["subscription_id"]
            if handle in self.scopes:
                raise ValueError("duplicate subscription")
            self.scopes[handle] = result["worktree_id"]
        elif method == "unsubscribe":
            handle = result["subscription_id"]
            if handle != params["subscription_id"] or self.scopes.pop(handle, None) != params["worktree_id"]:
                raise ValueError("unknown subscription")
        elif method == "snapshot":
            scope = result["worktree_id"]
            # Cursors are opaque. Retire only hints that predate this read.
            if self.latest_snapshot.get(scope) != rid:
                return
            if generation == self.generations.get(scope, 0):
                self.refresh.discard(scope)
            self.metrics = result["metrics"]
        elif method == "report":
            if any(result[key] != params[key] for key in ("window", "as_of")):
                raise ValueError("wrong report interval")


class Contracts(unittest.TestCase):
    def test_snapshot_insights(self):
        snapshot = json.loads((EXAMPLES / "orca.jsonl").read_text().splitlines()[3])
        detail = {"plan": "PLAN-001", "outcome": "OUTCOME-010", "action": "batch", "revision": 7, "gate": "unavailable",
                  "series": [{"dimension": "session", "label": "1", "measured": 100}]}
        handoff = {"action": "resume", "sourceCheck": "current", "task": "TASK-1", "savedTask": "TASK-1", "handoff": 1}
        role = {"dimension": "role", "label": "check"}
        for valid in (detail, handoff, {**handoff, "action": "paused", "sourceCheck": "unknown"},
                      {"series": [{**role, "attempts": 2, "successes": 0, "samples": 1, "omitted": 1}]}):
            snapshot["result"]["insights"] = valid
            RPC.validate(snapshot)
        for freshness in ("stale", "unknown"):
            snapshot["result"]["freshness"] = freshness
            with self.assertRaises(ValidationError):
                RPC.validate(snapshot)
        snapshot["result"]["freshness"] = "current"
        for invalid in ({"plan": "/private/path"}, {"outcome": "free text"}, {"owner": "somebody"},
                        {"gate": "pending"}, {"actor": "hidden"}, {"sourceCheck": "approved"},
                        {**handoff, "sourceCheck": "stale"}, {**handoff, "handoff": 0}, {"action": "resume"},
                        {"series": [{**role, "successes": 0, "samples": 0}]},
                        {"series": [{**role, "samples": 1}]}, {"series": [{**role, "successes": 0}]},
                        {"series": [{**role, "label": "unclassified", "successes": 0, "samples": 1}]},
                        {"series": [{"dimension": "phase", "label": "audit", "successes": 0, "samples": 1}]},
                        {"series": [{"dimension": "session", "label": "actual-identifier"}]},
                        {"series": [{"dimension": "phase", "label": "audit", "measured": -1}]}):
            snapshot["result"]["insights"] = invalid
            with self.subTest(invalid=invalid), self.assertRaises(ValidationError):
                RPC.validate(snapshot)

    def test_private_plan_is_explicit_and_current_only(self):
        scope = {"worktree_id": "scope", "details": True}
        request = dict(jsonrpc="2.0", id="s", method="monitor.snapshot", params=scope)
        RPC.validate(request)
        RPC.validate(dict(request, params=dict(scope, measurements=True)))
        for bad in (dict(worktree_id="scope", measurements=True), dict(scope, measurements=False), dict(scope, details=False), dict(scope, path="x"), dict(scope, after="old")):
            self.assertFalse(RPC.is_valid(dict(request, params=bad)))
        RPC.validate(dict(request, method="monitor.inspect",
                          params=dict(worktree_id="scope", after="c", selection="node:TASK-1")))
        node = dict(id="TASK-1", kind="implementation", title="Review <label>",
                    execution="planned", verification="unverified")
        plan = dict(title="Local display", nodes=[node])
        result = dict(kind="snapshot", worktree_id="scope", cursor="c", freshness="current",
                      as_of="2026-01-01T00:00:00Z", insights={"plan": "PLAN-1"}, plan=plan,
                      metrics={"implemented": {"state": "known", "value": 0}})
        def validate(body):
            return RPC.is_valid(dict(jsonrpc="2.0", id="s", result=body))
        self.assertTrue(validate(result))
        run = dict(id="REF-AB123", at=result["as_of"], attempt=1)
        def show(**measurements):
            return validate(dict(result, plan=dict(plan, measurements=measurements)))
        counts = dict(passed=4, failed=1, skipped=0)
        row = dict(task="TASK-1", round=1, **counts)
        cov = dict(scope="changed", files=1, covered=0, total=1, uncovered=["src/a.ts:23"])
        self.assertTrue(show(history=[row], runs=[dict(run, tests=dict(format="junit", **counts)),
                                                  dict(run, id="REF-B", coverage=dict(cov, base="a"*12))]))
        self.assertTrue(show(issue="stale", partial=True))
        self.assertFalse(show(runs=[run]))
        self.assertFalse(show(runs=[dict(run, coverage=cov)]))
        self.assertFalse(show(history=[dict(row, raw="text")]))
        self.assertFalse(show(history=[dict(row, passed=-1)]))
        for bad in (dict(result, freshness="stale"), dict(result, plan_omitted="size"),
                    dict(result, plan=dict(plan, nodes=[dict(node, owner="redacted")])),
                    dict(result, kind="report", window=dict(start="2026-01-01", end="2026-01-08", time_zone="UTC"))):
            self.assertFalse(validate(bad))
        row = dict(kind="inspection", worktree_id="scope", cursor="c", selection="node:TASK-1",
                   view=dict(definition=node, proofs=[dict(index=0, action="reuse", audited=1)]))
        self.assertTrue(validate(row))
        self.assertFalse(validate(dict(row, view=dict(row["view"], audit_guard="private"))))

    def test_unfinished_change(self):
        frames = list(map(decode, rows("interrupted")))
        before, kept, after = (frames[i]["result"] for i in (3, 8, 11))
        flag = {"core.recovery_required": True}
        self.assertEqual(kept, {**before, "cursor": "c1", "freshness": "stale", "extensions": flag})
        self.assertNotIn("extensions", after)
        report = next(m for m in map(decode, rows("orca")) if m.get("result", {}).get("kind") == "report")
        for result in ({**after, "extensions": flag}, {**after, "freshness": "unknown", "extensions": flag},
                       {**report["result"], "freshness": "stale", "extensions": flag}):
            with self.subTest(result=result), self.assertRaises(ValidationError):
                RPC.validate({**frames[8], "result": result})
        for extensions in ({}, {"core.recovery_required": False}, {"core.other": True}):
            RPC.validate({**frames[8], "result": {**after, "extensions": extensions}})

    def test_measurement_audit_and_requirement_are_separate(self):
        views = [m["result"] for m in map(decode, rows("measured")) if m.get("result", {}).get("kind") == "snapshot"]
        measured, edited, kept, plain = views
        value = lambda view, name: view["metrics"][name]["value"]
        # The present sources meet the minimum. The earlier audit still failed.
        self.assertEqual((measured["insights"]["gate"], measured["insights"]["audit"]), ("passed", "failed"))
        self.assertEqual((value(measured, "coverage_audit"), value(measured, "failed")), (0, 1))
        self.assertEqual(value(measured, "coverage_bp"), value(measured, "covered_lines") * 10000 // value(measured, "total_lines"))
        self.assertGreaterEqual(value(measured, "coverage_bp"), value(measured, "threshold_bp"))
        self.assertEqual(value(measured, "evidence_bp"), 10000 // 4)  # one of four proofs
        # Without a valid measurement there is no number, no pass and no opt-out.
        self.assertEqual((edited["insights"]["gate"], plain["insights"]["gate"]), ("stale", "unavailable"))
        for view in (edited, kept, plain):
            for name in ("covered_lines", "total_lines", "coverage_bp"):
                self.assertEqual((view["metrics"][name]["state"], value(view, name)), ("unavailable", None))
        # An unreadable source keeps what was decided, not what held for its files.
        self.assertNotIn("insights", kept)
        self.assertEqual((kept["freshness"], kept["as_of"]), ("stale", edited["as_of"]))
        self.assertEqual((value(kept, "coverage_audit"), value(kept, "coverage_required")), (0, 1))
        self.assertIsNone(value(kept, "evidence_bp"))
        # A list this reply cannot contain is unknown, not empty.
        self.assertEqual(measured["metrics"]["holds"], {"state": "unavailable", "value": None, "reason": "unsupported"})
        self.assertEqual((value(plain, "holds"), value(plain, "conflicts")), (1, 2))
        self.assertEqual([value(view, "read.snapshot") for view in views], [1, 1, 1, 0])
        self.assertTrue(all(value(view, "model_attempts") is None for view in views))

    def test_observations(self):
        seen = set()
        for fixture in ("ci", "pyramid"):
            for line in rows(fixture):
                event = decode(line)
                OBSERVATION.validate(event)
                self.assertEqual("pyramid" in event, fixture == "pyramid")
                seen.add((event["worktree_id"], event["source"], event["id"]))
        self.assertEqual(len(seen), 4)  # two CI attempts, another project, one Pyramid event

    def test_dated_test_summaries(self):
        data = dict(run="a" * 64, attempt=1, passed=14, failed=0, skipped=0)
        measured = dict(adapter="junit", basis="measured")
        published = dict(adapter="pyramid", basis="published")
        report = dict(schema="monitor-observation-v1", worktree_id="scope", source="pyramid.tests",
                      id=data["run"] + ".1", type="pyramid.test.summary", freshness="current",
                      time="2026-01-02T00:00:00Z", observed_at="2026-01-03T00:00:00Z",
                      provenance=measured, data=data)
        for provenance in (published, measured, dict(measured, adapter="vitest")):
            OBSERVATION.validate(dict(report, provenance=provenance))
        for change in (dict(provenance=dict(measured, basis="published")), dict(source="pyramid.core"),
                       dict(data=dict(data, passed=0)), dict(data=dict(data, attempt=0)),
                       dict(data=dict(data, missing="secret")), dict(data=dict(data, run="task")),
                       dict(data=dict(data, failed=None)), dict(data=dict(data, skipped=1_000_000_001))):
            with self.subTest(change=change), self.assertRaises(ValidationError):
                OBSERVATION.validate(dict(report, **change))

    def test_rejections(self):
        for name, validator in (("invalid-rpc", RPC), ("invalid-observation", OBSERVATION)):
            for line in rows(name):
                with self.subTest(name=name, line=line), self.assertRaises(ValidationError):
                    validator.validate(decode(line))

    def test_independent_transport(self):
        for sample in ("orca", "recovery", "interrupted", "measured", "unsupported"):
            payload = rows(sample)
            buf = b"".join(struct.pack(">I", len(b)) + b for b in payload)
            for chunks in ([buf], (buf[x:x+3] for x in range(0, len(buf), 3))):
                client = Client()
                decoded = list(stream(chunks))
                self.assertEqual(decoded, list(map(decode, payload)))
                for msg in decoded:
                    client.step(msg)
                self.assertFalse(client.pending or client.refresh)
                self.assertEqual(client.closed, sample == "unsupported")
                if sample == "orca":
                    self.assertFalse(client.scopes)
                    self.assertEqual(client.metrics["failed"], {"state": "known", "value": 0})
                    self.assertEqual(client.metrics["implemented"]["value"], 1)
                    self.assertEqual(client.metrics["measured_tokens"]["state"], "partial")
                    self.assertIsNone(client.metrics["coverage"]["value"])
                elif sample == "interrupted":
                    self.assertEqual(client.metrics["implemented"]["value"], 2)
                elif sample == "measured":
                    self.assertEqual(client.metrics["coverage_bp"]["reason"], "not_collected")
                elif sample == "recovery":
                    self.assertEqual(client.scopes, {"s2": "wt_alpha"})

    def test_invalid_transport(self):
        for bad in (b"\x00", struct.pack(">I", 0), struct.pack(">I", 262145),
                    struct.pack(">I", 3) + b"{}"):
            with self.assertRaises(ValueError):
                list(stream([bad]))
        for bad in (b"{", b"\xff", b'{"id":1,"id":2}'):
            with self.assertRaises(ValueError):
                list(stream([struct.pack(">I", len(bad)) + bad]))

    def test_pending_id_and_scope(self):
        hello, ack, read, snapshot, subscribe, ready, hint = map(decode, rows("orca")[:7])
        client = Client()
        with self.assertRaisesRegex(ValueError, "negotiate"):
            client.step(read)
        client.step(hello)
        client.step(ack)
        client.step(read)
        with self.assertRaisesRegex(ValueError, "duplicate"):
            client.step(read)
        client.step(snapshot)
        client.step(subscribe)
        client.step(ready)
        hint["params"]["worktree_id"] = "wt_beta"
        with self.assertRaisesRegex(ValueError, "scope"):
            client.step(hint)

    def test_hint_during_snapshot_needs_another_read(self):
        frames = list(map(decode, rows("orca")))
        client = Client()
        for frame in frames[:8]:
            client.step(frame)
        hint, request, response = frames[6:9]
        client.step(dict(hint, params=dict(hint["params"], cursor="c2")))
        client.step(response)  # c1 was requested before the c2 notification.
        self.assertEqual(client.refresh, {"wt_alpha"})
        client.step(dict(request, id="slow"))
        client.step(dict(request, id="latest"))
        latest = dict(response["result"], cursor="c2", metrics={"failed": {"state": "known", "value": 4}})
        client.step(dict(response, id="latest", result=latest))
        self.assertFalse(client.refresh)
        client.step(dict(response, id="slow"))
        self.assertEqual(client.metrics["failed"]["value"], 4)

    def test_report_and_capabilities(self):
        hello, ack, *rest = map(decode, rows("orca"))
        report = next(m for m in rest if m.get("method") == "monitor.report")
        client = Client()
        client.step(hello)
        client.step(ack)
        report["params"]["window"]["time_zone"] = "Example/Invalid"
        with self.assertRaisesRegex(ValueError, "time zone"):
            client.step(report)
        report["params"]["window"]["end"] = report["params"]["window"]["start"]
        with self.assertRaisesRegex(ValueError, "window"):
            client.step(report)
        client = Client()
        client.step(hello)
        ack["result"]["capabilities"].remove("report")
        client.step(ack)
        with self.assertRaisesRegex(ValueError, "capability"):
            client.step(report)

    def test_recovery_requires_fresh_snapshot(self):
        frames = list(map(decode, rows("recovery")))
        client = Client()
        for frame in frames[:4]:
            client.step(frame)
        self.assertEqual(client.refresh, {"wt_alpha"})
        with self.assertRaisesRegex(ValueError, "snapshot required"):
            client.step(frames[6])


if __name__ == "__main__":
    unittest.main()
