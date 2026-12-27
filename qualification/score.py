#!/usr/bin/env python3
"""Replay the frozen budget checks on a saved qualification trace."""

import json
import math
import sys
from pathlib import Path


def percentile(values, p):
    return sorted(values)[math.ceil(len(values) * p / 100) - 1]


def count(launches):
    return sum(a + b for a, b in launches)


def metrics(run):
    idle = run["idle"]
    duration = idle[-1]["elapsed_ms"] - idle[0]["elapsed_ms"]
    periods = run["cold"] + run["steady"]
    result = {}
    for phase in ("cold", "steady"):
        values = [v for w in run[phase] for v in w["project_ms"]]
        for p in (50, 95):
            result[f"{phase}_p{p}_ms"] = percentile(values, p)
    result.update({
        "bracket_max_ms": max(v for w in run["steady"] for v in w["head_bracket_ms"]),
        "python": sum(count(w["python"]) for w in periods),
        "python_idle": count(run["idle_python"]),
        "tree_cpu_ms": sum(w["process_tree_cpu_ms"] for w in run["cold"]),
        "idle_ms": duration,
        "idle_cpu_pct": (idle[-1]["cpu_us"] - idle[0]["cpu_us"]) / (duration * 10),
        "idle_peak_rss_bytes": max(x["rss_bytes"] for x in idle),
        "idle_peak_fds": max(x["fds"] for x in idle),
        "idle_peak_heap_bytes": max(x["heap_bytes"] for x in idle),
        "idle_peak_goroutines": max((x["goroutines"] for x in idle if x["goroutines"]), default=None),
        "active_bytes": run["active_bytes"],
        "retained_bytes": run["retained_bytes"],
    })
    if "child_cpu_us" in idle[0]:
        result["idle_tree_cpu_pct"] = result["idle_cpu_pct"] + (
            idle[-1]["child_cpu_us"] - idle[0]["child_cpu_us"]) / (duration * 10)
    return result


def expected(run):
    for wave, w in enumerate(run["cold"] + run["steady"]):
        graph = [2 + i % 2 + max(0, wave - 3) for i in range(6)]
        if w["graph"] != graph or w["blocked"] != [3 + g % 2 for g in graph]:
            return False
        # The first project contributes its last of three readers.
        if w["project_ms"] != [max(w["reader_ms"][:3])] + w["reader_ms"][3:]:
            return False
    return True


def score(raw):
    base, run, f = raw["prototype"], raw["monitor"], raw["faults"]
    old, current = metrics(base), metrics(run)
    paired = run["cold"] + run["steady"]
    cache = f["cache_only"]
    lat = f["burst"]["project_ms"]
    replay = f["replay"]
    resources = [w["resource"] for w in paired + [f["initial"], f["burst"], f["restart"], f["lost_hint"]]]
    missed = [name for name, limit in {
        "cold_p50_ms": 3000, "cold_p95_ms": 4000, "steady_p50_ms": 2000, "steady_p95_ms": 4000,
        "idle_cpu_pct": 3, "python_idle": 0, "idle_peak_rss_bytes": 128 << 20,
        "idle_peak_fds": 256, "idle_peak_goroutines": 128, "retained_bytes": 16 << 20,
    }.items() if current[name] > limit]
    checks = {
        "samples": all(len(x["cold"]) == len(x["steady"]) == 4 and
                       all(len(w["project_ms"]) == 6 and len(w["reader_ms"]) == 8
                           for w in x["cold"] + x["steady"]) for x in (base, run)),
        "idle_length": min(old["idle_ms"], current["idle_ms"]) >= 10000,
        "state_and_latency": expected(base) and expected(run),
        "same_sources": base["initial"] == run["initial"] and base["final"] == run["final"],
        "shared": all(w["python"] == [[1, 4]] * 6 for w in paired),
        "stable_notifications": run["traffic"]["hints"] == [4] * 8,
        "cache_only": len(cache["roundtrip_ms"]) == 24 and percentile(cache["roundtrip_ms"], 95) <= 250
                      and count(cache["python"]) == 0,
        "burst": lat[0] <= 8000,
        "healthy": max(lat[1:5]) <= 4000,
        "delayed": lat[5] >= 2000,
        "restart": max(f["restart"]["project_ms"]) <= 8000,
        "loss": max(f["lost_hint"]["project_ms"]) <= 8000,
        "queues": all(r["queue"]["PeakRunning"] <= 3 and r["queue"]["PeakQueued"] <= 6
                      and r["requests"] <= 8 and r["hints"] == 1 for r in resources),
        "backpressure": f["limited_writers"] == 4 and f["bytes_waiting"] > 0 and f["flood_disconnected"],
        "replay": replay["before"] == replay["after"] and replay["result"]["Added"] == 0
                  and replay["result"]["Duplicates"] == 1,
        "history": all(len(rows) == 6 and all(x["scoped"] and x["events"] == x["graph"] for x in rows)
                       for rows in (run["proof"], f["proof"], f["recovered"])),
        "final": [x["events"] for x in f["recovered"]] == [19, 9, 8, 8, 7, 8],
        "final_retention": f["retained_bytes"] <= 16 << 20,
    }
    missed.extend(k for k, ok in checks.items() if not ok)
    return {"prototype": old, "monitor": current,
            "cache_p50_ms": percentile(cache["roundtrip_ms"], 50),
            "cache_p95_ms": percentile(cache["roundtrip_ms"], 95),
            "recovery_ms": {"healthy_max": max(lat[1:5]), "burst": lat[0], "delayed": lat[5],
                            "restart_max": max(f["restart"]["project_ms"]),
                            "loss": max(f["lost_hint"]["project_ms"])},
            "peak_queued": max(r["queue"]["PeakQueued"] for r in resources),
            "peak_running": max(r["queue"]["PeakRunning"] for r in resources),
            "missed": missed}


if __name__ == "__main__":
    result = score(json.loads(Path(sys.argv[1]).read_bytes()))
    print(json.dumps(result, indent=2))
    sys.exit(bool(result["missed"]))
