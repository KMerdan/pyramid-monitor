"""Run one Core CLI command with a synthetic model host. No real model, account or network.

usage: host.py SCRIPTS OPTIONS_JSON CLI_ARGUMENT...

options: answer  file returned by the worker
         turn    [session, turn] in the worker's observation
         stop    os.replace boundary where the process dies without cleanup
         hold    [boundary, ready_file, release_file] pause there while the lock is held
"""
import json
import os
import sys
import time
from pathlib import Path

scripts, options, arguments = sys.argv[1], json.loads(sys.argv[2]), sys.argv[3:]
sys.path.insert(0, scripts)
import pyramid
import pyramid_cli_models as models
import pyramid_stage_runner as runner

CATALOG = {
    "codex": [dict(label=v, value=v) for v in ("alpha", "beta", "gamma", "delta", "epsilon")],
    "claude": [dict(label=v, value=v, resolved="claude-" + v) for v in ("one", "two", "three", "four")],
}


def worker(selection, prompt, cwd):
    session, turn = options.get("turn", ["session", "turn"])
    model = selection["model"]
    return Path(options["answer"]).read_text(), {
        "session": session, "turn": turn, "requested": model, "effective": selection.get("resolved", model)}


models.available_models = lambda host, root: [dict(entry) for entry in CATALOG[host]]
models.run_worker = runner.run_worker = worker
replace = os.replace


def interrupted(src, dst):
    path = Path(dst)
    name = "marker" if path.name.startswith("intent-") else "event" if path.parent.name == "events" else path.stem
    for moment in ("before-" + name, name):
        if moment == name:
            replace(src, dst)
        if options.get("stop") == moment:
            os._exit(73)
        if options.get("hold", [None])[0] == moment:
            Path(options["hold"][1]).touch()
            while not Path(options["hold"][2]).exists():
                time.sleep(0.005)


os.replace = interrupted
sys.argv = ["pyramid", *arguments]
raise SystemExit(pyramid.main())
