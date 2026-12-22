"""Guard bounded scheduling and failure propagation without starting real servers."""
import contextlib
import io
import threading
import unittest
from unittest.mock import patch

import e2e


class SchedulingTests(unittest.TestCase):
    def test_all_journeys_run_with_bounded_concurrency_and_report_failure(self):
        for jobs in (1, 2):
            with self.subTest(jobs=jobs):
                active = peak = 0
                completed = []
                lock = threading.Lock()
                barrier = threading.Barrier(jobs, timeout=30)

                def run(name, *args):
                    # Synchronize each batch so overlap does not depend on scheduling speed.
                    nonlocal active, peak
                    with lock:
                        active += 1
                        peak = max(peak, active)
                    try:
                        barrier.wait()
                    finally:
                        with lock:
                            active -= 1
                            completed.append(name)
                    return name != "bad", .03, "fixture failure"

                journeys = [(name, None, False, [], "") for name in ("one", "bad", "three", "four")]
                output = io.StringIO()
                with patch.object(e2e, "JOURNEYS", journeys), patch.object(e2e, "run", run), patch("sys.argv", ["e2e", "--jobs", str(jobs)]), contextlib.redirect_stdout(output):
                    with self.assertRaises(SystemExit) as error:
                        e2e.main()
                self.assertEqual(error.exception.code, 1)
                self.assertCountEqual(completed, ["one", "bad", "three", "four"])
                self.assertLessEqual(peak, jobs)
                self.assertEqual(peak, jobs)
                self.assertIn("3/4 journeys passed", output.getvalue())
                self.assertIn("fixture failure", output.getvalue())

    def test_rejects_zero_workers(self):
        with patch("sys.argv", ["e2e", "--jobs", "0"]), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as error:
                e2e.main()
        self.assertEqual(error.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
