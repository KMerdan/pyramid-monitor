import json
from pathlib import Path
import unittest

from score import percentile, score


class Replay(unittest.TestCase):
    def setUp(self):
        self.trace = json.loads(Path(__file__).with_name("measurements.json").read_bytes())

    def test_nearest_rank(self):
        samples = list(range(24, 0, -1))
        self.assertEqual(percentile(samples, 50), 12)
        self.assertEqual(percentile(samples, 95), 23)

    def test_recorded_comparison(self):
        result = score(self.trace)
        self.assertEqual(result["monitor"]["python"], 8 * 6 * 5)
        self.assertEqual(result["prototype"]["python"], 8 * 8 * 5)
        self.assertEqual(result["monitor"]["steady_p95_ms"], 2283.307)
        self.assertEqual(result["cache_p95_ms"], 34.566)
        self.assertGreater(result["monitor"]["idle_tree_cpu_pct"], 3)
        self.assertEqual(result["missed"], [])

    def test_budget_and_correctness_failures(self):
        data = self.trace
        data["monitor"]["idle"][4]["fds"] = 257
        data["monitor"]["cold"][0]["python"][0][0] = 3
        data["monitor"]["steady"][3]["blocked"][1] = 0
        data["faults"]["proof"][0]["scoped"] = False
        data["faults"]["replay"]["after"] += 1
        data["faults"]["lost_hint"]["project_ms"] = [8000.001]
        self.assertCountEqual(score(data)["missed"], ["idle_peak_fds", "shared", "state_and_latency",
                                                      "history", "replay", "loss"])


if __name__ == "__main__":
    unittest.main()
